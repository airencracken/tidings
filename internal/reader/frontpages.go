// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Hacker News, Lobsters and the like are useful in two ways: a few of a day's stories
// are worth reading, and a site that keeps reaching the front page is worth
// following. Neither needs the pages themselves, which reshuffle all day.
// This server asks every hour which of the day's stories are doing well on
// Hacker News, once more when the day has settled, and a few times a day
// which are in the others' feeds, and keeps the answers for a year. Members' picks and suggestions are worked out here;
// what they read is never sent anywhere.

const (
	frontHN       = "hn"
	frontLobsters = "lobsters"
	// frontHNToday is when the days not yet settled were last read. The
	// stories themselves belong to frontHN.
	frontHNToday = "hntoday"

	// hnSearch is Hacker News' own search, which needs no account. It is the
	// only way to ask about a finished day in one request.
	hnSearch = "https://hn.algolia.com/api/v1/search_by_date"

	// frontPoints is how many points a Hacker News story needs to count;
	// about 45 stories a day reach it.
	frontPoints = 100
	// While a day is open, a story also counts once it has frontRising
	// points and gains frontPace an hour. Most of those reach frontPoints.
	frontRising = 40
	frontPace   = 10
	// frontHNEvery is how often the open days are read.
	frontHNEvery = time.Hour
	// frontSettles is how long after a day ends its stories are read, so
	// late ones had time to collect points.
	frontSettles = 12 * time.Hour
	// frontHistory is how many days are kept: twelve 30-day months.
	frontHistory = 360
	// frontSpan is how many days one request about the past covers, few
	// enough to fit the 1,000 stories a request can return.
	frontSpan    = 7
	frontAnswers = 1000
	dayLayout    = "2006-01-02"
)

// frontStory is a story that reached a front page.
type frontStory struct {
	Source, Key, Day, Title, URL, Site string
	Points                             int
	// Posted is when it was posted, where the front page says. It is not
	// stored.
	Posted time.Time
}

// pace is how many points a story gained an hour. The first hour counts as
// a whole one, so a few quick votes are not a rush.
func (f frontStory) pace(now time.Time) float64 {
	if f.Posted.IsZero() {
		return 0
	}
	return float64(f.Points) / max(1, now.Sub(f.Posted).Hours())
}

// Discussion is the story's comments page, or "" where there are none.
func (f frontStory) Discussion() string {
	switch f.Source {
	case frontHN:
		return "https://news.ycombinator.com/item?id=" + f.Key
	case frontLobsters:
		return "https://lobste.rs/s/" + f.Key
	case "tildes":
		return "https://tild.es/" + f.Key
	}
	return ""
}

// SourceName is the front page as a reader knows it.
func (f frontStory) SourceName() string { return frontName(f.Source) }

// FrontPagesEnabled is the owner's switch for reading the front pages. It
// starts off, since turning it on has this server contact other sites.
func (s *Store) FrontPagesEnabled(ctx context.Context) (bool, error) {
	var on bool
	err := s.DB.QueryRowContext(ctx, "SELECT frontpages FROM instance_options WHERE id=1").Scan(&on)
	return on, err
}

// SetFrontPages stores the owner's switch.
func (s *Store) SetFrontPages(ctx context.Context, actor int64, on bool) error {
	result, err := s.DB.ExecContext(ctx, `UPDATE instance_options SET frontpages=? WHERE id=1
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)`, on, actor)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

// siteOf is a story's site: its host name without "www.".
func siteOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
}

// newFrontStory checks what a front page said about a story. Stories with
// no link of their own, such as questions to the community, are left out.
func newFrontStory(source, key, title, address string, points int, day time.Time) (frontStory, bool) {
	address, err := WebURL(address)
	if err != nil || key == "" || len(key) > 20 || strings.Trim(key, "0123456789abcdefghijklmnopqrstuvwxyz") != "" {
		return frontStory{}, false
	}
	f := frontStory{Source: source, Key: key, Day: day.UTC().Format(dayLayout), Title: cleanTitle(plainText(title, 1000), 300),
		URL: CleanArticleURL(address), Points: max(0, points)}
	f.Site = siteOf(f.URL)
	return f, f.Title != "" && f.Site != "" && frontName(source) != "" && !frontPageSites[f.Site]
}

// hnDays reads the Hacker News stories posted on days first to last, both
// included, that reached the least points. whole is false when there were more
// than one answer holds.
func (f *Fetcher) hnDays(ctx context.Context, first, last time.Time, least int) (stories []frontStory, whole bool, err error) {
	from, to := first.Unix(), last.AddDate(0, 0, 1).Unix()
	q := url.Values{"tags": {"story"}, "hitsPerPage": {strconv.Itoa(frontAnswers)},
		"numericFilters":       {fmt.Sprintf("created_at_i>=%d,created_at_i<%d,points>=%d", from, to, least)},
		"attributesToRetrieve": {"title,url,points,created_at_i"}, "attributesToHighlight": {""}}
	body, _, err := f.readPage(ctx, hnSearch+"?"+q.Encode(), "application/json")
	if err != nil {
		return nil, false, err
	}
	var answer struct {
		Hits *[]struct {
			ID     string `json:"objectID"`
			Title  string `json:"title"`
			URL    string `json:"url"`
			Points int    `json:"points"`
			Posted int64  `json:"created_at_i"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, false, fmt.Errorf("read Hacker News search: %w", err)
	}
	if answer.Hits == nil {
		return nil, false, errors.New("read Hacker News search: the answer has no stories list")
	}
	for _, hit := range *answer.Hits {
		if hit.Posted < from || hit.Posted >= to || hit.Points < least {
			continue
		}
		if story, ok := newFrontStory(frontHN, hit.ID, hit.Title, hit.URL, hit.Points, time.Unix(hit.Posted, 0)); ok {
			story.Posted = time.Unix(hit.Posted, 0)
			stories = append(stories, story)
		}
	}
	return stories, len(*answer.Hits) < frontAnswers, nil
}

// saveFrontStories stores one answer and, when it covers whole days, notes
// that they are complete, all in one transaction. A story already known
// keeps the day it first counted toward.
func (s *Store) saveFrontStories(ctx context.Context, source string, stories []frontStory, days []string, etag, modified string, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, f := range stories {
		if _, err := tx.ExecContext(ctx, `INSERT INTO frontpage_stories(source,key,day,title,url,site,points) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(source,key) DO UPDATE SET title=excluded.title,url=excluded.url,site=excluded.site,points=excluded.points`,
			f.Source, f.Key, f.Day, f.Title, f.URL, f.Site, f.Points); err != nil {
			return err
		}
	}
	for _, day := range days {
		if _, err := tx.ExecContext(ctx, "INSERT INTO frontpage_days(source,day) VALUES(?,?) ON CONFLICT DO NOTHING", source, day); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO frontpage_sources(source,checked,etag,modified) VALUES(?,?,?,?)
 ON CONFLICT(source) DO UPDATE SET checked=excluded.checked,failures=0,etag=excluded.etag,modified=excluded.modified`,
		source, now.Unix(), truncateRunes(etag, 1024), truncateRunes(modified, 128)); err != nil {
		return err
	}
	old := now.UTC().AddDate(0, 0, -frontHistory-7).Format(dayLayout)
	for _, statement := range []string{"DELETE FROM frontpage_stories WHERE day<?", "DELETE FROM frontpage_days WHERE day<?"} {
		if _, err := tx.ExecContext(ctx, statement, old); err != nil {
			return err
		}
	}
	// What was picked for a member hints at their reading, so it is kept
	// only while the shelf can show it.
	if _, err := tx.ExecContext(ctx, "DELETE FROM frontpage_picks WHERE day<?", now.UTC().AddDate(0, 0, -picksDays-1).Format(dayLayout)); err != nil {
		return err
	}
	return tx.Commit()
}

// frontSourceState is when a front page was last asked and how that went.
type frontSourceState struct {
	Checked, Failures int64
	ETag, Modified    string
}

func (s *Store) frontSource(ctx context.Context, source string) (frontSourceState, error) {
	var st frontSourceState
	err := s.DB.QueryRowContext(ctx, "SELECT checked,failures,etag,modified FROM frontpage_sources WHERE source=?", source).Scan(&st.Checked, &st.Failures, &st.ETag, &st.Modified)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	return st, err
}

func (s *Store) frontSourceFailed(ctx context.Context, source string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO frontpage_sources(source,checked,failures) VALUES(?,?,1)
 ON CONFLICT(source) DO UPDATE SET checked=excluded.checked,failures=failures+1`, source, now.Unix())
	return err
}

// waits says whether a front page that failed should be left alone for now:
// 10 minutes after the first failure, doubling to at most 12 hours.
func (st frontSourceState) waits(now time.Time) bool {
	if st.Failures == 0 {
		return false
	}
	wait := min(12*time.Hour, 10*time.Minute<<min(st.Failures-1, 7))
	return now.Sub(time.Unix(st.Checked, 0)) < wait
}

// missingDays is the newest run of up to frontSpan finished days that have
// not been read, given the ones that have. ok is false when none are missing.
func missingDays(have map[string]bool, now time.Time) (first, last time.Time, ok bool) {
	day := now.UTC().Add(-frontSettles).Truncate(24*time.Hour).AddDate(0, 0, -1)
	for back := range frontHistory {
		d := day.AddDate(0, 0, -back)
		if have[d.Format(dayLayout)] {
			if ok {
				break
			}
			continue
		}
		if !ok {
			last, ok = d, true
		}
		first = d
		if last.Sub(first) == (frontSpan-1)*24*time.Hour {
			break
		}
	}
	return first, last, ok
}

// openSince is the start of the oldest day that has not settled.
func openSince(now time.Time) time.Time {
	return now.UTC().Add(-frontSettles).Truncate(24 * time.Hour)
}

func (s *Store) frontDays(ctx context.Context, source string) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT day FROM frontpage_days WHERE source=?", source)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	have := map[string]bool{}
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			return nil, err
		}
		have[day] = true
	}
	return have, rows.Err()
}

// StartFrontPages does the next bit of front page work in the background,
// unless some is already running.
func (a *App) StartFrontPages(now time.Time) {
	if a.ctx.Err() != nil || !a.frontRunning.TryLock() {
		return
	}
	a.wg.Go(func() {
		defer a.frontRunning.Unlock()
		if err := a.readFrontPages(a.ctx, now); err != nil && a.ctx.Err() == nil {
			slog.Warn("front page check failed", "error", err)
		}
	})
}

// readFrontPages asks Hacker News and at most one feed, and looks at one
// recurring site. The year before a server started arrives a week at a
// time, over about an hour.
func (a *App) readFrontPages(ctx context.Context, now time.Time) error {
	on, err := a.Store.FrontPagesEnabled(ctx)
	if err != nil || !on {
		return err
	}
	return errors.Join(a.readHN(ctx, now), a.readNextFeed(ctx, now), a.checkFrontSite(ctx, now))
}

func (a *App) readHN(ctx context.Context, now time.Time) error {
	state, err := a.Store.frontSource(ctx, frontHN)
	if err != nil || state.waits(now) {
		return err
	}
	have, err := a.Store.frontDays(ctx, frontHN)
	if err != nil {
		return err
	}
	if asked, err := a.readHNToday(ctx, now); err != nil || asked {
		return err
	}
	first, last, missing := missingDays(have, now)
	if !missing {
		return nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	stories, whole, err := a.Fetcher.hnDays(fetchCtx, first, last, frontPoints)
	if err == nil && !whole && first.Before(last) {
		// Too many for one answer: take the newest day alone.
		first = last
		stories, _, err = a.Fetcher.hnDays(fetchCtx, first, last, frontPoints)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.Join(err, a.Store.frontSourceFailed(ctx, frontHN, now))
	}
	var days []string
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(dayLayout))
	}
	return a.Store.saveFrontStories(ctx, frontHN, stories, days, "", "", now)
}

// readHNToday reads the days that have not settled, once an hour. asked is
// false when that was not due, which leaves this minute to the past.
func (a *App) readHNToday(ctx context.Context, now time.Time) (asked bool, err error) {
	state, err := a.Store.frontSource(ctx, frontHNToday)
	if err != nil || state.waits(now) || state.Failures == 0 && now.Sub(time.Unix(state.Checked, 0)) < frontHNEvery {
		return false, err
	}
	first, last := openSince(now), now.UTC().Truncate(24*time.Hour)
	fetchCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	stories, _, err := a.Fetcher.hnDays(fetchCtx, first, last, frontRising)
	if err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		return true, errors.Join(err, a.Store.frontSourceFailed(ctx, frontHNToday, now))
	}
	// One that counted while it was climbing keeps its points up to date.
	known := map[string]bool{}
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		stored, err := a.Store.frontStories(ctx, d.Format(dayLayout))
		if err != nil {
			return true, err
		}
		for _, f := range stored {
			known[f.Source+f.Key] = true
		}
	}
	posted := map[string]time.Time{}
	var counted []frontStory
	for _, f := range stories {
		if f.Points >= frontPoints || f.pace(now) >= frontPace || known[f.Source+f.Key] {
			counted = append(counted, f)
			posted[f.Key] = f.Posted
		}
	}
	if err := a.Store.saveFrontStories(ctx, frontHNToday, counted, nil, "", "", now); err != nil {
		return true, err
	}
	a.frontPosted.Store(&posted)
	return true, nil
}

// frontStatus is what the owner sees about the checks.
type frontStatus struct {
	Enabled     bool
	Days, Sites int
	Failing     []string
}

func (s *Store) frontStatus(ctx context.Context) (frontStatus, error) {
	var st frontStatus
	if err := s.DB.QueryRowContext(ctx, `SELECT frontpages,(SELECT count(*) FROM frontpage_days WHERE source='hn'),(SELECT count(*) FROM frontpage_sites WHERE feed<>'')
 FROM instance_options WHERE id=1`).Scan(&st.Enabled, &st.Days, &st.Sites); err != nil {
		return st, err
	}
	rows, err := s.DB.QueryContext(ctx, "SELECT source FROM frontpage_sources WHERE failures>2 ORDER BY source")
	if err != nil {
		return st, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			return st, err
		}
		if source == frontHNToday {
			source = frontHN
		}
		if name := frontName(source); name != "" && !slices.Contains(st.Failing, name) {
			st.Failing = append(st.Failing, name)
		}
	}
	return st, rows.Err()
}

// saveFrontPages serves POST /admin/front-pages, the owner's switch.
func (a *App) saveFrontPages(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	values := r.PostForm["enabled"]
	if len(values) > 1 || len(values) == 1 && values[0] != "true" {
		a.bad(w, r, "Choose whether Tidings reads the front pages")
		return
	}
	err := a.Store.SetFrontPages(r.Context(), current(r).User.ID, len(values) == 1)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin?notice=front-pages#front-pages", http.StatusSeeOther)
}
