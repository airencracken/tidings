// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/tidings/internal/topics"
)

const (
	matchTitle = "Late goal sends the visitors into the cup final"
	matchBody  = "The striker scored in stoppage time as the league leaders beat their rivals at home."
	breadTitle = "A better sourdough loaf"
	breadBody  = "Mix the flour, salt and butter, then bake the bread in a hot oven."
)

func topicStory(key, title, body string) Entry {
	e := repeatStory(key, title, time.Now().Add(-time.Hour).Unix())
	e.Body = body
	return e
}

// topicWorld gives alice a source with a match report and a recipe.
func topicWorld(t *testing.T) (h *harness, feed Feed, match, bread int64) {
	t.Helper()
	h = webHarness(t)
	feed = testSource(t, h.store, 2, "mixed", false)
	applyRepeatStories(t, h.store, feed, topicStory("match", matchTitle, matchBody), topicStory("bread", breadTitle, breadBody))
	return h, feed, repeatID(t, h.store, feed, "match"), repeatID(t, h.store, feed, "bread")
}

func guessed(t *testing.T, s *Store, id int64) (likely, sure []string) {
	t.Helper()
	var a, b string
	if err := s.DB.QueryRow(`SELECT coalesce(max(labels),'[]'),coalesce(max(sure),'[]') FROM guessed_topics WHERE entry_id=?`, id).Scan(&a, &b); err != nil {
		t.Fatal(err)
	}
	return decodeTopics(a), decodeTopics(b)
}

func topicEntry(t *testing.T, s *Store, uid, id int64) Entry {
	t.Helper()
	e, err := s.Entry(t.Context(), uid, id)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestFetchGuessesTopics(t *testing.T) {
	t.Parallel()
	h, feed, match, _ := topicWorld(t)
	if e := topicEntry(t, h.store, 2, match); !slices.Contains(e.Topics, "Sports") || e.TopicsBy != "guess" {
		t.Fatalf("%q by %q", e.Topics, e.TopicsBy)
	}
	// An edited story is judged again.
	applyRepeatStories(t, h.store, feed, topicStory("match", breadTitle, breadBody))
	if likely, _ := guessed(t, h.store, match); !slices.Contains(likely, "Food & Drink") || slices.Contains(likely, "Sports") {
		t.Errorf("after an edit: %q", likely)
	}
	// The publisher's own topics end the guess, and it returns without them.
	given := topicStory("match", matchTitle, matchBody)
	given.Topics = []string{"Knitting"}
	applyRepeatStories(t, h.store, feed, given)
	if e := topicEntry(t, h.store, 2, match); !slices.Equal(e.Topics, given.Topics) || e.TopicsBy != "" {
		t.Errorf("%q by %q", e.Topics, e.TopicsBy)
	}
	if likely, _ := guessed(t, h.store, match); len(likely) != 0 {
		t.Errorf("the guess stayed: %q", likely)
	}
	given.Topics = nil
	applyRepeatStories(t, h.store, feed, given)
	if e := topicEntry(t, h.store, 2, match); !slices.Contains(e.Topics, "Sports") || e.TopicsBy != "guess" {
		t.Errorf("%q by %q", e.Topics, e.TopicsBy)
	}
}

func TestFailedGuessChangesNothing(t *testing.T) {
	t.Parallel()
	h, feed, match, _ := topicWorld(t)
	tasteExec(t, h.store, `CREATE TRIGGER refuse BEFORE UPDATE ON guessed_topics BEGIN SELECT RAISE(ABORT,'no'); END`)
	if err := h.store.ApplyFetch(t.Context(), feed, FetchResult{Feed: ParsedFeed{Title: feed.Title, Entries: []Entry{topicStory("match", breadTitle, breadBody)}}}); err == nil {
		t.Fatal("no error")
	}
	if e := topicEntry(t, h.store, 2, match); e.Title != matchTitle || !slices.Contains(e.Topics, "Sports") {
		t.Errorf("%q %q", e.Title, e.Topics)
	}
}

func TestOldStoriesGetTopics(t *testing.T) {
	t.Parallel()
	h, feed, match, bread := topicWorld(t)
	given := topicStory("given", matchTitle, matchBody)
	given.Topics = []string{"Knitting"}
	applyRepeatStories(t, h.store, feed, given)
	tasteExec(t, h.store, `DELETE FROM guessed_topics WHERE entry_id=?`, match)
	tasteExec(t, h.store, `UPDATE guessed_topics SET labels='["Math"]',sure='[]',net=99 WHERE entry_id=?`, bread)
	if n, err := h.store.guessTopicBatch(t.Context()); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if n, err := h.store.guessTopicBatch(t.Context()); err != nil || n != 0 {
		t.Fatalf("read again: %d %v", n, err)
	}
	for id, want := range map[int64]string{match: "Sports", bread: "Food & Drink"} {
		if likely, _ := guessed(t, h.store, id); !slices.Contains(likely, want) {
			t.Errorf("%q, not %s", likely, want)
		}
	}
	if likely, _ := guessed(t, h.store, repeatID(t, h.store, feed, "given")); len(likely) != 0 {
		t.Errorf("guessed over the publisher: %q", likely)
	}
	// More than one batch, and a failure keeps none of its batch.
	tasteExec(t, h.store, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO entries(feed_id,key,title,url,body,published) SELECT ?,'old-'||i,?,'https://example.org/old/'||i,?,1 FROM n`, oldTopicBatch+20, feed.ID, matchTitle, matchBody)
	tasteExec(t, h.store, `CREATE TRIGGER refuse BEFORE INSERT ON guessed_topics WHEN NEW.entry_id=(SELECT max(id)-3 FROM entries) BEGIN SELECT RAISE(ABORT,'no'); END`)
	var before, after int
	count := `SELECT count(*) FROM guessed_topics`
	if err := h.store.DB.QueryRow(count).Scan(&before); err != nil {
		t.Fatal(err)
	}
	h.app.guessOldTopics(t.Context())
	if err := h.store.DB.QueryRow(count).Scan(&after); err != nil || after != before {
		t.Errorf("half a batch was kept: %d to %d %v", before, after, err)
	}
	tasteExec(t, h.store, `DROP TRIGGER refuse`)
	h.app.guessOldTopics(t.Context())
	if err := h.store.DB.QueryRow(count).Scan(&after); err != nil || after != before+oldTopicBatch+20 {
		t.Errorf("%d to %d %v", before, after, err)
	}
}

// A likely topic is shown and searched, but only a sure one hides a story.
func TestMutingNeedsASureGuess(t *testing.T) {
	t.Parallel()
	h, _, match, _ := topicWorld(t)
	if err := h.store.muteTopic(t.Context(), 2, interestWords("Gardening"), "Gardening"); err != nil {
		t.Fatal(err)
	}
	shown := func() bool { return strings.Contains(shelfTitles(t, h, 2, "/"), matchTitle) }
	tasteExec(t, h.store, `UPDATE guessed_topics SET labels='["Gardening"]',sure='[]' WHERE entry_id=?`, match)
	if !shown() {
		t.Error("an unsure guess hid a story")
	}
	if !strings.Contains(shelfTitles(t, h, 2, "/?view=search&q=gardening"), matchTitle) {
		t.Error("search does not know the guess")
	}
	tasteExec(t, h.store, `UPDATE guessed_topics SET sure='["Gardening"]' WHERE entry_id=?`, match)
	if shown() {
		t.Error("a sure guess did not hide the story")
	}
	// The member's word beats a sure guess, for them only.
	if err := h.store.saveTopicFix(t.Context(), 3, match, nil, time.Now()); err == nil {
		t.Error("corrected a story that member cannot read")
	}
	if err := h.store.saveTopicFix(t.Context(), 2, match, []string{"Sports"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !shown() {
		t.Error("a corrected story is still hidden")
	}
	if strings.Contains(shelfTitles(t, h, 2, "/?view=search&q=gardening"), matchTitle) {
		t.Error("search still uses the guess")
	}
}

func TestTopicFixesArePrivate(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := testSource(t, h.store, 2, "shared", false)
	if err := h.store.Subscribe(t.Context(), 3, []Feed{{URL: feed.URL, Title: feed.Title}}, false); err != nil {
		t.Fatal(err)
	}
	applyRepeatStories(t, h.store, feed, topicStory("match", matchTitle, matchBody))
	id := repeatID(t, h.store, feed, "match")
	path := fmt.Sprintf("/story/%d", id)
	if page := shelfTitles(t, h, 2, path); !strings.Contains(page, "Tidings’ guess") || !strings.Contains(page, `value="Sports" checked`) || strings.Contains(page, `value="Math" checked`) || strings.Count(page, `name="topic"`) != len(topics.Names) {
		t.Error("the story page lacks the guess or the choices")
	}
	w := h.request(2, http.MethodPost, path+"/topics", url.Values{"topic": {"Math", "Food & Drink"}, "return_to": {"https://evil.example/story/1"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != path+"#topics" {
		t.Fatal(w.Code, w.Header())
	}
	if page := shelfTitles(t, h, 2, path); !strings.Contains(page, "Topics: Math, Food &amp; Drink <small>(your choice)</small>") {
		t.Error("the choice is not shown")
	}
	if e := topicEntry(t, h.store, 3, id); slices.Contains(e.Topics, "Math") || e.TopicsBy != "guess" {
		t.Errorf("bob sees %q by %q", e.Topics, e.TopicsBy)
	}
	if page := shelfTitles(t, h, 3, "/names/review"); strings.Contains(page, matchTitle) {
		t.Error("bob sees alice's correction")
	}
	page := shelfTitles(t, h, 2, "/names/review")
	if !strings.Contains(page, matchTitle) || !strings.Contains(page, "Download 1 correction<") {
		t.Error("the review page lacks the correction")
	}
	w = h.request(2, http.MethodGet, "/topics/fixes.jsonl", nil)
	var row map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &row); err != nil || len(row) != 3 || row["title"] != matchTitle || row["body"] != matchBody || fmt.Sprint(row["topics"]) != "[Math Food & Drink]" ||
		w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("Content-Type") != "application/x-ndjson; charset=utf-8" {
		t.Errorf("%v %s %v", err, w.Body, w.Header())
	}
	if w := h.request(3, http.MethodGet, "/topics/fixes.jsonl", nil); w.Body.Len() != 0 {
		t.Errorf("bob downloads %s", w.Body)
	}
	fixes, err := h.store.topicFixes(t.Context(), 2)
	if err != nil || len(fixes) != 1 {
		t.Fatal(fixes, err)
	}
	remove := fmt.Sprintf("/topics/fixes/%d/remove", fixes[0].ID)
	if w := h.request(3, http.MethodPost, remove, url.Values{}); w.Code != http.StatusNotFound {
		t.Errorf("bob removed it: %d", w.Code)
	}
	// None is an answer too, and the same story has one correction.
	if w := h.request(2, http.MethodPost, path+"/topics", url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if e := topicEntry(t, h.store, 2, id); len(e.Topics) != 0 || e.TopicsBy != "you" {
		t.Errorf("%q by %q", e.Topics, e.TopicsBy)
	}
	if again, err := h.store.topicFixes(t.Context(), 2); err != nil || len(again) != 1 {
		t.Fatal(again, err)
	}
	// A correction outlives its story.
	tasteExec(t, h.store, "DELETE FROM entries WHERE id=?", id)
	if again, err := h.store.topicFixes(t.Context(), 2); err != nil || len(again) != 1 || again[0].Entry != 0 {
		t.Fatal(again, err)
	}
	if w := h.request(2, http.MethodPost, remove, url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if again, err := h.store.topicFixes(t.Context(), 2); err != nil || len(again) != 0 {
		t.Fatal(again, err)
	}
}

func TestTopicFixRejects(t *testing.T) {
	t.Parallel()
	h, feed, match, _ := topicWorld(t)
	path := fmt.Sprintf("/story/%d/topics", match)
	for name, chosen := range map[string][]string{"unknown": {"Nonsense"}, "markup": {"<script>"}, "twice": {"Math", "Math"}, "four": {"Math", "AI", "Space", "Music"}, "empty": {""}, "other case": {"math"}} {
		if w := h.request(2, http.MethodPost, path, url.Values{"topic": chosen}); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	for _, bad := range []string{"/story/0/topics", "/story/x/topics", "/story/999999/topics", "/topics/fixes/x/remove", "/topics/fixes/999/remove"} {
		if w := h.request(2, http.MethodPost, bad, url.Values{"topic": {"Math"}}); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	given := topicStory("match", matchTitle, matchBody)
	given.Topics = []string{"Knitting"}
	applyRepeatStories(t, h.store, feed, given)
	if w := h.request(2, http.MethodPost, path, url.Values{"topic": {"Math"}}); w.Code != http.StatusBadRequest {
		t.Errorf("the publisher's topics were replaced: %d", w.Code)
	}
	if fixes, err := h.store.topicFixes(t.Context(), 2); err != nil || len(fixes) != 0 {
		t.Error(fixes, err)
	}
	tasteExec(t, h.store, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO topic_fixes(user_id,labels,title,opening,created) SELECT 2,'[]','x','',1 FROM n`, maxTopicFixes)
	if err := h.store.saveTopicFix(t.Context(), 2, repeatID(t, h.store, feed, "bread"), nil, time.Now()); err != errTopicFixLimit {
		t.Error(err)
	}
}

func TestTopicSchema(t *testing.T) {
	t.Parallel()
	h, _, match, _ := topicWorld(t)
	for _, labels := range []string{"null", `"AI"`, "[oops]", `["a","b","c","d"]`, ""} {
		if _, err := h.store.DB.Exec(`UPDATE guessed_topics SET labels=? WHERE entry_id=?`, labels, match); err == nil {
			t.Errorf("guess %q was kept", labels)
		}
		if _, err := h.store.DB.Exec(`INSERT INTO topic_fixes(user_id,entry_id,labels,title,opening,created) VALUES(2,?,?,'','',1)`, match, labels); err == nil {
			t.Errorf("correction %q was kept", labels)
		}
	}
	if _, err := h.store.DB.Exec(`UPDATE guessed_topics SET labels='[]',sure='["AI"]' WHERE entry_id=?`, match); err == nil {
		t.Error("sure of a topic that is not likely")
	}
	tasteExec(t, h.store, "DELETE FROM users WHERE id=2")
	var left int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM topic_fixes").Scan(&left); err != nil || left != 0 {
		t.Error(left, err)
	}
}
