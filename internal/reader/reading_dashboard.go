// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/airencracken/comfylib/displaytime"
)

// A member's reading history backs the Your reading page: what they read,
// saved, skipped and opened, by source, tag and publisher topic, over a
// window they choose. Only the member sees it. The owner can turn it off,
// which also deletes it.
const (
	// readingHistoryDays is how long history is kept, and so the furthest
	// back a custom window can start.
	readingHistoryDays = 365
	// readingDashboardRows is how many rows each ranking shows.
	readingDashboardRows = 10
	readingDateLayout    = "2006-01-02"
)

// readingPresets are the windows offered as one-click choices, in days.
var readingPresets = []int{7, 30, 90}

// Reading actions recorded in reading_events.
const (
	readingRead    = "read"
	readingSaved   = "saved"
	readingSkipped = "skipped"
	readingOpened  = "opened"
)

// recordReading notes that the member took (on) or undid (off) an action on
// a story, inside the transaction that changed it. Nothing is recorded while
// the owner has reading history turned off. Each write also prunes the
// member's history older than a year.
func recordReading(ctx context.Context, tx *sql.Tx, uid, id int64, kind string, on bool, now time.Time) error {
	if !on {
		_, err := tx.ExecContext(ctx, "DELETE FROM reading_events WHERE user_id=? AND entry_id=? AND kind=?", uid, id, kind)
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO reading_events(user_id,entry_id,kind,at)
SELECT ?,?,?,? WHERE (SELECT reading_dashboard FROM instance_options WHERE id=1)=1
ON CONFLICT(user_id,entry_id,kind) DO UPDATE SET at=excluded.at`, uid, id, kind, now.Unix())
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM reading_events WHERE user_id=? AND at<?", uid, now.AddDate(0, 0, -readingHistoryDays).Unix())
	return err
}

// ReadingDashboardEnabled reports the owner's switch.
func (s *Store) ReadingDashboardEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	err := s.DB.QueryRowContext(ctx, "SELECT reading_dashboard FROM instance_options WHERE id=1").Scan(&enabled)
	return enabled, err
}

// SetReadingDashboard stores the owner's switch. Turning it off deletes
// every member's reading history in the same transaction.
func (s *Store) SetReadingDashboard(ctx context.Context, actor int64, enabled bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE instance_options SET reading_dashboard=? WHERE id=1
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)`, enabled, actor)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	if !enabled {
		if _, err = tx.ExecContext(ctx, "DELETE FROM reading_events"); err != nil {
			return err
		} // Front page picks name subjects from members' reading.
		if _, err = tx.ExecContext(ctx, "DELETE FROM frontpage_picks"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// clearReadingHistory deletes one member's history.
func (s *Store) clearReadingHistory(ctx context.Context, uid int64) (int64, error) {
	// Front page picks name subjects from the member's reading, so they go
	// first: a failure in between leaves the history to clear again.
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM frontpage_picks WHERE user_id=?", uid); err != nil {
		return 0, err
	}
	result, err := s.DB.ExecContext(ctx, "DELETE FROM reading_events WHERE user_id=?", uid)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// readingWindow is the span the page reports on: [From, Until), whole days
// in the member's time zone, today included.
type readingWindow struct {
	From, Until time.Time
	// Days is the preset chosen, or 0 for custom dates.
	Days int
	// FromDate and ToDate fill the custom date fields, ToDate inclusive.
	FromDate, ToDate string
}

// readingProblem is a window the page refuses, worded for the member.
type readingProblem string

func (p readingProblem) Error() string { return string(p) }

const (
	errReadingDates  readingProblem = "Choose dates as year-month-day, with the start on or before the end."
	errReadingRange  readingProblem = "Choose a preset window of 7, 30 or 90 days."
	errReadingFuture readingProblem = "Choose dates that are not in the future."
	errReadingOld    readingProblem = "Reading history goes back 365 days. Choose a later start date."
)

// parseReadingWindow reads ?days=7|30|90, or ?from=&to= dates in the
// member's time zone, the end date inclusive. No parameters means 30 days.
func parseReadingWindow(q url.Values, location *time.Location, now time.Time) (readingWindow, error) {
	for _, key := range []string{"days", "from", "to"} {
		if len(q[key]) > 1 {
			return readingWindow{}, errReadingDates
		}
	}
	now = now.In(location)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, location)
	oldest := today.AddDate(0, 0, -readingHistoryDays)
	from, to := strings.TrimSpace(q.Get("from")), strings.TrimSpace(q.Get("to"))
	if from == "" && to == "" {
		days := 30
		if raw := q.Get("days"); raw != "" {
			days = 0
			for _, preset := range readingPresets {
				if raw == fmt.Sprint(preset) {
					days = preset
				}
			}
			if days == 0 {
				return readingWindow{}, errReadingRange
			}
		}
		start := today.AddDate(0, 0, 1-days)
		return readingWindow{From: start, Until: today.AddDate(0, 0, 1), Days: days, FromDate: start.Format(readingDateLayout), ToDate: today.Format(readingDateLayout)}, nil
	}
	if q.Get("days") != "" {
		return readingWindow{}, errReadingDates
	}
	if from == "" {
		from = oldest.Format(readingDateLayout)
	}
	if to == "" {
		to = today.Format(readingDateLayout)
	}
	start, err := time.ParseInLocation(readingDateLayout, from, location)
	if err != nil {
		return readingWindow{}, errReadingDates
	}
	end, err := time.ParseInLocation(readingDateLayout, to, location)
	if err != nil {
		return readingWindow{}, errReadingDates
	}
	if start.After(today) || end.After(today) {
		return readingWindow{}, errReadingFuture
	}
	if end.Before(start) {
		return readingWindow{}, errReadingDates
	}
	if start.Before(oldest) {
		return readingWindow{}, errReadingOld
	}
	// The end date is inclusive: the window runs to the next midnight.
	until := time.Date(end.Year(), end.Month(), end.Day()+1, 0, 0, 0, 0, location)
	return readingWindow{From: start, Until: until, FromDate: start.Format(readingDateLayout), ToDate: end.Format(readingDateLayout)}, nil
}

// readingCounts are a member's actions within a window.
type readingCounts struct {
	Read, Saved, Skipped, Opened int
}

// SkipShare is the share of stories decided on that were skipped, as a
// whole percentage, or -1 when nothing was read or skipped.
func (c readingCounts) SkipShare() int {
	if c.Read+c.Skipped == 0 {
		return -1
	}
	return c.Skipped * 100 / (c.Read + c.Skipped)
}

// readingRow is one source, tag or topic with its counts.
type readingRow struct {
	Label string
	// FeedID links a source row; Tag a tag row.
	FeedID int64
	Tag    string
	readingCounts
}

// readingRanking is one dimension's most read and most skipped rows.
type readingRanking struct {
	MostRead, MostSkipped []readingRow
	// Bars draw both rankings as one two-sided chart.
	Bars []readingBar
}

// readingDashboard is the Your reading page.
type readingDashboard struct {
	Enabled bool
	Window  readingWindow
	Presets []int
	Error   string
	Notice  string
	Total   readingCounts
	// Mix splits Total into the segmented bar; Calendar is the day-by-day
	// heatmap, and ActiveDays its table view.
	Mix        []mixSegment
	Calendar   []calendarWeek
	ActiveDays []readingDay
	Sources    readingRanking
	Tags       readingRanking
	Topics     readingRanking
	Empty      bool
	History    int
	MaxDays    int
	Earliest   string
	Today      string
}

// readingSummary gathers the member's history within the window.
func (s *Store) readingSummary(ctx context.Context, uid int64, w readingWindow) (readingDashboard, error) {
	d := readingDashboard{Window: w}
	from, until := w.From.Unix(), w.Until.Unix()
	err := s.DB.QueryRowContext(ctx, `SELECT coalesce(sum(kind='read'),0),coalesce(sum(kind='saved'),0),coalesce(sum(kind='skipped'),0),coalesce(sum(kind='opened'),0)
FROM reading_events WHERE user_id=? AND at>=? AND at<?`, uid, from, until).Scan(&d.Total.Read, &d.Total.Saved, &d.Total.Skipped, &d.Total.Opened)
	if err != nil {
		return d, err
	}
	d.Empty = d.Total == readingCounts{}
	if d.Empty {
		return d, nil
	}
	const counts = `sum(r.kind='read'),sum(r.kind='saved'),sum(r.kind='skipped'),sum(r.kind='opened')`
	sources, err := readingRows(ctx, s.DB, `SELECT f.title,CASE WHEN f.url=? THEN 0 ELSE f.id END,'',`+counts+` FROM reading_events r
JOIN entries e ON e.id=r.entry_id JOIN feeds f ON f.id=e.feed_id
WHERE r.user_id=? AND r.at>=? AND r.at<? GROUP BY f.id`, savedPagesURL, uid, from, until)
	if err != nil {
		return d, err
	}
	tags, err := readingRows(ctx, s.DB, `SELECT t.tag,0,t.tag,`+counts+` FROM reading_events r
JOIN entries e ON e.id=r.entry_id JOIN subscription_tags t ON t.user_id=r.user_id AND t.feed_id=e.feed_id
WHERE r.user_id=? AND r.at>=? AND r.at<? GROUP BY t.tag`, uid, from, until)
	if err != nil {
		return d, err
	}
	labels, err := readingRows(ctx, s.DB, `SELECT topic.value,0,'',`+counts+` FROM reading_events r
JOIN story_topics st ON st.entry_id=r.entry_id JOIN json_each(st.labels) topic
WHERE r.user_id=? AND r.at>=? AND r.at<? AND topic.type='text' GROUP BY topic.value`, uid, from, until)
	if err != nil {
		return d, err
	}
	d.Sources, d.Tags, d.Topics = rankReading(sources), rankReading(tags), rankReading(mergeTopics(labels))
	for _, r := range []*readingRanking{&d.Sources, &d.Tags, &d.Topics} {
		r.Bars = readingBars(*r)
	}
	days, err := s.readingDays(ctx, uid, w)
	if err != nil {
		return d, err
	}
	d.Mix, d.Calendar = readingMix(d.Total), readingCalendar(days)
	for _, day := range days {
		if day.Read+day.Saved+day.Skipped > 0 {
			d.ActiveDays = append(d.ActiveDays, day)
		}
	}
	return d, nil
}

func readingRows(ctx context.Context, db *sql.DB, query string, args ...any) ([]readingRow, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []readingRow
	for rows.Next() {
		var row readingRow
		if err := rows.Scan(&row.Label, &row.FeedID, &row.Tag, &row.Read, &row.Saved, &row.Skipped, &row.Opened); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// mergeTopics joins publisher labels that differ only in case or
// punctuation ("Sport", "sport"), keeping the most used spelling.
func mergeTopics(rows []readingRow) []readingRow {
	merged := map[string]*readingRow{}
	uses := map[string]int{}
	var order []string
	for _, row := range rows {
		key := interestWords(row.Label)
		if key == "" {
			continue
		}
		total := row.Read + row.Saved + row.Skipped + row.Opened
		m := merged[key]
		if m == nil {
			copied := row
			merged[key], uses[key] = &copied, total
			order = append(order, key)
			continue
		}
		if total > uses[key] {
			m.Label, uses[key] = row.Label, total
		}
		m.Read += row.Read
		m.Saved += row.Saved
		m.Skipped += row.Skipped
		m.Opened += row.Opened
	}
	out := make([]readingRow, 0, len(order))
	for _, key := range order {
		out = append(out, *merged[key])
	}
	return out
}

// rankReading orders rows two ways: by stories read (then opened and
// saved), and by stories skipped (then by skip share). Rows with nothing
// in a ranking are left out of it.
func rankReading(rows []readingRow) readingRanking {
	byLabel := func(a, b readingRow) int { return cmp.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)) }
	read := slices.DeleteFunc(slices.Clone(rows), func(r readingRow) bool { return r.Read+r.Opened+r.Saved == 0 })
	slices.SortStableFunc(read, func(a, b readingRow) int {
		return cmp.Or(cmp.Compare(b.Read, a.Read), cmp.Compare(b.Opened, a.Opened), cmp.Compare(b.Saved, a.Saved), byLabel(a, b))
	})
	skipped := slices.DeleteFunc(slices.Clone(rows), func(r readingRow) bool { return r.Skipped == 0 })
	slices.SortStableFunc(skipped, func(a, b readingRow) int {
		return cmp.Or(cmp.Compare(b.Skipped, a.Skipped), cmp.Compare(b.SkipShare(), a.SkipShare()), byLabel(a, b))
	})
	return readingRanking{MostRead: read[:min(len(read), readingDashboardRows)], MostSkipped: skipped[:min(len(skipped), readingDashboardRows)]}
}

// readingSection and readingRowAction carry the page into the ranking
// templates, which need its CSRF token and return path for their forms.
type readingSection struct {
	Page            page
	ID, Title, Kind string
	Ranking         readingRanking
}

type readingRowAction struct {
	Page page
	Kind string
	Row  readingRow
}

func readingSectionView(p page, id, title, kind string, ranking readingRanking) readingSection {
	return readingSection{Page: p, ID: id, Title: title, Kind: kind, Ranking: ranking}
}

func readingRowView(p page, kind string, row readingRow) readingRowAction {
	return readingRowAction{Page: p, Kind: kind, Row: row}
}

// readingPage serves GET /reading.
func (a *App) readingPage(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	enabled, err := a.Store.ReadingDashboardEnabled(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	location := displaytime.New(u.Timezone).Location()
	now := time.Now()
	d := readingDashboard{Enabled: enabled, Presets: readingPresets, MaxDays: readingHistoryDays,
		Earliest: now.In(location).AddDate(0, 0, -readingHistoryDays).Format(readingDateLayout), Today: now.In(location).Format(readingDateLayout)}
	status := http.StatusOK
	if enabled {
		window, werr := parseReadingWindow(r.URL.Query(), location, now)
		if werr != nil {
			status, d.Error = http.StatusBadRequest, werr.Error()
			window, _ = parseReadingWindow(url.Values{}, location, now)
		}
		summary, err := a.Store.readingSummary(r.Context(), u.ID, window)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		summary.Enabled, summary.Presets, summary.Error, summary.MaxDays, summary.Earliest, summary.Today = true, d.Presets, d.Error, d.MaxDays, d.Earliest, d.Today
		d = summary
		if err := a.Store.DB.QueryRowContext(r.Context(), "SELECT count(*) FROM reading_events WHERE user_id=?", u.ID).Scan(&d.History); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if r.URL.Query().Get("notice") == "reading-cleared" {
		d.Notice = "Your reading history was cleared."
	}
	a.render(w, r, page{Title: "Your reading", Kind: "reading", Reading: &d}, status)
}

// clearReading serves POST /reading/clear. It asks for a ticked box, and
// whose history it clears comes only from the session.
func (a *App) clearReading(w http.ResponseWriter, r *http.Request) {
	if values := r.PostForm["confirm"]; len(values) != 1 || values[0] != "yes" {
		a.bad(w, r, "Tick the box to confirm clearing your reading history.")
		return
	}
	if _, err := a.Store.clearReadingHistory(r.Context(), current(r).User.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/reading?notice=reading-cleared", http.StatusSeeOther)
}

// readingReturn is where a form posted from Your reading goes back to, with
// the window the member had chosen, or "" for any other form.
func readingReturn(r *http.Request) string {
	if r.PostForm.Get("from") != "reading" {
		return ""
	}
	target := back(r)
	if target != "/reading" && !strings.HasPrefix(target, "/reading?") {
		return "/reading"
	}
	return target
}

// saveReadingDashboard serves POST /admin/reading, the owner's switch.
func (a *App) saveReadingDashboard(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	values := r.PostForm["enabled"]
	if len(values) > 1 || len(values) == 1 && values[0] != "true" {
		a.bad(w, r, "Choose whether members keep a reading history")
		return
	}
	err := a.Store.SetReadingDashboard(r.Context(), current(r).User.ID, len(values) == 1)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin?notice=reading-dashboard#reading-dashboard", http.StatusSeeOther)
}
