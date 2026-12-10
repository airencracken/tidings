// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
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

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skip("time zone data unavailable:", err)
	}
	return loc
}

func TestEditionStartAcrossZonesAndClockChanges(t *testing.T) {
	london := mustZone(t, "Europe/London")
	york := mustZone(t, "America/New_York")
	tokyo := mustZone(t, "Asia/Tokyo")
	for _, c := range []struct {
		name   string
		now    time.Time
		loc    *time.Location
		minute int
		want   time.Time
	}{
		{"before today's start", time.Date(2026, 12, 10, 5, 59, 0, 0, time.UTC), time.UTC, 360, time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)},
		{"at the start", time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC), time.UTC, 360, time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)},
		{"evening", time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC), time.UTC, 360, time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)},
		{"member's zone, not UTC", time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC), york, 420, time.Date(2026, 12, 10, 7, 0, 0, 0, york)},
		{"member's zone before start", time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC), york, 420, time.Date(2026, 12, 9, 7, 0, 0, 0, york)},
		{"local date ahead of UTC", time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC), tokyo, 240, time.Date(2026, 12, 11, 4, 0, 0, 0, tokyo)},
		{"midnight", time.Date(2026, 12, 10, 0, 0, 30, 0, time.UTC), time.UTC, 0, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)},
		{"start skipped by spring forward", time.Date(2026, 3, 29, 9, 0, 0, 0, time.UTC), london, 90, time.Date(2026, 3, 29, 2, 30, 0, 0, london)},
		{"repeated hour in autumn", time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC), london, 90, time.Date(2026, 10, 25, 1, 30, 0, 0, london)},
	} {
		if got := editionStart(c.now, c.loc, c.minute); !got.Equal(c.want) {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestEditionStartBoundsProperty(t *testing.T) {
	zones := []*time.Location{time.UTC, mustZone(t, "Europe/London"), mustZone(t, "America/New_York"), mustZone(t, "Australia/Lord_Howe"), mustZone(t, "Asia/Kathmandu")}
	check := func(seconds int64, minute uint16, zone uint8) bool {
		now := time.Unix(1_700_000_000+seconds%(5*365*86400), 0)
		m := int(minute % 1440)
		loc := zones[int(zone)%len(zones)]
		start := editionStart(now, loc, m)
		next := daysBefore(start, -1, m)
		// The edition began at or before now, the next begins after it, and
		// editions are between 22 and 26 hours apart across clock changes.
		return !start.After(now) && next.After(now) && next.Sub(start) >= 22*time.Hour && next.Sub(start) <= 26*time.Hour
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 3000}); err != nil {
		t.Fatal(err)
	}
}

func enableEdition(t *testing.T, s *Store, uid int64, minute int) editionSettings {
	t.Helper()
	set := editionSettings{Enabled: true, StartMinute: minute, EveryGroup: true}
	if err := s.saveEditionSettings(t.Context(), User{ID: uid}, set); err != nil {
		t.Fatal(err)
	}
	return set
}

func TestEditionWindowStaysPutAndCatchesUp(t *testing.T) {
	s := testStore(t)
	set := enableEdition(t, s, 2, 360)
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, time.UTC) }
	open := func(now time.Time) (time.Time, time.Time) {
		t.Helper()
		from, until, err := s.openEdition(t.Context(), 2, set, now, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		return from, until
	}
	from, until := open(at(10, 8))
	if !from.Equal(at(9, 6)) || !until.Equal(at(10, 6)) {
		t.Fatalf("first edition %s to %s", from, until)
	}
	if f, u := open(at(10, 23)); !f.Equal(from) || !u.Equal(until) {
		t.Fatal("reopening moved the edition", f, u)
	}
	// Skipping two days: the next edition covers everything since the last.
	if f, u := open(at(13, 7)); !f.Equal(at(10, 6)) || !u.Equal(at(13, 6)) {
		t.Fatal("catch-up edition", f, u)
	}
	if f, u := open(at(13, 21)); !f.Equal(at(10, 6)) || !u.Equal(at(13, 6)) {
		t.Fatal("reopening the catch-up edition moved it", f, u)
	}
	// After a long absence it reaches back at most a week.
	if f, u := open(at(30, 9)); !f.Equal(at(23, 6)) || !u.Equal(at(30, 6)) {
		t.Fatal("long absence", f, u)
	}
	// Moving the start earlier never makes a window that ends before it begins.
	set.StartMinute = 60
	if f, u := open(at(30, 2)); !f.Before(u) {
		t.Fatal("window ends before it begins", f, u)
	}
}

func TestRankEditionUsesOwnSignalsAndSpreadsSources(t *testing.T) {
	candidates := []editionStory{
		{ID: 1, FeedID: 10, Published: 100, score: 0},
		{ID: 2, FeedID: 20, Published: 90, score: 9},
		{ID: 3, FeedID: 20, Published: 95, score: 9},
		{ID: 4, FeedID: 30, Published: 80, score: 1},
		{ID: 5, FeedID: 20, Published: 70, score: 9},
	}
	taken := map[int64]bool{}
	picked, more := rankEdition(slices.Clone(candidates), 3, taken)
	var ids []int64
	for _, p := range picked {
		ids = append(ids, p.ID)
	}
	// The favourite source leads, but one story each before any second.
	if !slices.Equal(ids, []int64{3, 4, 1}) || more != 2 {
		t.Fatalf("picked %v more %d", ids, more)
	}
	// A story already in an earlier section is not repeated.
	picked, _ = rankEdition(slices.Clone(candidates), 3, taken)
	for _, p := range picked {
		if slices.Contains(ids, p.ID) {
			t.Fatal("story repeated across sections", p.ID)
		}
	}
	// With only one source, it fills the section.
	picked, _ = rankEdition([]editionStory{{ID: 1, FeedID: 1, Published: 3}, {ID: 2, FeedID: 1, Published: 2}, {ID: 3, FeedID: 1, Published: 1}}, 3, map[int64]bool{})
	if len(picked) != 3 || picked[0].ID != 1 {
		t.Fatal("single source", picked)
	}
}

func TestRankEditionProperty(t *testing.T) {
	check := func(seed uint64, n uint8) bool {
		r := rand.New(rand.NewPCG(seed, 3))
		var candidates []editionStory
		for i := range 1 + r.IntN(40) {
			candidates = append(candidates, editionStory{ID: int64(i + 1), FeedID: int64(r.IntN(5)), Published: int64(r.IntN(50)), score: r.IntN(4)})
		}
		want := int(n%6) + 1
		taken := map[int64]bool{}
		picked, more := rankEdition(slices.Clone(candidates), want, taken)
		if len(picked) != min(want, len(candidates)) || len(picked)+more != len(candidates) {
			return false
		}
		// No story twice, scores never rise down the list, and sources are
		// spread when there are enough of them.
		seen, sources := map[int64]bool{}, map[int64]bool{}
		for i, p := range picked {
			if seen[p.ID] || (i > 0 && picked[i-1].score < p.score) {
				return false
			}
			seen[p.ID] = true
			sources[p.FeedID] = true
		}
		return len(sources) == min(len(picked), countSources(candidates))
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
}

func countSources(c []editionStory) int {
	seen := map[int64]bool{}
	for _, s := range c {
		seen[s.FeedID] = true
	}
	return len(seen)
}

// editionFixture gives alice (2) two groups with stories inside and outside
// her current edition window, and returns the window's end.
func editionFixture(t *testing.T) (*harness, int64, int64, time.Time) {
	t.Helper()
	h := webHarness(t)
	s := h.store
	until := editionStart(time.Now(), time.UTC, 360)
	from := daysBefore(until, 1, 360)
	garden := recommendationSource(t, s, 2, "ed-garden", false)
	quiet := recommendationSource(t, s, 2, "ed-quiet", false)
	harbour := recommendationSource(t, s, 2, "ed-harbour", false)
	in := func(minutes int) int64 { return from.Add(time.Duration(minutes) * time.Minute).Unix() }
	applyRepeatStories(t, s, garden,
		Entry{Key: "g1", Title: "Frost covers", URL: "https://example.org/g1", Published: in(60)},
		Entry{Key: "g2", Title: "Seed swap", URL: "https://example.org/g2", Published: in(120)},
		Entry{Key: "old", Title: "Last week's compost", URL: "https://example.org/gold", Published: from.Add(-time.Hour).Unix()},
		Entry{Key: "new", Title: "After the edition", URL: "https://example.org/gnew", Published: until.Add(time.Minute).Unix()})
	applyRepeatStories(t, s, quiet,
		Entry{Key: "q1", Title: "Quiet one", URL: "https://example.org/q1", Published: in(200)},
		Entry{Key: "q2", Title: "Quiet two", URL: "https://example.org/q2", Published: in(210)},
		Entry{Key: "q3", Title: "Quiet three", URL: "https://example.org/q3", Published: in(220)},
		Entry{Key: "q4", Title: "Quiet four", URL: "https://example.org/q4", Published: in(230)})
	applyRepeatStories(t, s, harbour, Entry{Key: "h1", Title: "Ferry timetable", URL: "https://example.org/h1", Published: in(30)})
	homeGroup, err := s.CreateGroup(t.Context(), User{ID: 2}, "Home", "", false)
	if err != nil {
		t.Fatal(err)
	}
	townGroup, err := s.CreateGroup(t.Context(), User{ID: 2}, "Town", "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range [][2]int64{{homeGroup, garden.ID}, {homeGroup, quiet.ID}, {townGroup, harbour.ID}} {
		if _, err := s.DB.Exec(`INSERT INTO feed_group_members(group_id,feed_id) VALUES(?,?)`, m[0], m[1]); err != nil {
			t.Fatal(err)
		}
	}
	// Alice saves from the garden source; bob, who follows the quiet one,
	// saves a lot from it, which must not matter to alice.
	saved := repeatID(t, s, garden, "old")
	if err := s.SetState(t.Context(), 2, saved, "saved", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Subscribe(t.Context(), 3, []Feed{{URL: quiet.URL}}, false); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"q1", "q2", "q3", "q4"} {
		if err := s.SetState(t.Context(), 3, repeatID(t, s, quiet, key), "saved", true); err != nil {
			t.Fatal(err)
		}
	}
	return h, homeGroup, townGroup, until
}

func TestMorningEditionThroughRouter(t *testing.T) {
	h, homeGroup, townGroup, _ := editionFixture(t)
	page := h.request(2, http.MethodGet, "/edition", nil).Body.String()
	if !strings.Contains(page, "Turn on the morning edition") {
		t.Fatal("disabled edition does not invite the member to turn it on")
	}
	if strings.Contains(h.request(2, http.MethodGet, "/", nil).Body.String(), `href="/edition"`) {
		t.Fatal("reading table links to a disabled edition")
	}
	account := h.request(2, http.MethodGet, "/account", nil).Body.String()
	if !strings.Contains(account, `action="/account/edition"`) || !strings.Contains(account, ">Home<") || !strings.Contains(account, ">Town<") {
		t.Fatal("account page has no edition settings")
	}
	if w := h.request(2, http.MethodPost, "/account/edition", url.Values{"csrf": {"bad"}, "enabled": {"true"}}); w.Code == http.StatusSeeOther {
		t.Fatal("settings saved without CSRF")
	}
	if w := h.request(2, http.MethodPost, "/account/edition", url.Values{"enabled": {"true"}, "start": {"06:00"}, "groups": {"every"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("enable: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(h.request(2, http.MethodGet, "/", nil).Body.String(), `href="/edition"`) {
		t.Fatal("reading table does not link to the edition")
	}
	w := h.request(2, http.MethodGet, "/edition", nil)
	page = w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	for _, want := range []string{">Home</h2>", ">Town</h2>", "Frost covers", "Seed swap", "Ferry timetable", "That’s everything.", "Mark this edition read", "3 more in Home"} {
		if !strings.Contains(page, want) {
			t.Errorf("edition lacks %q", want)
		}
	}
	for _, unwanted := range []string{"Last week's compost", "After the edition"} {
		if strings.Contains(page, unwanted) {
			t.Errorf("edition shows %q from outside its window", unwanted)
		}
	}
	// Alice saves from the garden source, so its stories lead Home, newest
	// first; the quiet source still gets a turn, and bob's many saves from it
	// do not lift it above alice's own favourite.
	home := page[strings.Index(page, ">Home</h2>"):strings.Index(page, ">Town</h2>")]
	if strings.Count(home, "<li") != editionPerGroup {
		t.Fatal("Home has the wrong number of stories")
	}
	if seed, frost, quiet := strings.Index(home, "Seed swap"), strings.Index(home, "Frost covers"), strings.Index(home, "Quiet four"); seed > frost || frost > quiet {
		t.Fatalf("Home is not ranked by alice's own saves:\n%s", home)
	}
	// Choosing groups narrows the edition.
	if w := h.request(2, http.MethodPost, "/account/edition", url.Values{"enabled": {"true"}, "start": {"06:00"}, "groups": {"chosen"}, "group": {fmt.Sprint(townGroup)}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	page = h.request(2, http.MethodGet, "/edition", nil).Body.String()
	if strings.Contains(page, ">Home</h2>") || !strings.Contains(page, "Ferry timetable") || !strings.Contains(page, "1 story since your last edition") {
		t.Fatal("chosen groups not applied")
	}
	// Bob cannot draw from alice's groups.
	if w := h.request(3, http.MethodPost, "/account/edition", url.Values{"enabled": {"true"}, "groups": {"chosen"}, "group": {fmt.Sprint(homeGroup)}}); w.Code != http.StatusBadRequest {
		t.Fatalf("bob chose alice's group: %d", w.Code)
	}
	// Marking the edition read keeps it in place, marked read.
	ids := []string{}
	for _, id := range h.store.mustEditionIDs(t, 2) {
		ids = append(ids, fmt.Sprint(id))
	}
	if w := h.request(2, http.MethodPost, "/read-page", url.Values{"id": ids, "return_to": {"/edition"}}); w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/edition") {
		t.Fatalf("mark read: %d %q", w.Code, w.Header().Get("Location"))
	}
	if page = h.request(2, http.MethodGet, "/edition", nil).Body.String(); !strings.Contains(page, `class="is-read"`) || !strings.Contains(page, "Ferry timetable") {
		t.Fatal("read stories left the edition")
	}
}

func (s *Store) mustEditionIDs(t *testing.T, uid int64) []int64 {
	t.Helper()
	set, err := s.editionSettings(t.Context(), uid)
	if err != nil {
		t.Fatal(err)
	}
	var u User
	if err := s.DB.QueryRow(`SELECT id,owner,group_optin FROM users WHERE id=?`, uid).Scan(&u.ID, &u.Owner, &u.GroupOptin); err != nil {
		t.Fatal(err)
	}
	from, until, err := s.openEdition(t.Context(), uid, set, time.Now(), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.buildEdition(t.Context(), u, set, from, until, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return e.IDs
}

func TestMorningEditionHouseholdGroupsNeedTheTable(t *testing.T) {
	h := webHarness(t)
	group, err := h.store.CreateGroup(t.Context(), User{ID: 1, Owner: true}, "Household news", "", true)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"enabled": {"true"}, "groups": {"chosen"}, "group": {fmt.Sprint(group)}}
	if w := h.request(2, http.MethodPost, "/account/edition", form); w.Code != http.StatusBadRequest {
		t.Fatalf("member without the household table chose a household group: %d", w.Code)
	}
	if _, err := h.store.DB.Exec(`UPDATE users SET group_optin=1 WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	if w := h.request(2, http.MethodPost, "/account/edition", form); w.Code != http.StatusSeeOther {
		t.Fatalf("household group refused: %d", w.Code)
	}
}

func TestMorningEditionWithoutGroupsUsesAllSources(t *testing.T) {
	h := webHarness(t)
	f := recommendationSource(t, h.store, 2, "solo", false)
	until := editionStart(time.Now(), time.UTC, 360)
	applyRepeatStories(t, h.store, f, Entry{Key: "a", Title: "Only story", URL: "https://example.org/only", Published: until.Add(-time.Hour).Unix()})
	enableEdition(t, h.store, 2, 360)
	page := h.request(2, http.MethodGet, "/edition", nil).Body.String()
	if !strings.Contains(page, ">Your sources</h2>") || !strings.Contains(page, "Only story") {
		t.Fatal("edition without groups")
	}
	if !strings.Contains(h.request(2, http.MethodGet, "/account", nil).Body.String(), "You have no feed groups") {
		t.Fatal("settings do not explain the single section")
	}
	// An empty edition still ends.
	if _, err := h.store.DB.Exec(`DELETE FROM entries`); err != nil {
		t.Fatal(err)
	}
	if page := h.request(2, http.MethodGet, "/edition", nil).Body.String(); !strings.Contains(page, "Nothing new since your last edition.") {
		t.Fatal("empty edition")
	}
}

func TestMorningEditionSettingsRejectAdversarialInput(t *testing.T) {
	h := webHarness(t)
	for _, form := range []url.Values{
		{"enabled": {"yes"}},
		{"enabled": {"true", "true"}},
		{"start": {"25:00"}},
		{"start": {"6:00"}},
		{"start": {"06:00:00"}},
		{"start": {"<script>"}},
		{"groups": {"some"}},
		{"groups": {"chosen"}},
		{"groups": {"chosen"}, "group": {"-1"}},
		{"groups": {"chosen"}, "group": {"x"}},
		{"groups": {"chosen"}, "group": {"999"}},
		{"groups": {"chosen"}, "group": slices.Repeat([]string{"1"}, editionMaxGroups+1)},
	} {
		if w := h.request(2, http.MethodPost, "/account/edition", form); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", form, w.Code)
		}
	}
	set, err := h.store.editionSettings(t.Context(), 2)
	if err != nil || set.Enabled {
		t.Fatal("rejected input changed settings", set, err)
	}
	if w := h.request(0, http.MethodGet, "/edition", nil); w.Code == http.StatusOK && strings.Contains(w.Body.String(), "edition-head") {
		t.Fatal("signed-out edition")
	}
}

func TestMorningEditionSchemaAndAtomicity(t *testing.T) {
	s := testStore(t)
	for _, q := range []string{
		`INSERT INTO morning_editions(user_id,start_minute) VALUES(2,1440)`,
		`INSERT INTO morning_editions(user_id,enabled) VALUES(2,2)`,
		`INSERT INTO morning_editions(user_id,edition_start,window_from) VALUES(2,10,20)`,
		`INSERT INTO morning_edition_groups(user_id,group_id) VALUES(2,999)`,
	} {
		if _, err := s.DB.Exec(q); err == nil {
			t.Errorf("schema accepted %s", q)
		}
	}
	group, err := s.CreateGroup(t.Context(), User{ID: 2}, "Mine", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.saveEditionSettings(t.Context(), User{ID: 2}, editionSettings{Enabled: true, StartMinute: 400, Groups: []int64{group}}); err != nil {
		t.Fatal(err)
	}
	// A failure part way through keeps the previous settings.
	if _, err := s.DB.Exec(`CREATE TRIGGER fail_edition BEFORE INSERT ON morning_edition_groups BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.saveEditionSettings(t.Context(), User{ID: 2}, editionSettings{Enabled: false, StartMinute: 100, Groups: []int64{group}}); err == nil {
		t.Fatal("failing save accepted")
	}
	set, err := s.editionSettings(t.Context(), 2)
	if err != nil || !set.Enabled || set.StartMinute != 400 || !slices.Equal(set.Groups, []int64{group}) {
		t.Fatal("failed save changed settings", set, err)
	}
	if _, err := s.DB.Exec(`DROP TRIGGER fail_edition`); err != nil {
		t.Fatal(err)
	}
	// Deleting the group or the member removes their rows.
	if _, err := s.DB.Exec(`DELETE FROM feed_groups WHERE id=?`, group); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := s.DB.QueryRow(`SELECT count(*) FROM morning_edition_groups`).Scan(&rows); err != nil || rows != 0 {
		t.Fatal("group rows outlived the group", rows, err)
	}
	if _, err := s.DB.Exec(`DELETE FROM users WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(`SELECT count(*) FROM morning_editions`).Scan(&rows); err != nil || rows != 0 {
		t.Fatal("settings outlived the member", rows, err)
	}
}
