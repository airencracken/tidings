// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const ferryHeadline = "Harbor commission approves electric ferry service after public consultation"
const ferryUpdate = "After public consultation, harbor commission approves new electric ferry service"

func TestStoryRepeatEvidence(t *testing.T) {
	t.Parallel()
	summary := strings.Repeat("The commission approved the service at its weekly meeting. ", 5)
	for _, tc := range []struct {
		label, a, b, firstURL, secondURL, body string
		age                                    int64
		want                                   bool
	}{
		{"different wording", ferryHeadline, ferryUpdate, "", "", "", 1, true},
		{"tracking fields", "First headline", "Completely different headline", "https://example.org/1?utm_source=rss", "https://example.org/1", "", 1, true},
		{"shared home page", "First headline", "Completely different headline", "https://example.org/?utm_source=rss", "https://example.org/", "", 1, false},
		{"meaningful query fields", "First headline", "Completely different headline", "https://example.org/?story=1", "https://example.org/?story=2", "", 1, false},
		{"matching excerpt", "Harbor commission approves electric ferry", "Harbor commission backs electric boats", "", "", summary, 1, true},
		{"different numbers", ferryHeadline + " for 2027", ferryHeadline + " for 2028", "", "", "", 1, false},
		{"negation", ferryHeadline, ferryHeadline + " not", "", "", summary, 1, false},
		{"recurring story", ferryHeadline, ferryUpdate, "", "", "", storyRepeatWindow + 1, false},
		{"generic headline", "Morning briefing", "Morning briefing", "", "", summary, 1, false},
		{"unrelated stories with shared boilerplate", ferryHeadline, "A review of the new city budget", "", "", summary, 1, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			a, b := repeatCandidate{feed: 1, url: repeatURL(tc.firstURL), published: tc.age, body: tc.body},
				repeatCandidate{feed: 1, url: repeatURL(tc.secondURL), body: tc.body}
			a.terms, a.qualifiers = storyTerms(tc.a)
			b.terms, b.qualifiers = storyTerms(tc.b)
			if got := likelyRepeat(a, b); got != tc.want {
				t.Fatalf("likelyRepeat = %t, want %t", got, tc.want)
			}
		})
	}
	// Wire copy under different headlines matches across publishers by its
	// shared passage alone.
	wire := "the harbor commission voted on tuesday to run an electric ferry across the bay from next spring after a long consultation"
	wireA, wireB := repeatCandidate{feed: 1, published: 1, body: "reporting by our staff " + wire}, repeatCandidate{feed: 2, body: wire + " the agency said"}
	wireA.terms, wireA.qualifiers = storyTerms("Harbor commission approves electric ferry")
	wireB.terms, wireB.qualifiers = storyTerms("Harbor commission backs electric boats")
	if !likelyRepeat(wireA, wireB) {
		t.Fatal("a shared wire passage did not match across publishers")
	}
	now := repeatCandidate{feed: 1, url: "https://example.org/", published: math.MaxInt64}
	older := repeatCandidate{feed: 1, url: now.url, published: math.MinInt64}
	if likelyRepeat(now, older) {
		t.Fatal("invalid timestamp difference wrapped inside the window")
	}
}

func applyRepeatStories(t *testing.T, s *Store, f Feed, stories ...Entry) {
	t.Helper()
	if err := s.ApplyFetch(t.Context(), f, FetchResult{Feed: ParsedFeed{Title: f.Title, Entries: stories}}); err != nil {
		t.Fatal(err)
	}
}

func repeatStory(key, title string, published int64) Entry {
	return Entry{Key: key, Title: title, URL: "https://example.org/story/" + key, Published: published}
}

func repeatID(t *testing.T, s *Store, f Feed, key string) int64 {
	t.Helper()
	var id int64
	if err := s.DB.QueryRow("SELECT id FROM entries WHERE feed_id=? AND key=?", f.ID, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestStoryGroupsOnShelvesAndReadingActions(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	f := recommendationSource(t, s, 2, "harbor-news", false)
	another := recommendationSource(t, s, 2, "another-source", false)
	now := time.Now().Unix()
	first, update := repeatStory("ferry-original", ferryHeadline, now-60), repeatStory("ferry-update", ferryUpdate, now-30)
	applyRepeatStories(t, s, f, first)
	applyRepeatStories(t, s, f, update)
	independent := repeatStory(first.Key, ferryHeadline+" for 2031", first.Published)
	independent.URL = "https://independent.example/story/later-vote"
	applyRepeatStories(t, s, another, independent)
	oldID, newID, otherID := repeatID(t, s, f, first.Key), repeatID(t, s, f, update.Key), repeatID(t, s, another, first.Key)
	if err := s.saveInterest(t.Context(), 2, "electric ferry"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/?view=all"} {
		response := h.request(2, "GET", path, nil)
		body := response.Body.String()
		if response.Code != http.StatusOK || strings.Count(body, `class="story-row `) != 2 ||
			strings.Count(body, `story-stack" data-stack="1"`) != 1 || !strings.Contains(body, `<span class="story-coverage-count">2 versions</span>`) ||
			!strings.Contains(body, `aria-label="Other coverage of this story"`) || !strings.Contains(body, fmt.Sprintf(`href="/story/%d?return_to=`, oldID)) || !strings.Contains(body, ferryHeadline+"</a>") {
			t.Fatalf("%s did not present two source-scoped cards with the older version attached (status %d)", path, response.Code)
		}
	}
	if body := h.request(2, "GET", lookPath, nil).Body.String(); strings.Count(body, `class="paper look-story"`) != 1 || strings.Count(body, "1 other version<") != 1 {
		t.Fatal("Worth a look showed the same news twice")
	}
	if response := h.request(2, "GET", fmt.Sprintf("/story/%d", oldID), nil); response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), ferryHeadline) || !strings.Contains(response.Body.String(), first.URL) {
		t.Fatal("the older story lost its article or link")
	}
	if err := s.SetState(t.Context(), 2, oldID, "saved", true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(t.Context(), 2, newID, "saved", true); err != nil {
		t.Fatal(err)
	}
	saved := h.request(2, "GET", "/?view=saved", nil)
	if saved.Code != http.StatusOK || strings.Count(saved.Body.String(), `class="story-row `) != 2 {
		t.Fatal("saved versions were not kept separate")
	}
	if response := h.request(3, "POST", "/read-page", url.Values{"id": {fmt.Sprint(newID)}, "versions": {"true"}}); response.Code != http.StatusNotFound {
		t.Fatal("a member could mark a private source's versions", response.Code)
	}
	if response := h.request(2, "POST", "/read-page", url.Values{"id": {fmt.Sprint(newID)}, "versions": {"true", "true"}}); response.Code != http.StatusBadRequest {
		t.Fatal("repeated versions field was accepted", response.Code)
	}
	if _, err := s.DB.Exec(fmt.Sprintf(`CREATE TRIGGER refuse_read_version BEFORE INSERT ON states
	  WHEN NEW.read=1 AND NEW.entry_id=%d BEGIN SELECT RAISE(ABORT,'fixture'); END`, oldID)); err != nil {
		t.Fatal(err)
	}
	if err := s.markPage(t.Context(), 2, []int64{newID}, true); err == nil {
		t.Fatal("group action accepted a partial update")
	}
	if entry, err := s.Entry(t.Context(), 2, newID); err != nil || entry.Read {
		t.Fatal("group action changed the representative after a rejected update", entry.Read, err)
	}
	if _, err := s.DB.Exec("DROP TRIGGER refuse_read_version"); err != nil {
		t.Fatal(err)
	}
	if response := h.request(2, "POST", "/read-page", url.Values{"id": {fmt.Sprint(newID)}, "versions": {"true"}}); response.Code != http.StatusSeeOther {
		t.Fatal("could not mark both versions read", response.Code)
	}
	for id, want := range map[int64]bool{oldID: true, newID: true, otherID: false} {
		entry, err := s.Entry(t.Context(), 2, id)
		if err != nil || entry.Read != want || entry.Saved != want {
			t.Fatal("group read affected unexpected reading state", id, entry.Read, entry.Saved, err)
		}
	}
	response := h.request(2, "GET", "/api/v1/export", nil)
	var data Export
	if err := json.Unmarshal(response.Body.Bytes(), &data); err != nil || response.Code != http.StatusOK || len(data.Stories) != 2 {
		t.Fatal("export lost per-entry markers", response.Code, err)
	}
	links := map[string]bool{}
	for _, entry := range data.Stories {
		links[entry.URL] = entry.Read && entry.Saved
	}
	if !links[first.URL] || !links[update.URL] || strings.Contains(response.Body.String(), "OtherVersions") {
		t.Fatal("the export did not preserve both original entries")
	}
}

func TestStoryGroupsRankBeforeCursorAndAfterFilters(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := recommendationSource(t, s, 2, "harbor-source", false)
	const stamp = 2000
	first, update := repeatStory("first", ferryHeadline, stamp), repeatStory("second", ferryUpdate, stamp+40)
	var batch = []Entry{first, update}
	for i := 1; i <= 35; i++ {
		key := fmt.Sprintf("dispatch-%d", i)
		batch = append(batch, repeatStory(key, fmt.Sprintf("Dispatch number %d", i), int64(stamp+i)))
	}
	applyRepeatStories(t, s, f, batch...)
	ctx := t.Context()
	entries, more, err := s.Entries(ctx, 2, Filter{View: "all", FeedID: f.ID})
	if err != nil || !more || len(entries) != 30 || len(entries[0].OtherVersions) != 1 {
		t.Fatalf("unexpected first shelf page: %d %t %v", len(entries), more, err)
	}
	last := entries[len(entries)-1]
	next, more, err := s.Entries(ctx, 2, Filter{View: "all", FeedID: f.ID, CursorID: last.ID, CursorPublished: last.Published})
	if err != nil || more || len(next) != 6 || next[len(next)-1].Key == first.Key {
		t.Fatalf("the older version appeared again beyond the cursor: %d %t %v", len(next), more, err)
	}
	previous, _, err := s.Entries(ctx, 2, Filter{View: "all", FeedID: f.ID, CursorID: next[0].ID, CursorPublished: next[0].Published, Reverse: true})
	if err != nil || len(previous) != 30 {
		t.Fatal("reverse cursor lost a page of groups", len(previous), err)
	}
	for i := range previous {
		if previous[i].ID != entries[i].ID {
			t.Fatal("reverse cursor changed representative", i)
		}
	}
	searched, _, err := s.Entries(ctx, 2, Filter{View: "all", FeedID: f.ID, Query: ferryHeadline})
	if err != nil || len(searched) != 1 || searched[0].Key != first.Key {
		t.Fatal("exact older wording could not be found", searched, err)
	}
}

func TestStoryGroupsUpgradeAndRefreshAtomicity(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := recommendationSource(t, s, 2, "older-source", false)
	other := recommendationSource(t, s, 2, "other-source", false)
	first, update := repeatStory("first", ferryHeadline, 1), repeatStory("second", ferryUpdate, 2)
	applyRepeatStories(t, s, f, first, update)
	independent := repeatStory(first.Key, ferryHeadline+" for 2031", first.Published)
	independent.URL = "https://independent.example/story/later-vote"
	applyRepeatStories(t, s, other, independent)
	firstID, updateID, otherID := repeatID(t, s, f, first.Key), repeatID(t, s, f, update.Key), repeatID(t, s, other, first.Key)
	if err := s.SetState(t.Context(), 2, firstID, "saved", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("DROP TABLE story_variants; PRAGMA user_version=9"); err != nil {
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
	defer upgraded.Close()
	var schema, anchor int64
	if err := upgraded.DB.QueryRow("PRAGMA user_version").Scan(&schema); err != nil || schema != currentSchema {
		t.Fatal("schema upgrade was not applied", schema, err)
	}
	if err := upgraded.DB.QueryRow("SELECT anchor_id FROM story_variants WHERE entry_id=?", updateID).Scan(&anchor); err != nil || anchor != firstID {
		t.Fatal("previously stored stories were not grouped", anchor, err)
	}
	if e, err := upgraded.Entry(t.Context(), 2, firstID); err != nil || !e.Saved {
		t.Fatal("existing saved state was lost", e.Saved, err)
	}
	for _, pair := range [][2]int64{{otherID, updateID}, {firstID, firstID}, {firstID, updateID}, {99999, firstID}} {
		if _, err := upgraded.DB.Exec("INSERT INTO story_variants VALUES(?,?)", pair[0], pair[1]); err == nil {
			t.Errorf("invalid story relation accepted: %v", pair)
		}
	}
	if _, err := upgraded.DB.Exec("CREATE TRIGGER refuse_story_variants BEFORE INSERT ON story_variants BEGIN SELECT RAISE(ABORT,'fixture'); END;"); err != nil {
		t.Fatal(err)
	}
	third := repeatStory("third", ferryHeadline, 3)
	if err := upgraded.ApplyFetch(t.Context(), f, FetchResult{ETag: "new-tag", Feed: ParsedFeed{Title: "New name", Entries: []Entry{third}}}); err == nil {
		t.Fatal("fetch succeeded despite a failed story group write")
	}
	var id int64
	if err := upgraded.DB.QueryRow("SELECT id FROM entries WHERE feed_id=? AND key='third'", f.ID).Scan(&id); err != sql.ErrNoRows {
		t.Fatal("a failed grouping wrote the new story", err)
	}
	var etag string
	if err := upgraded.DB.QueryRow("SELECT etag FROM feeds WHERE id=?", f.ID).Scan(&etag); err != nil || etag != "" {
		t.Fatal("a failed grouping updated feed metadata", etag, err)
	}
}

func FuzzStoryRepeat(f *testing.F) {
	f.Add(ferryHeadline, ferryUpdate, int64(0), int64(1))
	f.Add("橋の工事", "工事で橋が閉鎖", int64(100), int64(-100))
	f.Fuzz(func(t *testing.T, a, b string, first, second int64) {
		if first < second {
			first, second = second, first
		}
		left, right := repeatCandidate{feed: 1, published: first}, repeatCandidate{feed: 1, published: second}
		left.terms, left.qualifiers = storyTerms(a)
		right.terms, right.qualifiers = storyTerms(b)
		over := uint64(first)-uint64(second) > uint64(storyRepeatWindow)
		if got := likelyRepeat(left, right); got && over {
			t.Fatal("out-of-window titles were grouped")
		}
		right.feed = 2
		if likelyRepeat(left, right) && over {
			t.Fatal("out-of-window titles from separate sources were grouped")
		}
	})
}

func TestStoryGroupingAcrossPublishersAndPrivateShelves(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	a := recommendationSource(t, s, 2, "harbor-gazette", false)
	b := recommendationSource(t, s, 2, "coastal-times", false)
	c := recommendationSource(t, s, 3, "private-harbor-journal", false)
	if err := s.Subscribe(t.Context(), 3, []Feed{{URL: b.URL}}, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	first := repeatStory("electric-ferry", "Harbor commission greenlights electric ferry service following public vote", now-120)
	first.Body = "At Tuesday's meeting the Harbor commission approved the electric ferry service across the bay after the last public consultation. The Gazette spoke with a local resident."
	second := repeatStory("new-water-route", "Electric ferry wins Harbor commission approval in Tuesday vote", now-60)
	second.URL = "https://coastal.example.net/new-water-route"
	second.Body = "The Times reports: At Tuesday's meeting the Harbor commission approved the electric ferry service across the bay after the last public consultation."
	unrelated := repeatStory("terminal", "Harbor commission awards contract for electric ferry terminal repairs", now-20)
	unrelated.URL = "https://coastal.example.net/dock-repairs"
	unrelated.Body = "The Harbor commission voted to replace the docks near the electric ferry terminal just before the winter repair season begins."
	third := repeatStory("private", ferryHeadline, now-180)
	third.URL = "https://private.example.net/other-coverage"
	third.Body = first.Body
	applyRepeatStories(t, s, a, first)
	applyRepeatStories(t, s, b, second, unrelated)
	applyRepeatStories(t, s, c, third)
	firstID, secondID := repeatID(t, s, a, first.Key), repeatID(t, s, b, second.Key)
	privateID := repeatID(t, s, c, third.Key)

	checkShelf := func(uid int64, view, query string, wantIDs ...int64) []Entry {
		t.Helper()
		entries, _, err := s.Entries(t.Context(), uid, Filter{View: view, Query: query})
		if err != nil || len(entries) != len(wantIDs) {
			t.Fatalf("%s: %d entries, want %v (%v)", view, len(entries), wantIDs, err)
		}
		for i, id := range wantIDs {
			if entries[i].ID != id {
				t.Fatalf("%s: entry %d was %d, want %d", view, i, entries[i].ID, id)
			}
		}
		return entries
	}
	unrelatedID := repeatID(t, s, b, unrelated.Key)
	for _, view := range []string{"all", "", storySearchView} {
		query := ""
		if view == storySearchView {
			query = "electric ferry"
		}
		got := checkShelf(2, view, query, unrelatedID, secondID)
		if versions := got[1].OtherVersions; len(versions) != 1 || versions[0].ID != firstID || versions[0].Source != a.Title {
			t.Fatalf("related editions were missing or exposed a private source: %v", versions)
		}
	}
	if err := s.saveInterest(t.Context(), 2, "electric ferry"); err != nil {
		t.Fatal(err)
	}
	matches, _, err := s.Entries(t.Context(), 2, Filter{View: interestView})
	if err != nil || len(matches) != 2 || len(matches[0].OtherVersions)+len(matches[1].OtherVersions) != 1 {
		t.Fatalf("interest matches show another edition or omit valid coverage: %d %v", len(matches), err)
	}
	if got := h.request(2, "GET", fmt.Sprintf("/story/%d", privateID), nil); got.Code != http.StatusNotFound {
		t.Fatalf("another reader could open the private edition: %d", got.Code)
	}
	if err := s.SetState(t.Context(), 3, privateID, "skipped", true); err != nil {
		t.Fatal(err)
	}
	checkShelf(2, "all", "", unrelatedID, secondID)
	if err := s.SetState(t.Context(), 2, firstID, "read", true); err != nil {
		t.Fatal(err)
	}
	checkShelf(2, "unread", "", unrelatedID)
	if got := checkShelf(2, "all", "", unrelatedID, secondID); !got[1].Read {
		t.Fatal("the new edition hides the read state of the group")
	}
	if err := s.SetState(t.Context(), 2, secondID, "read", false); err != nil {
		t.Fatal(err)
	}
	checkShelf(2, "unread", "", unrelatedID, secondID)
	if err := s.SetState(t.Context(), 2, secondID, "skipped", true); err != nil {
		t.Fatal(err)
	}
	checkShelf(2, "all", "", unrelatedID)
	checkShelf(2, "skipped", "", secondID)
	checkShelf(2, storySearchView, "electric ferry", unrelatedID, secondID)
	if err := s.SetState(t.Context(), 2, secondID, "skipped", false); err != nil {
		t.Fatal(err)
	}
	checkShelf(2, "unread", "", unrelatedID, secondID)
	otherReader := checkShelf(3, storySearchView, "electric ferry", unrelatedID, secondID)
	if versions := otherReader[1].OtherVersions; len(versions) != 1 || versions[0].ID != privateID {
		t.Fatalf("group versions did not respect reverse visibility: %v", versions)
	}
}

func TestExistingStoryGroupsMergeOnUpgrade(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	a := recommendationSource(t, s, 2, "first-publisher", false)
	b := recommendationSource(t, s, 2, "second-publisher", false)
	ctx := t.Context()
	if _, err := s.DB.Exec("DROP TRIGGER story_variants_flat_group; PRAGMA user_version=11"); err != nil {
		t.Fatal(err)
	}
	// Seed like a store whose same-source clusters already exist before v12.
	for i, f := range []Feed{a, b} {
		var ids [2]int64
		for j, headline := range []string{ferryHeadline, ferryUpdate} {
			key := fmt.Sprintf("%d-%d", i, j)
			if err := s.DB.QueryRowContext(ctx, "INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(?,?,?,?,?,?) RETURNING id",
				f.ID, key, headline, repeatStory(key, headline, 0).URL, "", int64(i+j)).Scan(&ids[j]); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.DB.Exec("INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", ids[1], ids[0]); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	rows, _, err := upgraded.Entries(ctx, 2, Filter{View: "all"})
	if err != nil || len(rows) != 1 || len(rows[0].OtherVersions) != 3 {
		t.Fatal("upgrade did not merge known publisher groups", rows, err)
	}
}

// Upgrading regroups the stories already on the shelf once, so better
// matching reaches them and not only stories fetched afterwards.
func TestStoryGroupsRegroupOnceOnUpgrade(t *testing.T) {
	t.Parallel()
	s, ids := groupingFixture(t, peacekeeperStories...)
	reopen := func(version string) *Store {
		t.Helper()
		if _, err := s.DB.Exec("DELETE FROM story_variants; PRAGMA user_version=" + version); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		upgraded, err := OpenStore(s.Directory)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = upgraded.Close() })
		return upgraded
	}
	s = reopen("26")
	anchor := storyGroupOf(t, s, ids["first"])
	if storyGroupOf(t, s, ids["second"]) != anchor || storyGroupOf(t, s, ids["third"]) != anchor {
		t.Fatal("upgrading from schema 26 left existing coverage ungrouped")
	}
	if storyGroupOf(t, s, ids["drift"]) == anchor {
		t.Fatal("the upgrade regroup let a group drift")
	}
	s = reopen(fmt.Sprint(currentSchema))
	var groups int
	if err := s.DB.QueryRow("SELECT count(*) FROM story_variants").Scan(&groups); err != nil || groups != 0 {
		t.Fatalf("opening a current store regrouped again: %d rows, %v", groups, err)
	}
}

func TestStoryCoverageLabelsAndFold(t *testing.T) {
	t.Parallel()
	versions := func(sources ...string) []StoryVersion {
		var v []StoryVersion
		for i, s := range sources {
			v = append(v, StoryVersion{ID: int64(i + 2), Title: "t", Source: s})
		}
		return v
	}
	for _, c := range []struct {
		entry Entry
		want  string
	}{
		{Entry{Source: "Wire", OtherVersions: versions("Daily")}, "2 sources"},
		{Entry{Source: "Wire", OtherVersions: versions("Daily", "Daily", "Wire")}, "2 sources"},
		{Entry{Source: "Wire", OtherVersions: versions("Wire")}, "2 versions"},
		{Entry{Source: "Wire", OtherVersions: versions("Wire", "Wire")}, "3 versions"},
		{Entry{Source: "Wire", OtherVersions: versions("A", "B", "C", "D")}, "5 sources"},
	} {
		if got := storyCoverage(c.entry); got != c.want {
			t.Errorf("storyCoverage(%v) = %q, want %q", c.entry.OtherVersions, got, c.want)
		}
	}
	// Every version is either listed or folded, never both or neither.
	for n := range 12 {
		v := make([]StoryVersion, n)
		beyond := versionsBeyond(v)
		if beyond < 0 || min(n, storyStackShown)+beyond != n {
			t.Fatalf("%d versions: %d folded with %d shown", n, beyond, storyStackShown)
		}
	}
}

// A story several publishers covered appears once as a stacked card naming
// them, with the first few listed and the rest folded away.
func TestStoryStackOnShelf(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	var ids []int64
	for i := range 5 {
		f := testSource(t, h.store, 2, fmt.Sprintf("publisher%d", i), false)
		id := entryID(t, h.store, f)
		title := fmt.Sprintf("Report %d on the harbour bridge", i)
		if i == 0 {
			title = `<b>Report 0</b> on the harbour bridge`
		}
		if _, err := h.store.DB.Exec("UPDATE entries SET title=?,published=? WHERE id=?", title, fixtureTime.Unix()+int64(i), id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := h.store.DB.Exec("DELETE FROM story_variants"); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[1:] {
		if _, err := h.store.DB.Exec("INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", id, ids[0]); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/", "/?view=all"} {
		w := h.request(2, "GET", path, nil)
		body := w.Body.String()
		if w.Code != http.StatusOK || strings.Count(body, `class="story-row `) != 1 {
			t.Fatalf("%s: the group did not become one card (status %d)", path, w.Code)
		}
		if !strings.Contains(body, `story-stack" data-stack="2"`) || !strings.Contains(body, `<span class="story-coverage-count">5 sources</span>`) {
			t.Fatalf("%s: the card is not stacked and labeled with its five sources", path)
		}
		section := body[strings.Index(body, `class="story-coverage"`):]
		section = section[:strings.Index(section, "</section>")]
		listed, folded, _ := strings.Cut(section, `<details class="story-coverage-more"><summary>1 more</summary>`)
		if folded == "" {
			t.Fatalf("%s: the fifth report was not folded under 1 more", path)
		}
		for i, part := range []string{listed, listed, listed, folded} {
			id := ids[3-i]
			if !strings.Contains(part, fmt.Sprintf(`href="/story/%d?return_to=`, id)) || !strings.Contains(part, fmt.Sprintf("publisher%d</span>", 3-i)) {
				t.Fatalf("%s: report %d is not where it belongs", path, 3-i)
			}
		}
		if strings.Contains(listed, fmt.Sprintf(`href="/story/%d?`, ids[0])) || strings.Contains(body, "<b>Report 0</b>") || !strings.Contains(folded, "&lt;b&gt;Report 0&lt;/b&gt;") {
			t.Fatalf("%s: the folded report leaked into the list or was not escaped", path)
		}
	}
}
