// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The Fetching page shows a member how their sources are being fetched:
// whether checks succeed, how often they run, what each feed sends and
// whether stories may be slipping past between checks. It lists by name only
// the sources the member follows and the household's; the owner also sees
// how many other members' private sources need attention, never which. It
// reads only per-source records; nothing says who follows or reads one.

const (
	fetchWindow    = 7 * 24 * time.Hour
	fetchDays      = 14
	quietAfterDays = 30
)

// Health levels, worst first in the table.
const (
	healthStopped = iota + 1
	healthFailing
	healthMissing
	healthSkipping
	healthPartial
	healthUnchecked
	healthQuiet
	healthGood
)

var healthNames = map[int]string{
	healthStopped: "Stopped", healthFailing: "Failing", healthMissing: "May miss stories", healthSkipping: "Skips items",
	healthPartial: "Full stories cut short", healthUnchecked: "Not checked yet", healthQuiet: "Quiet", healthGood: "Healthy",
}

// fetchSource is one row of the Fetching page.
type fetchSource struct {
	ID         int64
	Title, URL string
	Level      int
	Notes      []string
	Checked    int64
	NextCheck  int64
	Gone       bool
	Interval   time.Duration
	Failures   int
	// Over the last seven days of checks.
	Checks, Failed, Added, Gaps, Skipped int
	// Over the last day of checks, for the totals.
	Checks24, Failed24, Added24 int
	AverageMillis               int
	LastItems                   int
	Newest                      int64
	Days                        [fetchDays]int
	Spark                       []sparkBar
	DayTotal                    int
	FullStories                 string
}

// Health names the row's worst problem.
func (f fetchSource) Health() string { return healthNames[f.Level] }

// Attention reports a row the owner may want to act on.
func (f fetchSource) Attention() bool { return f.Level < healthUnchecked }

// sparkBar is one day of a source's two-week sparkline, oldest first.
type sparkBar struct {
	X, Y, Height string
	Count        int
	Label        string
}

// fetchDashboard is the Fetching page.
type fetchDashboard struct {
	Sources                            []fetchSource
	Followed, Attention                int
	Checks24, Failed24, Added24, Gaps7 int
	Only                               bool
	// For the owner: other members' private sources, counted, never named.
	Private, PrivateAttention int
}

// fetchDashboard gathers the fetch health of the sources viewer can see:
// those they follow and the household's. With owner set, other members'
// private sources count towards the totals and Private, unnamed.
func (s *Store) fetchDashboard(ctx context.Context, viewer int64, owner bool, now time.Time) (fetchDashboard, error) {
	var d fetchDashboard
	since := now.Add(-fetchWindow).Unix()
	day := now.Add(-24 * time.Hour).Unix()
	rows, err := s.DB.QueryContext(ctx, `SELECT f.id,f.title,f.url,f.checked,f.next_check,f.poll_interval,f.failures,f.gone,f.article_results,
 EXISTS(SELECT 1 FROM subscriptions s WHERE s.feed_id=f.id AND s.user_id=?) OR EXISTS(SELECT 1 FROM group_feeds g WHERE g.feed_id=f.id),
 (SELECT count(*) FROM feed_checks c WHERE c.feed_id=f.id AND c.at>=?),
 (SELECT count(*) FROM feed_checks c WHERE c.feed_id=f.id AND c.at>=? AND c.outcome='failed'),
 (SELECT coalesce(sum(added),0) FROM feed_checks c WHERE c.feed_id=f.id AND c.at>=?),
 (SELECT count(*) FROM feed_checks c WHERE c.feed_id=f.id AND c.at>=?),
 (SELECT count(*) FROM feed_checks c WHERE c.feed_id=f.id AND c.at>=? AND c.outcome='failed'),
 (SELECT coalesce(sum(added),0) FROM feed_checks c WHERE c.feed_id=f.id AND c.at>=?),
 (SELECT coalesce(sum(gap),0) FROM feed_checks c WHERE c.feed_id=f.id AND c.at>=?),
 (SELECT coalesce(sum(skipped),0) FROM feed_checks c WHERE c.feed_id=f.id AND c.at>=?),
 (SELECT coalesce(cast(avg(millis) AS INTEGER),0) FROM feed_checks c WHERE c.feed_id=f.id AND c.at>=? AND c.outcome<>'failed'),
 coalesce((SELECT items FROM feed_checks c WHERE c.feed_id=f.id AND c.outcome IN ('new','unchanged') ORDER BY c.id DESC LIMIT 1),0),
 coalesce((SELECT max(published) FROM entries e WHERE e.feed_id=f.id AND e.import_owner IS NULL),0)
FROM feeds f WHERE EXISTS(SELECT 1 FROM subscriptions s WHERE s.feed_id=f.id) OR EXISTS(SELECT 1 FROM group_feeds g WHERE g.feed_id=f.id)`,
		viewer, day, day, day, since, since, since, since, since, since)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	index := map[int64]int{}
	for rows.Next() {
		var f fetchSource
		var interval int64
		var gone bool
		var results string
		var visible bool
		if err := rows.Scan(&f.ID, &f.Title, &f.URL, &f.Checked, &f.NextCheck, &interval, &f.Failures, &gone, &results, &visible,
			&f.Checks24, &f.Failed24, &f.Added24,
			&f.Checks, &f.Failed, &f.Added, &f.Gaps, &f.Skipped, &f.AverageMillis, &f.LastItems, &f.Newest); err != nil {
			return d, err
		}
		f.Interval = time.Duration(interval) * time.Second
		f.Gone = gone
		f.FullStories = sourceFetchLabel(results)
		f.Level, f.Notes = fetchHealth(f, gone, now)
		if !visible {
			if owner {
				d.Private++
				if f.Attention() {
					d.PrivateAttention++
				}
				d.Checks24, d.Failed24, d.Added24, d.Gaps7 = d.Checks24+f.Checks24, d.Failed24+f.Failed24, d.Added24+f.Added24, d.Gaps7+f.Gaps
			}
			continue
		}
		index[f.ID] = len(d.Sources)
		d.Sources = append(d.Sources, f)
	}
	if err := rows.Err(); err != nil {
		return d, err
	}
	rows.Close()
	// Stories per day for two weeks, by when the publisher dated them.
	start := now.Add(-fetchDays * 24 * time.Hour).Unix()
	days, err := s.DB.QueryContext(ctx, `SELECT feed_id,(?-published)/86400,count(*) FROM entries
WHERE import_owner IS NULL AND published>? AND published<=? GROUP BY 1,2`, now.Unix(), start, now.Unix())
	if err != nil {
		return d, err
	}
	defer days.Close()
	for days.Next() {
		var feed, ago int64
		var n int
		if err := days.Scan(&feed, &ago, &n); err != nil {
			return d, err
		}
		if i, ok := index[feed]; ok && ago >= 0 && ago < fetchDays {
			d.Sources[i].Days[fetchDays-1-ago] += n
		}
	}
	if err := days.Err(); err != nil {
		return d, err
	}
	for i := range d.Sources {
		d.Sources[i].Spark, d.Sources[i].DayTotal = sparkline(d.Sources[i].Days, now)
	}
	slices.SortStableFunc(d.Sources, func(a, b fetchSource) int {
		return cmp.Or(cmp.Compare(a.Level, b.Level), cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)), cmp.Compare(a.ID, b.ID))
	})
	d.Followed = len(d.Sources)
	for _, f := range d.Sources {
		if f.Attention() {
			d.Attention++
		}
		d.Checks24, d.Failed24, d.Added24, d.Gaps7 = d.Checks24+f.Checks24, d.Failed24+f.Failed24, d.Added24+f.Added24, d.Gaps7+f.Gaps
	}
	return d, nil
}

// fetchHealth names a source's worst problem and explains each one.
func fetchHealth(f fetchSource, gone bool, now time.Time) (int, []string) {
	level := healthGood
	var notes []string
	worse := func(l int, note string) {
		level = min(level, l)
		notes = append(notes, note)
	}
	if gone {
		worse(healthStopped, "The publisher says this feed is gone, so Tidings stopped checking it.")
	}
	if f.Failures > 0 {
		worse(healthFailing, plural(f.Failures, "check", "checks")+" in a row failed.")
	}
	if f.Gaps > 0 {
		worse(healthMissing, plural(f.Gaps, "check", "checks")+" this week found every item new, so stories may have come and gone between checks. Tidings now checks sooner after that happens.")
	}
	if f.Skipped > 0 {
		worse(healthSkipping, plural(f.Skipped, "item", "items")+" this week had no usable link, so Tidings could not show them.")
	}
	switch f.FullStories {
	case sourceSendsOpenings:
		worse(healthPartial, "Full stories arrive as openings only.")
	case sourceRefusesFetch:
		worse(healthPartial, "The publisher refused recent full-story fetches. Tidings tries again once a day.")
	}
	if f.Checked == 0 && !gone {
		worse(healthUnchecked, "Tidings has not checked this source yet.")
	}
	if level == healthGood && f.Newest > 0 && now.Sub(time.Unix(f.Newest, 0)) > quietAfterDays*24*time.Hour {
		worse(healthQuiet, fmt.Sprintf("No new story in over %d days, though checks succeed.", quietAfterDays))
	}
	return level, notes
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// sparkline draws two weeks of stories per day as bars, scaled to the
// source's busiest day so its shape shows whatever its volume.
func sparkline(days [fetchDays]int, now time.Time) ([]sparkBar, int) {
	most, total := 0, 0
	for _, n := range days {
		most, total = max(most, n), total+n
	}
	bars := make([]sparkBar, fetchDays)
	width := 100.0 / fetchDays
	for i, n := range days {
		height := 0.0
		if most > 0 && n > 0 {
			height = max(8, float64(n)*100/float64(most))
		}
		day := now.AddDate(0, 0, i-fetchDays+1)
		bars[i] = sparkBar{X: percent(float64(i)*width + width*0.15), Y: percent(100 - height), Height: percent(height), Count: n,
			Label: day.Format("Mon 2 Jan") + ": " + plural(n, "story", "stories")}
	}
	return bars, total
}

func (a *App) fetching(w http.ResponseWriter, r *http.Request) {
	user := current(r).User
	show := r.URL.Query().Get("show")
	if show != "" && show != "attention" || len(r.URL.Query()["show"]) > 1 {
		a.problem(w, r, http.StatusBadRequest, "Choose all sources or the ones that need attention.", nil)
		return
	}
	d, err := a.Store.fetchDashboard(r.Context(), user.ID, user.Owner, time.Now())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if show == "attention" {
		d.Only = true
		d.Sources = slices.DeleteFunc(d.Sources, func(f fetchSource) bool { return !f.Attention() })
	}
	w.Header().Set("Cache-Control", "no-store")
	a.render(w, r, page{Kind: "fetching", Title: "Fetching", Fetching: d}, http.StatusOK)
}

// sourceCheck is one row of a source page's recent checks.
type sourceCheck struct {
	At                           int64
	Outcome                      string
	Status                       int
	Items, Added, Skipped, Bytes int
	Gap                          bool
	Millis                       int
	Error                        string
}

// Result says what a check found, in a few words.
func (c sourceCheck) Result() string {
	switch c.Outcome {
	case checkNew:
		return plural(c.Added, "new story", "new stories")
	case checkUnchanged:
		return "Nothing new"
	case checkNotModified:
		return "Not modified"
	}
	if c.Status > 0 {
		return fmt.Sprintf("Failed (HTTP %d)", c.Status)
	}
	return "Failed"
}

// shownChecks is how many recent checks a source page lists.
const shownChecks = 20

func (s *Store) sourceChecks(ctx context.Context, feedID int64) ([]sourceCheck, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT at,outcome,status,items,added,skipped,bytes,gap,millis,error FROM feed_checks WHERE feed_id=? ORDER BY at DESC,id DESC LIMIT ?`, feedID, shownChecks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []sourceCheck
	for rows.Next() {
		var c sourceCheck
		if err := rows.Scan(&c.At, &c.Outcome, &c.Status, &c.Items, &c.Added, &c.Skipped, &c.Bytes, &c.Gap, &c.Millis, &c.Error); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
