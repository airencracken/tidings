// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func tasteExec(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if _, err := s.DB.Exec(query, args...); err != nil {
		t.Fatal(query, err)
	}
}

// tasteStories adds n stories about a subject to a source.
func tasteStories(t *testing.T, s *Store, feedID int64, subject string, n int, now time.Time) []int64 {
	t.Helper()
	var ids []int64
	for i := range n {
		ids = append(ids, recommendationStory(t, s, feedID, 0, fmt.Sprintf("%s notes number %d", subject, i), now.Add(-time.Duration(i+1)*time.Hour)))
	}
	return ids
}

func TestReadingTasteFromHistory(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s, now := h.store, time.Now()
	feed := recommendationSource(t, s, 2, "mixed", false)
	darkroom := tasteStories(t, s, feed.ID, "darkroom", 10, now)
	football := tasteStories(t, s, feed.ID, "football", 10, now)

	// Too little history: the reader's subscriptions stand in.
	taste, err := s.readingTaste(t.Context(), 2, now)
	if err != nil {
		t.Fatal(err)
	}
	if taste.fromReading || taste.like[wordStem("darkroom")] == 0 || taste.like[wordStem("football")] == 0 {
		t.Fatalf("a reader with no history should be described by what they follow: %+v", taste)
	}

	for i, id := range darkroom {
		tasteExec(t, s, "INSERT INTO story_visits(user_id,entry_id,opened) VALUES(2,?,?)", id, now.Add(-time.Duration(i)*time.Minute).Unix())
	}
	tasteExec(t, s, "INSERT INTO states(user_id,entry_id,saved) VALUES(2,?,1)", darkroom[0])
	for _, id := range football[:6] {
		tasteExec(t, s, "INSERT INTO states(user_id,entry_id,skipped) VALUES(2,?,1)", id)
	}
	taste, err = s.readingTaste(t.Context(), 2, now)
	if err != nil {
		t.Fatal(err)
	}
	if !taste.fromReading || taste.like[wordStem("darkroom")] < 0.99 || taste.like[wordStem("football")] != 0 {
		t.Fatalf("reading history ignored: %+v", taste.like)
	}
	if taste.avoid[wordStem("football")] < 0.99 || taste.avoid[wordStem("darkroom")] != 0 {
		t.Fatalf("skips not counted against: %+v", taste.avoid)
	}

	// Another member's history says nothing about this one.
	other, err := s.readingTaste(t.Context(), 3, now)
	if err != nil {
		t.Fatal(err)
	}
	if other.fromReading || len(other.like) != 0 || len(other.avoid) != 0 {
		t.Fatalf("member 3 saw member 2's reading: %+v", other)
	}

	// History older than the window falls away.
	later, err := s.readingTaste(t.Context(), 2, now.AddDate(0, 0, recommendationDays+2))
	if err != nil {
		t.Fatal(err)
	}
	if later.fromReading {
		t.Fatal("month-old reading still counted")
	}
}

func TestReadingTasteIgnoresOtherMembersImports(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s, now := h.store, time.Now()
	feed := recommendationSource(t, s, 2, "imports", false)
	recommendationSource(t, s, 3, "imports", false)
	for i := range 10 {
		id := recommendationStory(t, s, feed.ID, 3, fmt.Sprintf("secret beekeeping diary %d", i), now.Add(-time.Hour))
		// Even a stray visit row must not reveal another member's import.
		tasteExec(t, s, "INSERT INTO story_visits(user_id,entry_id,opened) VALUES(2,?,?)", id, now.Unix())
	}
	taste, err := s.readingTaste(t.Context(), 2, now)
	if err != nil {
		t.Fatal(err)
	}
	if taste.like[wordStem("beekeeping")] != 0 {
		t.Fatal("another member's imported stories shaped this reader's taste")
	}
}

func TestReadingTasteSavedCountsMore(t *testing.T) {
	t.Parallel()
	v := weightedVector([]string{"darkroom chemistry", "football league"}, []float64{3, 1})
	if v[wordStem("darkroom")] != 0.75 || v[wordStem("football")] != 0.25 {
		t.Errorf("weighted vector %v", v)
	}
	if len(weightedVector(nil, nil)) != 0 || len(weightedVector([]string{"darkroom"}, []float64{0})) != 0 {
		t.Error("no weight gave a taste")
	}
	like, avoid, source := termVector{"a": 1}, termVector{"a": 1}, termVector{"a": 1}
	if got := tasteScore(like, avoid, source); got != 30 {
		t.Errorf("skips count half against: %v", got)
	}
	if got := tasteScore(termVector{"b": 1}, avoid, source); got != 0 {
		t.Errorf("a taste score below zero: %v", got)
	}
}

// The landing page, end to end: a member who reads about film photography
// sees photography sources first, with reasons naming shared subjects, and
// another member does not.
func TestDiscoverLandingPageLearnsFromReading(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s, now := h.store, time.Now()
	feed := recommendationSource(t, s, 2, "camera-club", false)
	recommendationSource(t, s, 3, "kitchen", false)
	for i := range 12 {
		title := fmt.Sprintf("Developing film in the darkroom with vintage lenses, roll %d", i)
		id := recommendationStory(t, s, feed.ID, 0, title, now.Add(-time.Duration(i+1)*time.Hour))
		tasteExec(t, s, "UPDATE entries SET body=? WHERE id=?", "Analog photography: film stocks, cameras, darkroom prints and lenses.", id)
		tasteExec(t, s, "INSERT INTO story_visits(user_id,entry_id,opened) VALUES(2,?,?)", id, now.Add(-time.Duration(i)*time.Minute).Unix())
	}
	w := h.request(2, "GET", "/discover?language=English", nil)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Close to camera-club") {
		t.Fatal("landing page reasons do not name the source they are close to")
	}
	cards := strings.Split(body, `class="paper finder-card"`)[1:]
	if len(cards) < 6 {
		t.Fatalf("only %d cards", len(cards))
	}
	photo := 0
	for _, card := range cards[:6] {
		if strings.Contains(card, "Photography ·") {
			photo++
		}
	}
	if photo < 3 {
		t.Errorf("%d of the first six sources are photography", photo)
	}
	if !strings.Contains(body, "Recent headlines") || !strings.Contains(body, "stories a") && !strings.Contains(body, "story a week") {
		t.Error("cards lack posting rates or recent headlines")
	}
	other := h.request(3, "GET", "/discover?language=English", nil)
	if strings.Contains(other.Body.String(), "Close to camera-club") {
		t.Error("member 3's landing page used member 2's sources")
	}
}

// A source close to no one source still says which words it shares, and says
// they come from reading only when they do. That holds for a source with a
// place on the map and for one too new to have one.
func TestDiscoverReasonsSayWhereTheWordsComeFrom(t *testing.T) {
	t.Parallel()
	const address = "https://chips.example/rss"
	catalog := []Suggestion{{Title: "Chip Blog", Category: "Tech", Language: "English", URL: address}}
	words := termVector{"coprocessor": 1}
	for _, reading := range []bool{true, false} {
		for name, fits := range map[string]map[string]sourceFit{"new": nil, "placed": {address: {score: 3}}} {
			ranking := directoryRanking{
				profiles: map[string]TopicProfile{address: {Terms: []ProfileTerm{{Stem: "coprocessor", Word: "coprocessor", Weight: 0.5}}, Stories: 4}},
				taste:    readingTaste{like: words, fromReading: reading},
				space:    catalogSpace(),
				fits:     fits,
			}
			results := rankDirectory(catalog, map[string]bool{"Tech": true}, nil, finderView{}, nil, ranking)
			if len(results) != 1 {
				t.Fatalf("%s: %d results", name, len(results))
			}
			want := "Close to what you follow: coprocessor"
			if reading {
				want = "Close to your reading: coprocessor"
			}
			if got := results[0].Reason; got != want {
				t.Errorf("%s, from reading %v: reason %q, want %q", name, reading, got, want)
			}
		}
	}
}

// Search also finds sources by what their stories are about, after
// matches on their names and blurbs.
func TestDiscoverSearchMatchesStoryWords(t *testing.T) {
	t.Parallel()
	catalog := []Suggestion{
		{Title: "Chip Blog", Category: "Tech", Language: "English", URL: "https://a.example/rss", Description: "Silicon notes."},
		{Title: "General Weekly", Category: "Tech", Language: "English", URL: "https://b.example/rss", Description: "Miscellany."},
		{Title: "Coprocessor Digest", Category: "Tech", Language: "English", URL: "https://c.example/rss", Description: "About coprocessor design."},
	}
	ranking := directoryRanking{profiles: map[string]TopicProfile{
		"https://a.example/rss": {Terms: []ProfileTerm{{Stem: "coprocessor", Word: "coprocessor", Weight: 0.5}}, Stories: 4},
		"https://b.example/rss": {Terms: []ProfileTerm{{Stem: "garden", Word: "garden", Weight: 0.5}}, Stories: 4},
	}}
	results := rankDirectory(catalog, map[string]bool{"Tech": true}, nil, finderView{Query: "coprocessor"}, readingInterests([]string{"coprocessor"}), ranking)
	var titles []string
	for _, r := range results {
		titles = append(titles, r.Title)
	}
	if !slices.Equal(titles, []string{"Coprocessor Digest", "Chip Blog"}) {
		t.Fatalf("got %q", titles)
	}
	if results[0].score <= results[1].score {
		t.Error("a name match did not outrank a story-word match")
	}
	if results[1].Reason != "Matches “coprocessor”" {
		t.Errorf("story-word reason %q", results[1].Reason)
	}
}

func TestDiscoverLandingPageAdversarialHistory(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s, now := h.store, time.Now()
	feed := recommendationSource(t, s, 2, "odd", false)
	for i, title := range []string{"", "<script>alert(1)</script>", strings.Repeat("ẞ", 5000), "\x00\x01", "--- ... ---", "日本語の見出し", "' OR 1=1 --", "%s%n%x", "a b c", url.QueryEscape("&&&")} {
		id := recommendationStory(t, s, feed.ID, 0, fmt.Sprintf("%s %d", title, i), now.Add(-time.Hour))
		tasteExec(t, s, "INSERT INTO story_visits(user_id,entry_id,opened) VALUES(2,?,?)", id, now.Unix())
		tasteExec(t, s, "INSERT INTO states(user_id,entry_id,saved) VALUES(2,?,1)", id)
	}
	w := h.request(2, "GET", "/discover", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "<script>alert(1)</script>") {
		t.Fatal("odd history broke the landing page", w.Code)
	}
}
