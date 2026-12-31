package reader

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func recommendationSource(t *testing.T, s *Store, uid int64, name string, household bool) Feed {
	t.Helper()
	f := Feed{URL: "https://example.org/" + name, Title: name}
	if err := s.Subscribe(t.Context(), uid, []Feed{f}, household); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow("SELECT id FROM feeds WHERE url=?", f.URL).Scan(&f.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

func recommendationStory(t *testing.T, s *Store, feedID, owner int64, title string, published time.Time) int64 {
	t.Helper()
	var importOwner any
	if owner != 0 {
		importOwner = owner
	}
	result, err := s.DB.Exec(
		"INSERT INTO entries(feed_id,key,title,url,body,published,import_owner) VALUES(?,?,?,?,?,?,?)",
		feedID, title, title, "https://example.org/story/"+url.PathEscape(title), "A story about a useful idea.", published.Unix(), importOwner,
	)
	if err != nil {
		t.Fatal(err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func recommendationIDs(t *testing.T, s *Store, uid int64, f Filter, now time.Time) []int64 {
	t.Helper()
	f.View = interestView
	entries, err := s.recommendations(t.Context(), uid, f, now)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	return ids
}

func saveTestInterests(t *testing.T, s *Store, uid int64, phrases ...string) {
	t.Helper()
	for _, phrase := range phrases {
		if err := s.saveInterest(t.Context(), uid, phrase); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecommendationsMatchPhrasesAndRespectVisibility(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now().Truncate(time.Second)
	feed := recommendationSource(t, s, 2, "technology", false)
	memberFeed := recommendationSource(t, s, 3, "private", false)
	sharedFeed := recommendationSource(t, s, 1, "household", true)
	saveTestInterests(t, s, 2, "ham radio", "半導体", "café")
	saveTestInterests(t, s, 3, "photography")

	title := recommendationStory(t, s, feed.ID, 0, "Putting a HAM-RADIO antenna outside", now)
	summary := recommendationStory(t, s, feed.ID, 0, "Weekend projects", now)
	if _, err := s.DB.Exec("UPDATE entries SET body='Build an antenna for ham radio.' WHERE id=?", summary); err != nil {
		t.Fatal(err)
	}
	cjk := recommendationStory(t, s, feed.ID, 0, "日本の半導体産業", now.Add(-time.Hour))
	accent := recommendationStory(t, s, feed.ID, 0, "A CAFE\u0301 in Osaka", now.Add(-2*time.Hour))
	shared := recommendationStory(t, s, sharedFeed.ID, 0, "Another ham radio weekend", now)
	recommendationStory(t, s, feed.ID, 0, "Birmingham radio schedule", now)
	recommendationStory(t, s, feed.ID, 0, "Quarterly earnings", now)
	recommendationStory(t, s, memberFeed.ID, 0, "Ham radio private to another subscription", now)
	recommendationStory(t, s, feed.ID, 3, "A privately imported ham radio story", now)
	recommendationStory(t, s, feed.ID, 0, "Ham radio from last year", now.AddDate(0, 0, -31))
	recommendationStory(t, s, feed.ID, 0, "Ham radio from tomorrow", now.Add(time.Hour))
	for _, state := range []string{"read", "saved"} {
		id := recommendationStory(t, s, feed.ID, 0, "Ham radio "+state, now)
		if err := s.SetState(t.Context(), 2, id, state, true); err != nil {
			t.Fatal(err)
		}
	}
	if got := recommendationIDs(t, s, 2, Filter{}, now); !slices.Equal(got, []int64{title, cjk, accent, summary}) {
		t.Fatalf("incorrect ranked matches: %v", got)
	}
	if got := recommendationIDs(t, s, 3, Filter{}, now); len(got) != 0 {
		t.Fatalf("another reader's saved interests leaked: %v", got)
	}
	if _, err := s.DB.Exec("UPDATE users SET group_optin=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if got := recommendationIDs(t, s, 2, Filter{FeedID: sharedFeed.ID}, now); !slices.Equal(got, []int64{shared}) {
		t.Fatalf("household opt-in or source filtering failed: %v", got)
	}
}

func TestRecommendationsLimitAndSourceVariety(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now()
	saveTestInterests(t, s, 2, "radio")
	first := map[int64]bool{}
	for i := range 15 {
		feed := recommendationSource(t, s, 2, fmt.Sprintf("publisher-%d", i), false)
		for j := range 5 {
			id := recommendationStory(t, s, feed.ID, 0, fmt.Sprintf("Radio %d %d", i, j), now.Add(-time.Duration(10*i+j)*time.Minute))
			first[id] = j == 0
		}
	}
	got := recommendationIDs(t, s, 2, Filter{}, now)
	if len(got) != recommendationLimit || !slices.Equal(got, recommendationIDs(t, s, 2, Filter{}, now)) {
		t.Fatalf("unstable or incomplete picks: %v", got)
	}
	for _, id := range got {
		if !first[id] {
			t.Fatalf("repeat source ranked above a first pick: %v", got)
		}
	}
}

func TestRecommendationsHTTPContract(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	const shelf = lookPath
	now := time.Now()
	feed := recommendationSource(t, h.store, 2, "mine", false)
	recommendationStory(t, h.store, feed.ID, 0, "A <script>radio project</script>", now.Add(-time.Second))
	page := h.request(2, http.MethodGet, shelf, nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Add an interest or two") ||
		strings.Contains(page.Body.String(), "radio project") {
		t.Fatal("the empty shelf invented matches")
	}
	for _, malformed := range [][]string{{"---"}, {"radio", "music"}, {"\x00radio"}} {
		if w := h.request(2, http.MethodPost, "/sources/search/save", url.Values{"interest": malformed}); w.Code != http.StatusBadRequest {
			t.Fatalf("saved an invalid interest %q: %d", malformed, w.Code)
		}
	}
	w := h.request(2, http.MethodPost, "/sources/search/save", url.Values{"interest": {"radio"}, "from": {"interests"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != shelf+"#saved-interests" {
		t.Fatal("could not save an interest with no search provider")
	}
	for _, path := range []string{"/?view=interests", "/?view=for-you", "/?view=interests&tag=radio&resume=1"} {
		if old := h.request(2, http.MethodGet, path, nil); old.Code != http.StatusSeeOther || old.Header().Get("Location") != shelf {
			t.Fatalf("%s no longer leads to the list: %d", path, old.Code)
		}
	}
	for _, path := range []string{shelf} {
		page := h.request(2, http.MethodGet, path, nil)
		body := page.Body.String()
		if page.Code != http.StatusOK || !strings.Contains(body, "<h1>Worth a look</h1>") ||
			!strings.Contains(body, `href="/worth-a-look" aria-current="page"`) ||
			!strings.Contains(body, html.EscapeString("A <script>radio project</script>")) ||
			strings.Contains(body, "<script>radio project") || !strings.Contains(body, "Mentions “radio” in the headline") {
			t.Fatalf("%s did not show a safe, explained match", path)
		}
	}
	if w := h.request(2, http.MethodGet, "/?view=interests&page=2", nil); w.Code != http.StatusBadRequest {
		t.Fatal("unsupported pagination was accepted")
	}
	if w := h.request(2, http.MethodPost, "/sources/search/remove", url.Values{"interest": {"radio"}, "from": {"interests"}}); w.Code != http.StatusSeeOther {
		t.Fatal("could not remove a saved interest")
	}
	if body := h.request(2, http.MethodGet, shelf, nil).Body.String(); strings.Contains(body, "radio project") {
		t.Fatal("removed interest kept influencing output")
	}
}

func TestRecommendationsLearnFromOpeningsWithoutInterests(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	now := time.Now().Truncate(time.Second)
	publisher := recommendationSource(t, h.store, 2, "circuits", false)
	other := recommendationSource(t, h.store, 2, "workshop", false)
	if err := h.store.Subscribe(t.Context(), 3, []Feed{publisher, other}, false); err != nil {
		t.Fatal(err)
	}
	opener := recommendationStory(t, h.store, publisher.ID, 0, "Build an antenna", now)
	second := recommendationStory(t, h.store, publisher.ID, 0, "Antennas for the roof", now)
	recommendationStory(t, h.store, publisher.ID, 0, "Repairing a battery", now)
	sameTopic := recommendationStory(t, h.store, other.ID, 0, "Choosing another antenna", now)
	if got := recommendationIDs(t, h.store, 2, Filter{}, now); len(got) != 0 {
		t.Fatal("cold shelf invented reading feedback", got)
	}
	for _, id := range []int64{opener, second} {
		if w := h.request(2, "GET", fmt.Sprintf("/story/%d", id), nil); w.Code != 200 {
			t.Fatal("opening a story failed", w.Code)
		}
	}
	if got := recommendationIDs(t, h.store, 2, Filter{}, time.Now()); !slices.Equal(got, []int64{sameTopic, opener, second}) {
		t.Fatalf("opening stories should learn a topic without hiding their unread entries: %v", got)
	}
	if got := recommendationIDs(t, h.store, 3, Filter{}, time.Now()); len(got) != 0 {
		t.Fatal("another reader inherited the signals", got)
	}
	if err := h.store.SetState(t.Context(), 2, sameTopic, "skipped", true); err != nil {
		t.Fatal(err)
	}
	if got := recommendationIDs(t, h.store, 2, Filter{}, time.Now()); !slices.Equal(got, []int64{opener, second}) {
		t.Fatal("skipped story appeared in learned matches", got)
	}
}

func TestRecommendationsStartWithExistingReadingMarkers(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now().Truncate(time.Second)
	feed := recommendationSource(t, s, 2, "already-followed", false)
	for _, title := range []string{"Watercolor supplies on a budget", "Making a watercolor from natural pigment"} {
		saved := recommendationStory(t, s, feed.ID, 0, title, now)
		if err := s.SetState(t.Context(), 2, saved, "saved", true); err != nil {
			t.Fatal(err)
		}
	}
	unread := recommendationStory(t, s, feed.ID, 0, "Framing a watercolor landscape", now)
	recommendationStory(t, s, feed.ID, 0, "A newer story about baking", now)
	if got := recommendationIDs(t, s, 2, Filter{}, now); !slices.Equal(got, []int64{unread}) {
		t.Fatal("existing reading state was not used when starting out", got)
	}
}

func TestRecommendationsCollapseDuplicateLinksAndUseSkips(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now().Truncate(time.Second)
	first := recommendationSource(t, s, 2, "first-feed", false)
	second := recommendationSource(t, s, 2, "second-feed", false)
	saveTestInterests(t, s, 2, "radio", "photography")
	radio := recommendationStory(t, s, first.ID, 0, "An antenna for radio", now)
	photo := recommendationStory(t, s, first.ID, 0, "Photography in winter", now.Add(-time.Hour))
	skipped := recommendationStory(t, s, first.ID, 0, "An old radio story", now.Add(-2*time.Hour))
	copyID := recommendationStory(t, s, second.ID, 0, "A copied radio story", now.Add(-3*time.Hour))
	skippedAgain := recommendationStory(t, s, second.ID, 0, "Another skipped radio story", now.Add(-4*time.Hour))
	if _, err := s.DB.Exec("UPDATE entries SET url=(SELECT url FROM entries WHERE id=?) WHERE id=?", skipped, copyID); err != nil {
		t.Fatal(err)
	}
	want := []int64{radio, skippedAgain, photo, skipped}
	// First stories from each publisher precede a second match in the same grade.
	if got := recommendationIDs(t, s, 2, Filter{}, now); !slices.Equal(got, want) {
		t.Fatalf("exact duplicate survived or ranked incorrectly: %v, want %v", got, want)
	}
	for _, id := range []int64{skipped, copyID} {
		if err := s.SetState(t.Context(), 2, id, "skipped", true); err != nil {
			t.Fatal(err)
		}
	}
	if got := recommendationIDs(t, s, 2, Filter{}, now); !slices.Equal(got, []int64{radio, skippedAgain, photo}) {
		t.Fatalf("one distinct skip should hide its copies without demoting the interest: %v", got)
	}
	if err := s.SetState(t.Context(), 2, skippedAgain, "skipped", true); err != nil {
		t.Fatal(err)
	}
	if got := recommendationIDs(t, s, 2, Filter{}, now); !slices.Equal(got, []int64{photo, radio}) {
		t.Fatalf("repeated skips should move matching topics down without hiding them: %v", got)
	}
	if err := s.SetState(t.Context(), 2, skippedAgain, "skipped", false); err != nil {
		t.Fatal(err)
	}
	if got := recommendationIDs(t, s, 2, Filter{}, now); !slices.Equal(got, []int64{radio, skippedAgain, photo}) {
		t.Fatalf("undo skip did not restore the original topic ranking: %v", got)
	}
}

func FuzzInterestMatchesWholeWords(f *testing.F) {
	f.Add("radio")
	f.Add("café")
	f.Fuzz(func(t *testing.T, word string) {
		if word == "" || len(word) > 200 || strings.Contains(interestWords(word), " ") {
			return
		}
		interests := readingInterests([]string{word})
		if len(interests) == 0 || interests[0].Unspaced {
			return
		}
		if _, score := bestInterest(interests, word, ""); score != 8 {
			t.Fatal("interest did not match itself")
		}
		if _, score := bestInterest(interests, "before"+interests[0].Words+"after", ""); score != 0 {
			t.Fatal("matched inside a word")
		}
	})
}

func TestRecommendationsSkipAllKnownVersions(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now().Truncate(time.Second)
	feed := recommendationSource(t, s, 2, "harbor", false)
	saveTestInterests(t, s, 2, "electric ferry")
	first := repeatStory("one", ferryHeadline, now.Add(-time.Hour).Unix())
	update := repeatStory("two", ferryUpdate, now.Unix())
	applyRepeatStories(t, s, feed, first)
	applyRepeatStories(t, s, feed, update)
	id := repeatID(t, s, feed, first.Key)
	if got := recommendationIDs(t, s, 2, Filter{}, now); len(got) != 1 {
		t.Fatalf("repeat fixture was not grouped: %v", got)
	}
	if err := s.SetState(t.Context(), 2, id, "skipped", true); err != nil {
		t.Fatal(err)
	}
	if got := recommendationIDs(t, s, 2, Filter{}, now); len(got) != 0 {
		t.Fatalf("a skipped story resurfaced through another headline: %v", got)
	}
}

func TestInterestMatcherKeepsLanguageNames(t *testing.T) {
	t.Parallel()
	interests := readingInterests([]string{"C++", "C#", "electronics"})
	for _, tc := range []struct{ headline, want string }{
		{"C++ for makers", "C++"},
		{"Learning c# in a weekend", "C#"},
		{"DIY #electronics", "electronics"},
		{"A primer on C", ""},
	} {
		if got, _ := bestInterest(interests, tc.headline, ""); got.Phrase != tc.want {
			t.Errorf("%q matched %q, want %q", tc.headline, got.Phrase, tc.want)
		}
	}
}

func TestRecommendationsUsePublisherTopicsAndStoredText(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := t.Context()
	now := time.Now().Truncate(time.Second)
	feed := recommendationSource(t, s, 2, "journal", false)
	recommendationSource(t, s, 3, "journal", false)
	for _, uid := range []int64{2, 3} {
		saveTestInterests(t, s, uid, "landscape photography", "packet radio", "screen printing")
	}
	topic := repeatStory("tagged", "At the edge of the dunes", now.Unix())
	topic.Topics = []string{"Landscape photography"}
	applyRepeatStories(t, s, feed, topic)
	tagged := repeatID(t, s, feed, topic.Key)
	related := recommendationStory(t, s, feed.ID, 0, "Photography tips for landscapes", now)
	feedText := recommendationStory(t, s, feed.ID, 0, "How the old station got a second life", now)
	if _, err := s.DB.Exec("UPDATE entries SET body=? WHERE id=?", strings.Repeat("A short preface. ", 280)+"The club operates a packet radio network.", feedText); err != nil {
		t.Fatal(err)
	}
	private := recommendationStory(t, s, feed.ID, 0, "Making the most of a small shop", now)
	if _, err := s.DB.Exec("INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) VALUES(2,?,'A setup for screen printing.','',?)", private, now.Unix()); err != nil {
		t.Fatal(err)
	}
	recommendationStory(t, s, feed.ID, 0, "Radio antenna repairs, county fair results, and preparing the mail packet", now)
	beyondLimit := recommendationStory(t, s, feed.ID, 0, "Entire annual report", now)
	if _, err := s.DB.Exec("UPDATE entries SET body=? WHERE id=?", strings.Repeat("x", storyTextLimit)+" packet radio", beyondLimit); err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{
		tagged:   "Matches “landscape photography” in the publisher topics",
		related:  "Related to “landscape photography” in the headline",
		feedText: "Matches “packet radio” in the feed text",
		private:  "Matches “screen printing” in the full story",
	}
	for _, uid := range []int64{2, 3} {
		got, err := s.recommendations(ctx, uid, Filter{}, now)
		if err != nil || len(got) != len(want) || got[0].ID != tagged {
			t.Fatalf("member %d got unexpected matches: %+v %v", uid, got, err)
		}
		for _, e := range got {
			if e.RecommendationReason != want[e.ID] || want[e.ID] == "" {
				t.Errorf("member %d story %q has incorrect reason %q", uid, e.Title, e.RecommendationReason)
			}
		}
		delete(want, private)
	}
}

func TestRecommendationsLearnRepeatedPublisherSubjectsAcrossFeeds(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now().Truncate(time.Second)
	first := recommendationSource(t, s, 2, "station", false)
	second := recommendationSource(t, s, 2, "club", false)
	add := func(feed Feed, key, title string) int64 {
		story := repeatStory(key, title, now.Unix())
		story.Topics = []string{"Amateur radio"}
		applyRepeatStories(t, s, feed, story)
		return repeatID(t, s, feed, story.Key)
	}
	opened := add(first, "one", "The first contact")
	saved := add(first, "two", "A new tower on the hill")
	suggested := add(second, "three", "When the bands wake up")
	bulk := add(first, "four", "A very quiet receiver")
	recommendationStory(t, s, first.ID, 0, "Reports from the football league", now)
	if err := s.recordStoryVisit(t.Context(), 2, opened, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(t.Context(), 2, bulk, "read", true); err != nil {
		t.Fatal(err)
	}
	if got := recommendationIDs(t, s, 2, Filter{}, now); len(got) != 0 {
		t.Fatalf("one open and a read marker should not establish a preference: %v", got)
	}
	if err := s.SetState(t.Context(), 2, saved, "saved", true); err != nil {
		t.Fatal(err)
	}
	entries, err := s.recommendations(t.Context(), 2, Filter{}, now)
	if err != nil || len(entries) != 2 || entries[0].ID != suggested || entries[1].ID != opened ||
		entries[0].RecommendationReason != "Similar to stories you read about “Amateur radio”" {
		t.Fatalf("did not learn the shared publisher subject: %v %v", entries, err)
	}
	alternate := recommendationStory(t, s, second.ID, 0, "A contact journal entry", now)
	if _, err := s.DB.Exec("INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", alternate, opened); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(t.Context(), 2, alternate, "skipped", true); err != nil {
		t.Fatal(err)
	}
	if got := recommendationIDs(t, s, 2, Filter{}, now); len(got) != 0 {
		t.Fatalf("a skipped story counted as a positive signal: %v", got)
	}
}

func TestNearbyInterestTerms(t *testing.T) {
	t.Parallel()
	interests := readingInterests([]string{"landscape photography"})
	for _, tc := range []struct {
		headline string
		score    int
	}{
		{"LANDSCAPE photography basics", 8},
		{"Photography for landscapes", 6},
		{"How to approach photography for landscapes", 6},
		{"A landscapes workshop on photography", 6},
		{"Photography schools in Madrid, plus new protected landscape designations", 0},
		{"Photos of landscapes", 0},
		{"Microphotography for landscapes", 0},
	} {
		if _, score := bestInterest(interests, tc.headline, ""); score != tc.score {
			t.Errorf("%q scored %d, want %d", tc.headline, score, tc.score)
		}
	}
}
