// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/quick"
	"time"
	"unicode/utf8"
)

func TestFeedPublisherTopics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, xml string
		want      []string
	}{
		{"RSS", `<rss xmlns:dc="http://purl.org/dc/elements/1.1/"><channel><category>Feed only</category>
			<item><link>https://example.org/one</link><category>Sports</category><category> sports </category>
			<category><![CDATA[<script>discard</script>Music]]></category><dc:subject>Amateur radio</dc:subject>
			<category>https://example.org/sports</category></item></channel></rss>`, []string{"Sports", "Music", "Amateur radio"}},
		{"Atom", `<feed xmlns="http://www.w3.org/2005/Atom"><entry><link href="https://example.org/one"/>
			<category term="foo" label="Landscape photography"/><category term="Makers"/>
			<category term="https://example.org/taxonomy"/></entry></feed>`, []string{"Landscape photography", "Makers"}},
		{"RDF", `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
			<item><link>https://example.org/one</link><dc:subject>半導体</dc:subject></item></rdf:RDF>`, []string{"半導体"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed, err := ParseFeed([]byte(tc.xml), "https://example.org/feed", time.Now())
			if err != nil || len(feed.Entries) != 1 || !slices.Equal(feed.Entries[0].Topics, tc.want) {
				t.Fatalf("publisher topics: %+v, %v", feed.Entries, err)
			}
		})
	}
	item := xmlEntry{Categories: []xmlTopic{{Text: strings.Repeat("界", 1000)}, {Text: "A\u202eB"}}}
	for i := range 20 {
		item.Subjects = append(item.Subjects, xmlTopic{Text: fmt.Sprintf("Topic %d", i)})
	}
	topics := publisherTopics(item)
	if len(topics) != maxStoryTopics || !utf8.ValidString(topics[0]) || utf8.RuneCountInString(topics[0]) > maxTopicLength || topics[1] != "A B" {
		t.Fatalf("unbounded or unsanitized topics: %q", topics)
	}
}

func TestStoryTopicsUpgradeAndRefreshAtomicity(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "mixed-source", false)
	story := repeatStory("one", "The league makes a decision", time.Now().Unix())
	applyRepeatStories(t, s, feed, story)
	id := repeatID(t, s, feed, story.Key)
	if err := s.SetState(t.Context(), 2, id, "saved", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DROP TABLE story_topics; DROP TABLE muted_topics; PRAGMA user_version=12;
UPDATE feeds SET etag='v1',modified='last',next_check=1234`); err != nil {
		t.Fatal(err)
	}
	dir := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	var version, next int
	var etag string
	if err = s.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchema {
		t.Fatalf("topic migration did not run: %d %v", version, err)
	}
	if err = s.DB.QueryRow("SELECT etag||modified,next_check FROM feeds WHERE id=?", feed.ID).Scan(&etag, &next); err != nil || etag != "" || next != 1234 {
		t.Fatalf("migration should invalidate validators and keep the poll schedule: %q %d %v", etag, next, err)
	}
	for _, invalid := range []string{`null`, `"sports"`, `[]`, `[oops]`, "[" + strings.Repeat(`"sports",`, 16) + `"sports"]`} {
		if _, err := s.DB.Exec("INSERT INTO story_topics VALUES(?,?)", id, invalid); err == nil {
			t.Errorf("accepted invalid topics: %s", invalid)
		}
	}
	story.Topics = []string{"Sports"}
	applyRepeatStories(t, s, feed, story)
	got, err := s.Entry(t.Context(), 2, id)
	if err != nil || !got.Saved || !slices.Equal(got.Topics, story.Topics) {
		t.Fatalf("refresh lost state or metadata: %+v %v", got, err)
	}
	if _, err := s.DB.Exec(`CREATE TRIGGER reject_topic_update BEFORE UPDATE ON story_topics
BEGIN SELECT RAISE(ABORT, 'fixture rejected topics'); END;`); err != nil {
		t.Fatal(err)
	}
	update := story
	update.Title, update.Topics = "Different headline", []string{"Culture"}
	if err := s.ApplyFetch(t.Context(), feed, FetchResult{ETag: "new", Feed: ParsedFeed{Title: "New name", Entries: []Entry{update}}}); err == nil {
		t.Fatal("fetch reported success despite failing to store topics")
	}
	got, err = s.Entry(t.Context(), 2, id)
	if err != nil || !got.Saved || got.Title != story.Title || !slices.Equal(got.Topics, story.Topics) {
		t.Fatalf("a failed refresh changed the story: %+v %v", got, err)
	}
	story.Topics = nil
	applyRepeatStories(t, s, feed, story)
	got, err = s.Entry(t.Context(), 2, id)
	if err != nil || len(got.Topics) != 0 {
		t.Fatalf("removed publisher topic persisted: %v %v", got.Topics, err)
	}
	// HTML-safe JSON escaping must fit every label accepted by the feed parser.
	var item xmlEntry
	for i := range maxStoryTopics {
		item.Categories = append(item.Categories, xmlTopic{Text: string(rune('a'+i)) + strings.Repeat("&", maxTopicLength-1)})
	}
	story.Topics = publisherTopics(item)
	applyRepeatStories(t, s, feed, story)
	if got, err := s.Entry(t.Context(), 2, id); err != nil || len(got.Topics) != maxStoryTopics {
		t.Fatalf("valid escaped topic labels did not fit in the database: %v %v", got.Topics, err)
	}

}

func TestMutedTopicsHTTPContractAndShelfIsolation(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "daily", false)
	peer := recommendationSource(t, h.store, 2, "partner", false)
	if err := h.store.Subscribe(t.Context(), 3, []Feed{feed, peer}, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	story := repeatStory("tagged", "A championship moves indoors", now.Unix())
	story.Topics = []string{"High School Sports"}
	applyRepeatStories(t, h.store, feed, story)
	tagged := repeatID(t, h.store, feed, story.Key)
	headline := recommendationStory(t, h.store, feed.ID, 0, "The downtown sports report", now)
	bodyOnly := recommendationStory(t, h.store, feed.ID, 0, "Council approves library remodel", now)
	if _, err := h.store.DB.Exec("UPDATE entries SET body='Council also voted to repair the sports fields.' WHERE id=?", bodyOnly); err != nil {
		t.Fatal(err)
	}
	substring := recommendationStory(t, h.store, feed.ID, 0, "Sportswear maker hires locally", now)
	version := recommendationStory(t, h.store, peer.ID, 0, "A new venue after the rain", now)
	if _, err := h.store.DB.Exec("INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", version, tagged); err != nil {
		t.Fatal(err)
	}
	saveTestInterests(t, h.store, 2, "sports", "venue")
	for _, malformed := range [][]string{nil, {"---"}, {"sports", "music"}, {"\x00sports"}, {strings.Repeat("s", 201)}} {
		if w := h.request(2, http.MethodPost, "/interests/mute", url.Values{"topic": malformed}); w.Code != http.StatusBadRequest {
			t.Fatalf("accepted malformed mute %q: %d", malformed, w.Code)
		}
	}
	for _, tc := range []struct {
		path, key, value string
	}{
		{"/interests/mute", "csrf", "wrong"},
		{"/interests/unmute", "scope", "household"},
	} {
		if w := h.request(2, http.MethodPost, tc.path, url.Values{"topic": {"sports"}, tc.key: {tc.value}}); w.Code != http.StatusForbidden {
			t.Fatalf("%s accepted an unauthorized request: %d", tc.path, w.Code)
		}
	}
	for _, topic := range []string{"Sports", "#SPORTS"} {
		w := h.request(2, http.MethodPost, "/interests/mute", url.Values{"topic": {topic}})
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != lookPath+"#muted-topics" {
			t.Fatalf("unexpected mute response: %d %s", w.Code, w.Body.String())
		}
	}
	if mutes, err := h.store.mutedTopicList(t.Context(), 2); err != nil || len(mutes) != 1 || mutes[0].Phrase != "Sports" || mutes[0].Guess {
		t.Fatalf("case and hashtag variants should deduplicate: %v %v", mutes, err)
	}
	page := h.request(2, http.MethodGet, lookPath, nil).Body.String()
	if !strings.Contains(page, "Unmute Sports") || strings.Contains(page, story.Title) || strings.Contains(page, "new venue") {
		t.Fatal("interest shelf did not honor or display the mute")
	}
	for _, view := range []string{"unread", "all"} {
		list := entries(t, h.store, 2, view)
		if len(list) != 2 || list[0].ID != substring || list[1].ID != bodyOnly {
			t.Fatalf("%s muted the wrong stories: %v", view, list)
		}
		if list := entries(t, h.store, 3, view); len(list) != 4 {
			t.Fatalf("%s leaked the mute to another user: %v", view, list)
		}
	}
	results, _, err := h.store.Entries(t.Context(), 2, Filter{View: storySearchView, Query: "sports"})
	if err != nil || !slices.ContainsFunc(results, func(e Entry) bool { return e.ID == tagged }) {
		t.Fatalf("search could not find a muted publisher topic: %v %v", results, err)
	}
	if err := h.store.SetState(t.Context(), 2, tagged, "saved", true); err != nil {
		t.Fatal(err)
	}
	if list := entries(t, h.store, 2, "saved"); len(list) != 1 || list[0].ID != tagged {
		t.Fatalf("mute hid a saved story: %v", list)
	}
	if list := entries(t, h.store, 2, "skipped"); len(list) != 0 {
		t.Fatal("mute wrote skipped state")
	}
	if w := h.request(2, http.MethodGet, fmt.Sprintf("/story/%d", tagged), nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "High School Sports") {
		t.Fatal("mute blocked the direct story or publisher topics were absent")
	}
	if w := h.request(2, http.MethodPost, "/interests/unmute", url.Values{"topic": {"sports"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("could not unmute: %d", w.Code)
	}
	if list := entries(t, h.store, 2, "all"); len(list) != 4 || !slices.ContainsFunc(list, func(e Entry) bool { return e.ID == headline }) {
		t.Fatalf("unmute did not restore the stories: %v", list)
	}
}

func TestMutedTopicsKeepPrivateVersionsOutOfTheFilter(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now()
	feed := recommendationSource(t, s, 2, "shared-source", false)
	other := recommendationSource(t, s, 3, "another-source", false)
	visible := recommendationStory(t, s, feed.ID, 0, "New hours downtown", now)
	private := recommendationStory(t, s, other.ID, 0, "Sports section copy", now)
	if _, err := s.DB.Exec("INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", private, visible); err != nil {
		t.Fatal(err)
	}
	if err := s.muteTopic(t.Context(), 2, "sports", "sports"); err != nil {
		t.Fatal(err)
	}
	if list := entries(t, s, 2, "all"); len(list) != 1 || list[0].ID != visible {
		t.Fatalf("an invisible peer muted a visible story: %v", list)
	}
}

func TestMutedTopicLimitIsAtomic(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	var wg sync.WaitGroup
	for i := range maxSavedInterests + 10 {
		wg.Go(func() {
			phrase := fmt.Sprintf("topic %d", i)
			if err := s.muteTopic(t.Context(), 2, phrase, phrase); err != nil && !errors.Is(err, errMutedTopicLimit) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	topics, err := s.mutedTopicList(t.Context(), 2)
	if err != nil || len(topics) != maxSavedInterests {
		t.Fatalf("topic limit failed under concurrent writes: %d %v", len(topics), err)
	}
	if err := s.muteTopic(t.Context(), 2, topics[0].Phrase, topics[0].Phrase); err != nil {
		t.Fatalf("existing topic became invalid at capacity: %v", err)
	}
}

func TestTopicMutedMatches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, title string
		topics      []string
		link        string
		mutes       []string
		want        bool
	}{
		{"singular publisher label", "Young bowler lands lucrative deal", []string{"Cricket", "Sport"}, "https://example.org/news/2026-12-17/young-bowler-lands-deal/107509750", []string{"sports"}, true},
		{"plural mute, plural label", "Final moves indoors", []string{"High School Sports"}, "", []string{"sport"}, true},
		{"link section with no labels", "Shock exit but favourite survives", nil, "https://www.example.co.uk/sport/darts/articles/cw23jdx5r7npo?at_medium=RSS", []string{"sports"}, true},
		{"plural link section", "Champions retain the cup", nil, "https://example.org/sports/2026/12/16/champions-retain-the-cup", []string{"sport"}, true},
		{"hyphenated section", "Welsh teams not an option", nil, "https://example.org/sport/rugby-union/articles/c3zx", []string{"rugby union"}, true},
		{"headline wording", "The downtown sports report", nil, "", []string{"sports"}, true},
		{"different word sharing a prefix", "Sportswear maker hires locally", []string{"Life and style"}, "https://example.org/fashion/sportswear-maker", []string{"sports"}, false},
		{"long headline slug is not a section", "Council approves budget", nil, "https://example.org/news/budget-after-sports-row", []string{"sports"}, false},
		{"dated and numeric segments are not sections", "Council approves budget", nil, "https://example.org/2026/12/16/sport2/c9", []string{"sport"}, false},
		{"news is not new", "New ferry schedule announced", nil, "", []string{"news"}, false},
		{"news section still matches news", "Ferry schedule announced", nil, "https://example.org/news/local/ferry", []string{"news"}, true},
		{"unspaced script", "週末の野球の結果", nil, "", []string{"野球"}, true},
		{"phrase must stay whole", "Formula for growth", []string{"Business"}, "", []string{"formula 1"}, false},
		{"phrase in labels", "Team principal quits", []string{"Formula 1", "Motor Racing"}, "", []string{"formula 1"}, true},
		{"no mutes", "The downtown sports report", []string{"Sport"}, "https://example.org/sport/x", nil, false},
		{"malformed link", "Ferry schedule announced", nil, "http://[::1", []string{"sport"}, false},
		{"script link", "Ferry schedule announced", nil, "javascript:alert('sport')", []string{"sport"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := topicMuted(tc.title, tc.topics, tc.link, tc.mutes); got != tc.want {
				t.Fatalf("topicMuted = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestLinkSections(t *testing.T) {
	t.Parallel()
	for link, want := range map[string]string{
		"https://www.example.co.uk/sport/football/articles/c6ly?x=1":      "sport football articles",
		"https://example.org/us-news/2026/dec/16/story-slug-that-is-long": "us news dec",
		"https://example.org/": "",
		"":                     "",
		"not a url at all":     "",
		"https://example.org/%E3%83%8B%E3%83%A5%E3%83%BC%E3%82%B9/a": "ニュース a",
		"https://example.org/a1/b_2/c.html":                          "",
		"https://example.org/" + strings.Repeat("a/", 20):            "a a a a a a a a",
		"https://example.org/" + strings.Repeat("x", 41):             "",
	} {
		if got := linkSections(link); got != want {
			t.Errorf("linkSections(%q) = %q, want %q", link, got, want)
		}
	}
}

// Property: adding a mute, a publisher topic or a headline word never
// unmutes a story, and any input is handled without panicking.
func TestTopicMutedProperty(t *testing.T) {
	t.Parallel()
	check := func(title, extraWord, link, label, mute, extraMute string) bool {
		before := topicMuted(title, []string{label}, link, []string{mute})
		if !before {
			return true
		}
		return topicMuted(title, []string{label}, link, []string{mute, extraMute}) &&
			topicMuted(title, []string{label, extraWord}, link, []string{mute}) &&
			topicMuted(title+" "+extraWord, []string{label}, link, []string{mute})
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
	words := []string{"sport", "sports", "Sport", "SPORTS", "football", "news", "rugby union"}
	sections := func(i, j uint8) bool {
		mute := words[int(i)%len(words)]
		link := "https://example.org/" + strings.ToLower(strings.ReplaceAll(words[int(j)%len(words)], " ", "-")) + "/articles/c1"
		muted := topicMuted("Untitled", nil, link, []string{mute})
		same := stemmedWords(interestWords(mute)) == stemmedWords(interestWords(words[int(j)%len(words)]))
		return muted == same
	}
	if err := quick.Check(sections, &quick.Config{MaxCount: 300}); err != nil {
		t.Fatal(err)
	}
}

// Muting "sports" hides stories publishers file under a sport section or
// label "Sport" without saying so in the headline, and nothing else.
func TestMutedTopicsUseLinkSectionsAndSingularLabels(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "sport-and-news", false)
	now := time.Now().Unix()
	section := repeatStory("section", "Shock exit but the favourite survives", now)
	section.URL = "https://www.example.co.uk/sport/darts/articles/cw23jdx5r7npo"
	labeled := repeatStory("labeled", "Young bowler lands lucrative deal", now-10)
	labeled.Topics = []string{"Cricket", "Sport"}
	ordinary := repeatStory("ordinary", "Council approves library remodel", now-20)
	ordinary.URL = "https://www.example.co.uk/news/uk/articles/c1"
	applyRepeatStories(t, s, feed, section, labeled, ordinary)
	if err := s.muteTopic(t.Context(), 2, "sports", "sports"); err != nil {
		t.Fatal(err)
	}
	for _, view := range []string{"unread", "all"} {
		if list := entries(t, s, 2, view); len(list) != 1 || list[0].ID != repeatID(t, s, feed, ordinary.Key) {
			t.Fatalf("%s: muted the wrong stories: %v", view, list)
		}
	}
	results, _, err := s.Entries(t.Context(), 2, Filter{View: storySearchView, Query: "favourite"})
	if err != nil || len(results) != 1 {
		t.Fatalf("search should still find a muted story: %v %v", results, err)
	}
}
