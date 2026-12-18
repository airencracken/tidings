// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

// readingEvents lists a member's history as "entry:kind" pairs, sorted.
func readingEvents(t *testing.T, s *Store, uid int64) []string {
	t.Helper()
	rows, err := s.DB.Query("SELECT entry_id,kind FROM reading_events WHERE user_id=? ORDER BY entry_id,kind", uid)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d:%s", id, kind))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func readingEvent(t *testing.T, s *Store, uid, id int64, kind string, at time.Time) {
	t.Helper()
	if _, err := s.DB.Exec("INSERT INTO reading_events(user_id,entry_id,kind,at) VALUES(?,?,?,?)", uid, id, kind, at.Unix()); err != nil {
		t.Fatal(err)
	}
}

func TestParseReadingWindow(t *testing.T) {
	t.Parallel()
	york, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 15, 30, 0, 0, york)
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, york) }
	for _, c := range []struct {
		query       string
		from, until time.Time
		days        int
		fromDate    string
		toDate      string
		err         error
	}{
		{"", day(2026, 11, 17), day(2026, 12, 17), 30, "2026-11-17", "2026-12-16", nil},
		{"days=7", day(2026, 12, 10), day(2026, 12, 17), 7, "2026-12-10", "2026-12-16", nil},
		{"days=30", day(2026, 11, 17), day(2026, 12, 17), 30, "2026-11-17", "2026-12-16", nil},
		{"days=90", day(2026, 9, 18), day(2026, 12, 17), 90, "2026-09-18", "2026-12-16", nil},
		{"from=2026-12-01&to=2026-12-01", day(2026, 12, 1), day(2026, 12, 2), 0, "2026-12-01", "2026-12-01", nil},
		// The window crosses the end of daylight saving time on November 1.
		{"from=2026-10-31&to=2026-11-01", day(2026, 10, 31), day(2026, 11, 2), 0, "2026-10-31", "2026-11-01", nil},
		{"from=2026-12-16&to=2026-12-16", day(2026, 12, 16), day(2026, 12, 17), 0, "2026-12-16", "2026-12-16", nil},
		{"from=2026-12-01", day(2026, 12, 1), day(2026, 12, 17), 0, "2026-12-01", "2026-12-16", nil},
		{"to=2026-12-01", day(2025, 12, 16), day(2026, 12, 2), 0, "2025-12-16", "2026-12-01", nil},
		{"from=+2026-12-01+&to=2026-12-02", day(2026, 12, 1), day(2026, 12, 3), 0, "2026-12-01", "2026-12-02", nil},
		{"days=14", time.Time{}, time.Time{}, 0, "", "", errReadingRange},
		{"days=0", time.Time{}, time.Time{}, 0, "", "", errReadingRange},
		{"days=-7", time.Time{}, time.Time{}, 0, "", "", errReadingRange},
		{"days=07", time.Time{}, time.Time{}, 0, "", "", errReadingRange},
		{"days=7.0", time.Time{}, time.Time{}, 0, "", "", errReadingRange},
		{"days=7&days=30", time.Time{}, time.Time{}, 0, "", "", errReadingDates},
		{"from=2026-12-01&from=2026-12-02", time.Time{}, time.Time{}, 0, "", "", errReadingDates},
		{"days=7&from=2026-12-01", time.Time{}, time.Time{}, 0, "", "", errReadingDates},
		{"from=2026-12-02&to=2026-12-01", time.Time{}, time.Time{}, 0, "", "", errReadingDates},
		{"from=12/01/2026&to=2026-12-02", time.Time{}, time.Time{}, 0, "", "", errReadingDates},
		{"from=2026-02-30", time.Time{}, time.Time{}, 0, "", "", errReadingDates},
		{"from=2026-12-1", time.Time{}, time.Time{}, 0, "", "", errReadingDates},
		{"from=2026-12-17", time.Time{}, time.Time{}, 0, "", "", errReadingFuture},
		{"from=2026-12-01&to=2026-12-17", time.Time{}, time.Time{}, 0, "", "", errReadingFuture},
		{"from=2025-12-15", time.Time{}, time.Time{}, 0, "", "", errReadingOld},
		{"from=0001-01-01", time.Time{}, time.Time{}, 0, "", "", errReadingOld},
	} {
		q, err := url.ParseQuery(c.query)
		if err != nil {
			t.Fatal(err)
		}
		w, err := parseReadingWindow(q, york, now)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%q: error %v, want %v", c.query, err, c.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", c.query, err)
			continue
		}
		if !w.From.Equal(c.from) || !w.Until.Equal(c.until) || w.Days != c.days || w.FromDate != c.fromDate || w.ToDate != c.toDate {
			t.Errorf("%q: got %v to %v (%d days, %s to %s), want %v to %v (%d days, %s to %s)", c.query,
				w.From, w.Until, w.Days, w.FromDate, w.ToDate, c.from, c.until, c.days, c.fromDate, c.toDate)
		}
	}
}

func TestReadingProblemsMatchTheLimits(t *testing.T) {
	t.Parallel()
	if !strings.Contains(errReadingOld.Error(), fmt.Sprint(readingHistoryDays, " days")) {
		t.Fatalf("%q does not name the %d day limit", errReadingOld, readingHistoryDays)
	}
	for _, days := range readingPresets {
		if !strings.Contains(errReadingRange.Error(), fmt.Sprint(days)) {
			t.Fatalf("%q does not offer %d days", errReadingRange, days)
		}
	}
}

// Late in the evening the member's date is still today while UTC's is
// tomorrow: the window follows the member's date.
func TestParseReadingWindowUsesMemberDate(t *testing.T) {
	t.Parallel()
	york, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	late := time.Date(2026, 12, 16, 22, 0, 0, 0, york)
	w, err := parseReadingWindow(url.Values{"days": {"7"}}, york, late)
	if err != nil || w.ToDate != "2026-12-16" || !w.Until.Equal(time.Date(2026, 12, 17, 0, 0, 0, 0, york)) {
		t.Fatalf("window %+v %v", w, err)
	}
	if _, err := parseReadingWindow(url.Values{"from": {"2026-12-17"}}, york, late); !errors.Is(err, errReadingFuture) {
		t.Fatal("UTC's date was taken for today", err)
	}
}

// Any valid pair of dates gives a window that starts at the first
// midnight, ends at the midnight after the last day, and round-trips.
func TestParseReadingWindowProperty(t *testing.T) {
	t.Parallel()
	zones := []string{"UTC", "America/New_York", "Europe/London", "Pacific/Auckland", "Asia/Kolkata", "Pacific/Chatham"}
	now := time.Date(2026, 12, 16, 23, 59, 0, 0, time.UTC)
	check := func(zone uint8, a, b uint16) bool {
		location, err := time.LoadLocation(zones[int(zone)%len(zones)])
		if err != nil {
			return false
		}
		today := now.In(location)
		start := time.Date(today.Year(), today.Month(), today.Day()-int(a%readingHistoryDays), 0, 0, 0, 0, location)
		end := time.Date(today.Year(), today.Month(), today.Day()-int(b%readingHistoryDays), 0, 0, 0, 0, location)
		if end.Before(start) {
			start, end = end, start
		}
		q := url.Values{"from": {start.Format(readingDateLayout)}, "to": {end.Format(readingDateLayout)}}
		w, err := parseReadingWindow(q, location, now)
		if err != nil {
			return false
		}
		days := 0
		for d := start; d.Before(w.Until); d = d.AddDate(0, 0, 1) {
			days++
		}
		again, err := parseReadingWindow(url.Values{"from": {w.FromDate}, "to": {w.ToDate}}, location, now)
		return w.From.Equal(start) && w.Until.Equal(end.AddDate(0, 0, 1)) && w.From.Before(w.Until) &&
			days == int(end.Sub(start).Hours()/24+0.5)+1 && err == nil && again == w
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
	// Arbitrary text never panics, and is either refused or a sane window.
	garbage := func(days, from, to string) bool {
		w, err := parseReadingWindow(url.Values{"days": {days}, "from": {from}, "to": {to}}, time.UTC, now)
		return err != nil || w.From.Before(w.Until) && !w.Until.After(now.AddDate(0, 0, 1))
	}
	if err := quick.Check(garbage, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
}

func TestReadingHistoryFollowsMemberActions(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := t.Context()
	feed := recommendationSource(t, s, 2, "history-actions", false)
	recommendationSource(t, s, 3, "history-actions", false)
	now := time.Now()
	one := recommendationStory(t, s, feed.ID, 0, "First story", now)
	two := recommendationStory(t, s, feed.ID, 0, "Second story", now)
	three := recommendationStory(t, s, feed.ID, 0, "Third story", now)
	version := recommendationStory(t, s, feed.ID, 0, "A version of the third", now)
	if _, err := s.DB.Exec("INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", version, three); err != nil {
		t.Fatal(err)
	}
	step := func(name string, want []string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := readingEvents(t, s, 2); !slices.Equal(got, want) {
			t.Fatalf("%s: history %q, want %q", name, got, want)
		}
	}
	e := func(id int64, kind string) string { return fmt.Sprintf("%d:%s", id, kind) }
	step("read", []string{e(one, "read")}, s.SetState(ctx, 2, one, "read", true))
	step("skip", []string{e(one, "read"), e(two, "skipped")}, s.SetState(ctx, 2, two, "skipped", true))
	step("save a skipped story", []string{e(one, "read"), e(two, "saved")}, s.SetState(ctx, 2, two, "saved", true))
	step("unsave", []string{e(one, "read")}, s.SetState(ctx, 2, two, "saved", false))
	step("unread", nil, s.SetState(ctx, 2, one, "read", false))
	step("open", []string{e(one, "opened")}, s.recordStoryVisit(ctx, 2, one, now))
	// Only the stories on the page count, not versions marked with them.
	step("mark page", []string{e(one, "opened"), e(three, "read")}, s.markPage(ctx, 2, []int64{three}, true))
	var versionRead bool
	if err := s.DB.QueryRow("SELECT read FROM states WHERE user_id=2 AND entry_id=?", version).Scan(&versionRead); err != nil || !versionRead {
		t.Fatal("the version was not marked read with its story", err)
	}
	if got := readingEvents(t, s, 3); got != nil {
		t.Fatalf("another member's history changed: %q", got)
	}
	// A story the member cannot see records nothing.
	hidden := recommendationSource(t, s, 3, "history-hidden", false)
	secret := recommendationStory(t, s, hidden.ID, 0, "Only for bob", now)
	if err := s.SetState(ctx, 2, secret, "read", true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("a hidden story was marked", err)
	}
	if slices.Contains(readingEvents(t, s, 2), e(secret, "read")) {
		t.Fatal("a hidden story entered the history")
	}
	// Doing it again moves the time forward rather than adding a row.
	if _, err := s.DB.Exec("UPDATE reading_events SET at=1 WHERE user_id=2 AND entry_id=?", three); err != nil {
		t.Fatal(err)
	}
	step("read again", []string{e(one, "opened"), e(three, "read")}, s.SetState(ctx, 2, three, "read", true))
	var at int64
	if err := s.DB.QueryRow("SELECT at FROM reading_events WHERE user_id=2 AND entry_id=? AND kind='read'", three).Scan(&at); err != nil || at < now.Unix()-5 {
		t.Fatal("reading again kept the old time", at, err)
	}
}

func TestReadingHistoryPrunesAfterAYear(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "history-prune", false)
	recommendationSource(t, s, 3, "history-prune", false)
	now := time.Now()
	old := recommendationStory(t, s, feed.ID, 0, "Old story", now)
	edge := recommendationStory(t, s, feed.ID, 0, "Edge story", now)
	fresh := recommendationStory(t, s, feed.ID, 0, "Fresh story", now)
	readingEvent(t, s, 2, old, readingRead, now.AddDate(0, 0, -readingHistoryDays).Add(-time.Hour))
	readingEvent(t, s, 2, edge, readingRead, now.AddDate(0, 0, -readingHistoryDays).Add(time.Hour))
	readingEvent(t, s, 3, old, readingRead, now.AddDate(-2, 0, 0))
	if err := s.SetState(t.Context(), 2, fresh, "read", true); err != nil {
		t.Fatal(err)
	}
	want := []string{fmt.Sprintf("%d:read", edge), fmt.Sprintf("%d:read", fresh)}
	if got := readingEvents(t, s, 2); !slices.Equal(got, want) {
		t.Fatalf("history after pruning %q, want %q", got, want)
	}
	// Each member's own writes prune only their own history.
	if got := readingEvents(t, s, 3); len(got) != 1 {
		t.Fatalf("another member's history was pruned: %q", got)
	}
}

func TestReadingHistorySwitch(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := t.Context()
	feed := recommendationSource(t, s, 2, "history-switch", false)
	recommendationSource(t, s, 3, "history-switch", false)
	story := recommendationStory(t, s, feed.ID, 0, "Switch story", time.Now())
	if on, err := s.ReadingDashboardEnabled(ctx); err != nil || !on {
		t.Fatal("reading history should start on", on, err)
	}
	for _, uid := range []int64{2, 3} {
		if err := s.SetState(ctx, uid, story, "read", true); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetReadingDashboard(ctx, 2, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("a member turned reading history off", err)
	}
	if _, err := s.DB.Exec("INSERT INTO users(id,username,password,owner,suspended) VALUES(4,'paused','x',1,1)"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetReadingDashboard(ctx, 4, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("a suspended owner turned reading history off", err)
	}
	if on, _ := s.ReadingDashboardEnabled(ctx); !on || len(readingEvents(t, s, 2)) != 1 {
		t.Fatal("a refused change altered the switch or history")
	}
	if err := s.SetReadingDashboard(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.DB.QueryRow("SELECT count(*) FROM reading_events").Scan(&left); err != nil || left != 0 {
		t.Fatal("turning reading history off kept history", left, err)
	}
	if err := s.SetState(ctx, 2, story, "saved", true); err != nil {
		t.Fatal(err)
	}
	if err := s.recordStoryVisit(ctx, 2, story, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := readingEvents(t, s, 2); got != nil {
		t.Fatalf("history was recorded while off: %q", got)
	}
	if err := s.SetReadingDashboard(ctx, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, 2, story, "read", true); err != nil {
		t.Fatal(err)
	}
	if got := readingEvents(t, s, 2); len(got) != 1 {
		t.Fatalf("turning it back on did not record: %q", got)
	}
}

// Recording happens inside the action's transaction: if it fails, the
// action does not happen, and turning the switch off is all or nothing.
func TestReadingHistoryAtomicity(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := t.Context()
	feed := recommendationSource(t, s, 2, "history-atomic", false)
	story := recommendationStory(t, s, feed.ID, 0, "Atomic story", time.Now())
	if _, err := s.DB.Exec(`CREATE TRIGGER refuse_history BEFORE INSERT ON reading_events BEGIN SELECT RAISE(ABORT,'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, 2, story, "read", true); err == nil {
		t.Fatal("a failed history write was ignored")
	}
	if err := s.markPage(ctx, 2, []int64{story}, false); err == nil {
		t.Fatal("a failed history write was ignored when marking a page")
	}
	if err := s.recordStoryVisit(ctx, 2, story, time.Now()); err == nil {
		t.Fatal("a failed history write was ignored when opening")
	}
	var states, visits int
	if err := s.DB.QueryRow("SELECT (SELECT count(*) FROM states),(SELECT count(*) FROM story_visits)").Scan(&states, &visits); err != nil || states != 0 || visits != 0 {
		t.Fatal("the action happened without its history", states, visits, err)
	}
	if _, err := s.DB.Exec("DROP TRIGGER refuse_history"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, 2, story, "read", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`CREATE TRIGGER keep_history BEFORE DELETE ON reading_events BEGIN SELECT RAISE(ABORT,'kept'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetReadingDashboard(ctx, 1, false); err == nil {
		t.Fatal("turning off succeeded without deleting history")
	}
	if on, err := s.ReadingDashboardEnabled(ctx); err != nil || !on {
		t.Fatal("a failed turn-off left the switch off", on, err)
	}
}

func TestReadingHistorySchema(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "history-schema", false)
	story := recommendationStory(t, s, feed.ID, 0, "Schema story", time.Now())
	for _, bad := range []string{
		fmt.Sprintf("INSERT INTO reading_events(user_id,entry_id,kind,at) VALUES(2,%d,'liked',1)", story),
		fmt.Sprintf("INSERT INTO reading_events(user_id,entry_id,kind,at) VALUES(2,%d,'READ',1)", story),
		fmt.Sprintf("INSERT INTO reading_events(user_id,entry_id,kind,at) VALUES(2,%d,'read',0)", story),
		fmt.Sprintf("INSERT INTO reading_events(user_id,entry_id,kind,at) VALUES(2,%d,'read',NULL)", story),
		fmt.Sprintf("INSERT INTO reading_events(user_id,entry_id,kind,at) VALUES(99,%d,'read',1)", story),
		"INSERT INTO reading_events(user_id,entry_id,kind,at) VALUES(2,999999,'read',1)",
		"UPDATE instance_options SET reading_dashboard=2",
	} {
		if _, err := s.DB.Exec(bad); err == nil {
			t.Errorf("schema accepted %s", bad)
		}
	}
	readingEvent(t, s, 2, story, readingRead, time.Now())
	if _, err := s.DB.Exec("INSERT INTO reading_events(user_id,entry_id,kind,at) VALUES(2,?,'read',5)", story); err == nil {
		t.Error("schema accepted a second row for one action")
	}
	// Removing the story or the member removes the history.
	other := recommendationStory(t, s, feed.ID, 0, "Other story", time.Now())
	readingEvent(t, s, 2, other, readingSkipped, time.Now())
	if _, err := s.DB.Exec("DELETE FROM entries WHERE id=?", story); err != nil {
		t.Fatal(err)
	}
	if got := readingEvents(t, s, 2); len(got) != 1 {
		t.Fatalf("deleting a story kept its history: %q", got)
	}
	if _, err := s.DB.Exec("DELETE FROM users WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB.QueryRow("SELECT count(*) FROM reading_events").Scan(&n); err != nil || n != 0 {
		t.Fatal("removing a member kept their history", n, err)
	}
}

// An upgrade from schema 25 adds the table and the switch, turned on, and
// does not invent history from existing read markers.
func TestReadingHistoryMigrationFromSchema25(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "history-upgrade", false)
	story := recommendationStory(t, s, feed.ID, 0, "Upgrade story", time.Now())
	if err := s.SetState(t.Context(), 2, story, "read", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("DROP TABLE catalog_profile_stories; DROP TABLE catalog_profiles; ALTER TABLE instance_options DROP COLUMN catalog_refresh; DROP TABLE reading_events; ALTER TABLE instance_options DROP COLUMN reading_dashboard; PRAGMA user_version=25"); err != nil {
		t.Fatal(err)
	}
	dir := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var version, events, read int
	var on bool
	if err := upgraded.DB.QueryRow("SELECT (SELECT user_version FROM pragma_user_version),(SELECT count(*) FROM reading_events),(SELECT count(*) FROM states WHERE read=1),(SELECT reading_dashboard FROM instance_options)").Scan(&version, &events, &read, &on); err != nil {
		t.Fatal(err)
	}
	if version != currentSchema || events != 0 || read != 1 || !on {
		t.Fatalf("upgrade: schema %d, %d events, %d read, switch %v", version, events, read, on)
	}
}

func TestReadingHistoryFollowsRestoredStoryToPublisherEntry(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "history-restored", false)
	restored := recommendationStory(t, s, feed.ID, 2, "Restored copy", time.Now())
	if _, err := s.DB.Exec("UPDATE entries SET original_key='canon',url='https://example.org/story/canon' WHERE id=?", restored); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO states(user_id,entry_id,saved) VALUES(2,?,1)", restored); err != nil {
		t.Fatal(err)
	}
	readingEvent(t, s, 2, restored, readingSaved, time.Now())
	applyRepeatStories(t, s, feed, repeatStory("canon", "Restored copy", time.Now().Unix()))
	canonical := repeatID(t, s, feed, "canon")
	if got := readingEvents(t, s, 2); !slices.Equal(got, []string{fmt.Sprintf("%d:saved", canonical)}) {
		t.Fatalf("history after the publisher's entry returned: %q", got)
	}
}

// summaryFixture gives alice two sources, tags and topics, with history
// inside and outside a 30 day window.
func summaryFixture(t *testing.T) (*Store, Feed, Feed) {
	t.Helper()
	s := testStore(t)
	now := time.Now()
	sport := recommendationSource(t, s, 2, "summary-sport", false)
	science := recommendationSource(t, s, 2, "summary-science", false)
	if _, err := s.DB.Exec("INSERT INTO subscription_tags(user_id,feed_id,tag) VALUES(2,?,'Weekend'),(2,?,'Weekday'),(2,?,'Weekend')", sport.ID, science.ID, science.ID); err != nil {
		t.Fatal(err)
	}
	story := func(feed Feed, title, labels string) int64 {
		id := recommendationStory(t, s, feed.ID, 0, title, now)
		if labels != "" {
			if _, err := s.DB.Exec("INSERT INTO story_topics(entry_id,labels) VALUES(?,?)", id, labels); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	recent := now.Add(-24 * time.Hour)
	for i := range 4 {
		readingEvent(t, s, 2, story(sport, fmt.Sprint("Match ", i), `["Sport"]`), readingSkipped, recent)
	}
	readingEvent(t, s, 2, story(sport, "Final", `["sport","Football"]`), readingRead, recent)
	for i := range 3 {
		id := story(science, fmt.Sprint("Comet ", i), `["Space"]`)
		readingEvent(t, s, 2, id, readingRead, recent)
		readingEvent(t, s, 2, id, readingOpened, recent)
	}
	readingEvent(t, s, 2, story(science, "Saved paper", ""), readingSaved, recent)
	// Outside the window, and another member's history, count for nothing.
	readingEvent(t, s, 2, story(science, "Old comet", `["Space"]`), readingSkipped, now.AddDate(0, 0, -60))
	recommendationSource(t, s, 3, "summary-sport", false)
	if _, err := s.DB.Exec("INSERT INTO subscription_tags(user_id,feed_id,tag) VALUES(3,?,'Bob only')", sport.ID); err != nil {
		t.Fatal(err)
	}
	bob := story(sport, "Bob's match", `["Sport"]`)
	readingEvent(t, s, 3, bob, readingRead, recent)
	readingEvent(t, s, 3, bob, readingSkipped, recent)
	return s, sport, science
}

func TestReadingSummaryRanksSourcesTagsAndTopics(t *testing.T) {
	t.Parallel()
	s, sport, science := summaryFixture(t)
	w, err := parseReadingWindow(url.Values{"days": {"30"}}, time.UTC, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.readingSummary(t.Context(), 2, w)
	if err != nil {
		t.Fatal(err)
	}
	if want := (readingCounts{Read: 4, Saved: 1, Skipped: 4, Opened: 3}); d.Total != want || d.Empty {
		t.Fatalf("totals %+v, want %+v", d.Total, want)
	}
	if d.Total.SkipShare() != 50 {
		t.Errorf("skip share %d, want 50", d.Total.SkipShare())
	}
	labels := func(rows []readingRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Label)
		}
		return out
	}
	check := func(name string, got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	check("sources read", labels(d.Sources.MostRead), []string{science.Title, sport.Title})
	check("sources skipped", labels(d.Sources.MostSkipped), []string{sport.Title})
	check("tags read", labels(d.Tags.MostRead), []string{"Weekend", "Weekday"})
	check("tags skipped", labels(d.Tags.MostSkipped), []string{"Weekend"})
	// "Sport" and "sport" are one topic, under the more used spelling.
	check("topics read", labels(d.Topics.MostRead), []string{"Space", "Football", "Sport"})
	check("topics skipped", labels(d.Topics.MostSkipped), []string{"Sport"})
	if got := d.Sources.MostRead[1].readingCounts; got != (readingCounts{Read: 1, Skipped: 4}) {
		t.Errorf("sport counts %+v include another member", got)
	}
	if d.Sources.MostRead[0].FeedID != science.ID || d.Tags.MostRead[0].Tag != "Weekend" {
		t.Error("rows lost their links", d.Sources.MostRead[0], d.Tags.MostRead[0])
	}
	if s := d.Topics.MostSkipped[0]; s.Skipped != 4 || s.Read != 1 || s.SkipShare() != 80 {
		t.Errorf("merged topic counts %+v share %d", s.readingCounts, s.SkipShare())
	}
	empty, err := s.readingSummary(t.Context(), 1, w)
	if err != nil || !empty.Empty || empty.Sources.MostRead != nil {
		t.Fatal("a member with no history got rankings", empty, err)
	}
}

func TestRankReadingProperty(t *testing.T) {
	t.Parallel()
	check := func(seed uint64, n uint8) bool {
		rng := rand.New(rand.NewPCG(seed, 1))
		var rows []readingRow
		for i := range int(n % 40) {
			rows = append(rows, readingRow{Label: fmt.Sprint("row ", i), readingCounts: readingCounts{
				Read: rng.IntN(4), Saved: rng.IntN(2), Skipped: rng.IntN(4), Opened: rng.IntN(3)}})
		}
		r := rankReading(rows)
		if len(r.MostRead) > readingDashboardRows || len(r.MostSkipped) > readingDashboardRows {
			return false
		}
		for i, row := range r.MostRead {
			if row.Read+row.Opened+row.Saved == 0 || i > 0 && row.Read > r.MostRead[i-1].Read {
				return false
			}
		}
		for i, row := range r.MostSkipped {
			if row.Skipped == 0 || i > 0 && row.Skipped > r.MostSkipped[i-1].Skipped {
				return false
			}
		}
		// Nothing with more reads than the last row shown was left out.
		if len(r.MostRead) == readingDashboardRows {
			last := r.MostRead[len(r.MostRead)-1]
			for _, row := range rows {
				if row.Read > last.Read && !slices.ContainsFunc(r.MostRead, func(x readingRow) bool { return x.Label == row.Label }) {
					return false
				}
			}
		}
		// Ranking twice gives the same answer whatever the input order.
		shuffled := slices.Clone(rows)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		again := rankReading(shuffled)
		return slices.Equal(again.MostRead, r.MostRead) && slices.Equal(again.MostSkipped, r.MostSkipped)
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 300}); err != nil {
		t.Fatal(err)
	}
	if share := (readingCounts{}).SkipShare(); share != -1 {
		t.Errorf("empty skip share %d", share)
	}
}

func TestMergeTopics(t *testing.T) {
	t.Parallel()
	got := mergeTopics([]readingRow{
		{Label: "sport", readingCounts: readingCounts{Read: 1}},
		{Label: "Sport", readingCounts: readingCounts{Skipped: 5}},
		{Label: "SPORT!", readingCounts: readingCounts{Opened: 1}},
		{Label: "  ", readingCounts: readingCounts{Read: 9}},
		{Label: "Space", readingCounts: readingCounts{Read: 2}},
	})
	want := []readingRow{
		{Label: "Sport", readingCounts: readingCounts{Read: 1, Skipped: 5, Opened: 1}},
		{Label: "Space", readingCounts: readingCounts{Read: 2}},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("merged %+v, want %+v", got, want)
	}
}

func TestReadingPageRoutes(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	feed := recommendationSource(t, s, 2, "alice-only-source", false)
	story := recommendationStory(t, s, feed.ID, 0, "Alice's story", time.Now())
	if _, err := s.DB.Exec("INSERT INTO story_topics(entry_id,labels) VALUES(?,?)", story, `["Gardening"]`); err != nil {
		t.Fatal(err)
	}
	// Marking through the route records it.
	if got := h.request(2, "POST", fmt.Sprintf("/story/%d/state", story), url.Values{"field": {"read"}, "value": {"true"}}); got.Code >= 400 {
		t.Fatal("marking read failed", got.Code)
	}
	if got := readingEvents(t, s, 2); !slices.Equal(got, []string{fmt.Sprintf("%d:read", story)}) {
		t.Fatalf("the route did not record the read: %q", got)
	}
	page := h.request(2, "GET", "/reading", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "Your reading") || !strings.Contains(body, "alice-only-source") || !strings.Contains(body, "Gardening") {
		t.Fatalf("GET /reading = %d without alice's history", page.Code)
	}
	if !strings.Contains(body, `aria-current="page">30 days`) || !strings.Contains(body, `action="/interests/mute"`) || !strings.Contains(body, `href="/source/`+fmt.Sprint(feed.ID)+`"`) {
		t.Fatal("the page lacks its window choice or row actions")
	}
	if other := h.request(3, "GET", "/reading", nil).Body.String(); strings.Contains(other, "alice-only-source") || strings.Contains(other, "Gardening") {
		t.Fatal("another member saw alice's history")
	}
	if owner := h.request(1, "GET", "/reading", nil).Body.String(); strings.Contains(owner, "alice-only-source") {
		t.Fatal("the owner saw alice's history")
	}
	if got := h.request(0, "GET", "/reading", nil); got.Code != http.StatusSeeOther && got.Code != http.StatusFound && got.Code != http.StatusUnauthorized {
		t.Fatal("a signed-out visitor reached the page", got.Code)
	}
	for _, q := range []string{"?days=7", "?days=90", "?from=" + time.Now().AddDate(0, 0, -3).Format(readingDateLayout)} {
		if got := h.request(2, "GET", "/reading"+q, nil); got.Code != http.StatusOK {
			t.Errorf("GET /reading%s = %d", q, got.Code)
		}
	}
	bad := h.request(2, "GET", "/reading?days=14", nil)
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "Showing the last 30 days") {
		t.Fatal("a bad window was not explained", bad.Code)
	}
	if got := h.request(2, "GET", "/reading?from=2099-01-01", nil); got.Code != http.StatusBadRequest {
		t.Fatal("a future window was accepted", got.Code)
	}
	if !strings.Contains(h.request(2, "GET", "/", nil).Body.String(), `href="/reading"`) {
		t.Fatal("the shelves do not link to Your reading")
	}
}

func TestClearReadingHistoryRoute(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	feed := recommendationSource(t, s, 2, "clear-history", false)
	recommendationSource(t, s, 3, "clear-history", false)
	story := recommendationStory(t, s, feed.ID, 0, "Clear story", time.Now())
	for _, uid := range []int64{2, 3} {
		if err := s.SetState(t.Context(), uid, story, "read", true); err != nil {
			t.Fatal(err)
		}
	}
	for _, form := range []url.Values{{}, {"confirm": {"no"}}, {"confirm": {"yes", "yes"}}, {"confirm": {"YES"}}} {
		if got := h.request(2, "POST", "/reading/clear", form); got.Code != http.StatusBadRequest || len(readingEvents(t, s, 2)) != 1 {
			t.Fatalf("clearing with %v = %d", form, got.Code)
		}
	}
	if got := h.request(2, "POST", "/reading/clear", url.Values{"confirm": {"yes"}, "csrf": {"wrong"}}); got.Code < 400 || len(readingEvents(t, s, 2)) != 1 {
		t.Fatal("clearing without the form token worked", got.Code)
	}
	// A user field in the form changes nothing: only the session decides.
	got := h.request(2, "POST", "/reading/clear", url.Values{"confirm": {"yes"}, "user_id": {"3"}})
	if got.Code != http.StatusSeeOther || got.Header().Get("Location") != "/reading?notice=reading-cleared" {
		t.Fatal("clearing failed", got.Code, got.Header().Get("Location"))
	}
	if readingEvents(t, s, 2) != nil || len(readingEvents(t, s, 3)) != 1 {
		t.Fatal("clearing touched the wrong history")
	}
	var read bool
	if err := s.DB.QueryRow("SELECT read FROM states WHERE user_id=2 AND entry_id=?", story).Scan(&read); err != nil || !read {
		t.Fatal("clearing history unmarked the story", err)
	}
	if !strings.Contains(h.request(2, "GET", "/reading?notice=reading-cleared", nil).Body.String(), "Your reading history was cleared.") {
		t.Fatal("no notice after clearing")
	}
}

func TestReadingHistoryAdminSwitchRoute(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	if !strings.Contains(h.request(1, "GET", "/admin", nil).Body.String(), `action="/admin/reading"`) {
		t.Fatal("Admin settings lacks the reading history switch")
	}
	if got := h.request(2, "POST", "/admin/reading", nil); got.Code != http.StatusForbidden {
		t.Fatal("a member reached the switch", got.Code)
	}
	for _, form := range []url.Values{{"enabled": {"yes"}}, {"enabled": {"true", "true"}}, {"enabled": {""}}} {
		if got := h.request(1, "POST", "/admin/reading", form); got.Code != http.StatusBadRequest {
			t.Errorf("switch with %v = %d", form, got.Code)
		}
	}
	if on, _ := s.ReadingDashboardEnabled(t.Context()); !on {
		t.Fatal("a refused form turned history off")
	}
	got := h.request(1, "POST", "/admin/reading", url.Values{})
	if got.Code != http.StatusSeeOther || !strings.HasPrefix(got.Header().Get("Location"), "/admin?notice=reading-dashboard") {
		t.Fatal("turning off failed", got.Code, got.Header().Get("Location"))
	}
	if on, _ := s.ReadingDashboardEnabled(t.Context()); on {
		t.Fatal("the switch stayed on")
	}
	if page := h.request(2, "GET", "/reading", nil).Body.String(); !strings.Contains(page, "turned reading history off") || strings.Contains(page, "Clear history") {
		t.Fatal("the page did not say history is off")
	}
	if admin := h.request(1, "GET", "/admin?notice=reading-dashboard", nil).Body.String(); !strings.Contains(admin, "Your choice about reading history was saved.") {
		t.Fatal("no notice after saving the switch")
	}
	if got := h.request(1, "POST", "/admin/reading", url.Values{"enabled": {"true"}}); got.Code != http.StatusSeeOther {
		t.Fatal("turning on failed", got.Code)
	}
	if on, _ := s.ReadingDashboardEnabled(t.Context()); !on {
		t.Fatal("the switch stayed off")
	}
}

// Text a publisher or member controls is escaped, and forms posted from
// Your reading return only to Your reading.
func TestReadingPageAdversarialInput(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	feed := recommendationSource(t, s, 2, "adversarial-history", false)
	if _, err := s.DB.Exec("UPDATE feeds SET title=? WHERE id=?", `<script>alert("feed")</script>`, feed.ID); err != nil {
		t.Fatal(err)
	}
	story := recommendationStory(t, s, feed.ID, 0, "Adversarial story", time.Now())
	if _, err := s.DB.Exec("INSERT INTO story_topics(entry_id,labels) VALUES(?,?)", story, "[\"<img src=x onerror=alert(1)>\",\"\u202eevil\"]"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO subscription_tags(user_id,feed_id,tag) VALUES(2,?,?)", feed.ID, `"><b>tag`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(t.Context(), 2, story, "read", true); err != nil {
		t.Fatal(err)
	}
	body := h.request(2, "GET", "/reading", nil).Body.String()
	for _, raw := range []string{`<script>alert("feed")`, `<img src=x`, `"><b>tag`} {
		if strings.Contains(body, raw) {
			t.Errorf("the page shows %q unescaped", raw)
		}
	}
	for _, q := range []string{"?days=" + strings.Repeat("9", 4000), "?from=%00", "?from=2026-12-01%0d%0aX:y", "?to=%E2%80%AE2026-12-01", "?days=7&days=7", "?from=" + url.QueryEscape("<script>")} {
		got := h.request(2, "GET", "/reading"+q, nil)
		if got.Code != http.StatusBadRequest || strings.Contains(got.Body.String(), "<script>") {
			t.Errorf("GET /reading%.40s = %d", q, got.Code)
		}
	}
	for _, target := range []string{"//evil.example/reading", "https://evil.example/", "/reading\\@evil", "/account", "/readingx"} {
		got := h.request(2, "POST", "/interests/mute", url.Values{"topic": {"Gardening"}, "from": {"reading"}, "return_to": {target}})
		if got.Code != http.StatusSeeOther || got.Header().Get("Location") != "/reading" {
			t.Errorf("return to %q went to %q (%d)", target, got.Header().Get("Location"), got.Code)
		}
	}
	got := h.request(2, "POST", "/sources/search/save", url.Values{"interest": {"Gardening"}, "from": {"reading"}, "return_to": {"/reading?days=7"}})
	if got.Code != http.StatusSeeOther || got.Header().Get("Location") != "/reading?days=7" {
		t.Fatal("saving an interest did not return to the chosen window", got.Header().Get("Location"))
	}
	if got := h.request(2, "POST", "/interests/unmute", url.Values{"topic": {"Gardening"}}); got.Header().Get("Location") != "/?view=interests#muted-topics" {
		t.Fatal("forms from elsewhere changed where they return", got.Header().Get("Location"))
	}
}

func TestReadingReturn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ from, target, want string }{
		{"", "/reading?days=7", ""},
		{"interests", "/reading", ""},
		{"reading", "/reading", "/reading"},
		{"reading", "/reading?days=90", "/reading?days=90"},
		{"reading", "/reading?from=2026-12-01&to=2026-12-02", "/reading?from=2026-12-01&to=2026-12-02"},
		{"reading", "", "/reading"},
		{"reading", "/", "/reading"},
		{"reading", "//evil.example", "/reading"},
		{"reading", "/readings", "/reading"},
		{"reading", "/reading/clear", "/reading"},
	} {
		r, err := http.NewRequest("POST", "/", strings.NewReader(url.Values{"from": {c.from}, "return_to": {c.target}}.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if got := readingReturn(r); got != c.want {
			t.Errorf("from %q to %q: %q, want %q", c.from, c.target, got, c.want)
		}
	}
}
