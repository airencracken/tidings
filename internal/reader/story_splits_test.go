// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// stackWorld gives members 2 and 3 one stack of three stories, newest first,
// from sources they both follow.
func stackWorld(t *testing.T) (*harness, []int64) {
	t.Helper()
	h := webHarness(t)
	var ids []int64
	for i, title := range []string{"harbor bridge closes", "bridge at harbor shut", "bridge club meets"} {
		f := testSource(t, h.store, 2, fmt.Sprintf("stack-%d", i), false)
		if err := h.store.Subscribe(t.Context(), 3, []Feed{f}, false); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, nameStory(t, h.store, f.ID, title, "Opening of "+title, time.Now().Add(-time.Duration(i+1)*time.Minute)))
	}
	tasteExec(t, h.store, "DELETE FROM story_variants")
	// The oldest story is the one the others were matched with.
	tasteExec(t, h.store, "INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?),(?,?)", ids[0], ids[2], ids[1], ids[2])
	return h, ids
}

// stack is how many others the shelf shows with a story, or -1 without a card.
func stack(t *testing.T, s *Store, uid, id int64, view string) int {
	t.Helper()
	list, _, err := s.Entries(t.Context(), uid, Filter{View: view})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.ID == id {
			return len(e.OtherVersions)
		}
	}
	return -1
}

func separate(id int64, answer string) url.Values {
	return url.Values{"entry": {fmt.Sprint(id)}, "answer": {answer}, "return_to": {"/?view=all"}}
}

func TestSeparateAStory(t *testing.T) {
	t.Parallel()
	h, ids := stackWorld(t)
	if got := stack(t, h.store, 2, ids[0], "unread"); got != 2 {
		t.Fatalf("the stack has %d others", got)
	}
	page := shelfTitles(t, h, 2, "/?view=all")
	if !strings.Contains(page, "Not the same story?") || !strings.Contains(page, "Which one does not belong?") || !strings.Contains(page, fmt.Sprintf(`<option value="%d">harbor bridge closes`, ids[0])) {
		t.Error("the stack cannot be corrected")
	}
	// Reading the stack marks all of it. Taking one out brings it back.
	if err := h.store.markPage(t.Context(), 2, ids[:1], true); err != nil {
		t.Fatal(err)
	}
	if got := stack(t, h.store, 2, ids[2], "unread"); got != -1 {
		t.Fatal("the stack is still unread")
	}
	if w := h.request(2, http.MethodPost, "/stories/separate", separate(ids[2], "unrelated")); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/?view=all" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	if got := stack(t, h.store, 2, ids[2], "unread"); got != 0 {
		t.Errorf("the separated story: %d", got)
	}
	if got := stack(t, h.store, 2, ids[0], "all"); got != 1 {
		t.Errorf("the rest of the stack: %d", got)
	}
	// With two left there is nothing to choose between.
	if page := shelfTitles(t, h, 2, "/?view=all"); strings.Contains(page, "Which one does not belong?") || !strings.Contains(page, fmt.Sprintf(`name="entry" value="%d"`, ids[1])) {
		t.Error("a pair asks which one")
	}
	if got := stack(t, h.store, 3, ids[0], "all"); got != 2 {
		t.Errorf("another member's stack changed: %d", got)
	}
	// Taking out the same one again finds no stack.
	if w := h.request(2, http.MethodPost, "/stories/separate", separate(ids[2], "related")); w.Code != http.StatusNotFound {
		t.Errorf("again: %d", w.Code)
	}
	review := shelfTitles(t, h, 2, "/names/review")
	if !strings.Contains(review, "Unrelated to bridge at harbor shut") && !strings.Contains(review, "Unrelated to harbor bridge closes") {
		t.Error("the answer is not listed")
	}
	splits, err := h.store.storySplits(t.Context(), 2)
	if err != nil || len(splits) != 1 {
		t.Fatal(splits, err)
	}
	back := fmt.Sprintf("/stories/separated/%d/remove", splits[0].ID)
	if w := h.request(3, http.MethodPost, back, nil); w.Code != http.StatusNotFound {
		t.Errorf("another member puts it back: %d", w.Code)
	}
	if w := h.request(2, http.MethodPost, back, nil); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if got := stack(t, h.store, 2, ids[0], "all"); got != 2 {
		t.Errorf("put back: %d", got)
	}
}

// What happens to one side no longer reaches the other.
func TestSeparatedStoriesKeepTheirOwnState(t *testing.T) {
	t.Parallel()
	for _, out := range []int{0, 2} {
		h, ids := stackWorld(t)
		s := h.store
		if err := s.splitStory(t.Context(), 2, ids[out], "related", time.Now()); err != nil {
			t.Fatal(err)
		}
		rest := slices.Delete(slices.Clone(ids), out, out+1)
		read := func(id int64) (n int) {
			if err := s.DB.QueryRow("SELECT coalesce((SELECT read FROM states WHERE user_id=2 AND entry_id=?),0)", id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if err := s.markPage(t.Context(), 2, ids[out:out+1], true); err != nil {
			t.Fatal(err)
		}
		if read(ids[out]) != 1 || read(rest[0]) != 0 || read(rest[1]) != 0 {
			t.Errorf("%d: reading the separated story read the stack", out)
		}
		if err := s.SetState(t.Context(), 2, ids[out], "read", false); err != nil {
			t.Fatal(err)
		}
		if err := s.markPage(t.Context(), 2, rest[:1], true); err != nil {
			t.Fatal(err)
		}
		if read(ids[out]) != 0 || read(rest[1]) != 1 {
			t.Errorf("%d: reading the stack read the separated story", out)
		}
		if got := stack(t, s, 2, ids[out], "unread"); got != 0 {
			t.Errorf("%d: the separated story left the shelf: %d", out, got)
		}
		if err := s.markPage(t.Context(), 2, ids[out:out+1], true); err != nil {
			t.Fatal(err)
		}
		if err := s.SetState(t.Context(), 2, ids[out], "read", false); err != nil {
			t.Fatal(err)
		}
		if read(rest[0]) != 1 || read(ids[out]) != 0 {
			t.Errorf("%d: marking it unread reached the stack", out)
		}
		if err := s.SetState(t.Context(), 2, ids[out], "read", true); err != nil {
			t.Fatal(err)
		}
		if err := s.SetState(t.Context(), 2, rest[0], "read", false); err != nil {
			t.Fatal(err)
		}
		if read(ids[out]) != 1 || read(rest[1]) != 0 {
			t.Errorf("%d: marking the stack unread reached the separated story", out)
		}
		if err := s.SetState(t.Context(), 2, ids[out], "skipped", true); err != nil {
			t.Fatal(err)
		}
		if got := stack(t, s, 2, rest[0], "all"); got != 1 {
			t.Errorf("%d: skipping it hid the stack: %d", out, got)
		}
	}
}

func TestSeparatedStoriesElsewhere(t *testing.T) {
	t.Parallel()
	h, ids := stackWorld(t)
	s := h.store
	if err := s.splitStory(t.Context(), 2, ids[2], "unrelated", time.Now()); err != nil {
		t.Fatal(err)
	}
	// Following the stack leaves the separated story out, and the other way.
	follow, err := s.followStory(t.Context(), 2, ids[0], time.Now())
	if err != nil {
		t.Fatal(err)
	}
	articles, err := s.followedArticles(t.Context(), 2, follow)
	if err != nil || len(articles) != 2 || slices.ContainsFunc(articles, func(a followedArticle) bool { return a.ID == ids[2] }) {
		t.Errorf("followed %v, %v", articles, err)
	}
	if other, err := s.followStory(t.Context(), 2, ids[2], time.Now()); err != nil || other == follow {
		t.Errorf("the separated story shares the follow: %d, %v", other, err)
	}
	// A muted topic on one no longer hides the other.
	tasteExec(t, s, "INSERT INTO story_topics(entry_id,labels) VALUES(?,'[\"Bridge club\"]')", ids[2])
	tasteExec(t, s, "INSERT INTO muted_topics(user_id,topic,phrase) VALUES(2,'bridge club','bridge club'),(3,'bridge club','bridge club')")
	if got := stack(t, s, 2, ids[0], "all"); got != 1 {
		t.Errorf("a muted topic reached across: %d", got)
	}
	if got := stack(t, s, 3, ids[0], "all"); got != -1 {
		t.Errorf("a muted topic no longer hides a stack: %d", got)
	}
	groups := map[int64]int64{}
	rows, err := s.DB.Query("SELECT e.id," + storyGroupFor("2") + " FROM entries e LEFT JOIN story_variants v ON v.entry_id=e.id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, group int64
		if err := rows.Scan(&id, &group); err != nil {
			t.Fatal(err)
		}
		groups[id] = group
	}
	if groups[ids[2]] != -ids[2] || groups[ids[0]] != ids[2] || groups[ids[1]] != ids[2] {
		t.Errorf("groups %v", groups)
	}
}

func TestSeparateFromTheStoryPage(t *testing.T) {
	t.Parallel()
	h, ids := stackWorld(t)
	path := fmt.Sprintf("/story/%d", ids[0])
	// Opening one after the stack was read still shows the others.
	if err := h.store.markPage(t.Context(), 2, ids[:1], true); err != nil {
		t.Fatal(err)
	}
	page := shelfTitles(t, h, 2, path)
	if !strings.Contains(page, "Other coverage") || !strings.Contains(page, fmt.Sprintf(`href="/story/%d"`, ids[1])) || !strings.Contains(page, fmt.Sprintf(`<option value="%d">harbor bridge closes`, ids[0])) ||
		strings.Index(page, "bridge at harbor shut</a>") > strings.Index(page, "bridge club meets</a>") {
		t.Fatal("the story does not list its stack")
	}
	form := separate(ids[2], "unrelated")
	form.Set("return_to", path)
	if w := h.request(2, http.MethodPost, "/stories/separate", form); w.Code != http.StatusSeeOther || w.Header().Get("Location") != path {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	if page := shelfTitles(t, h, 2, path); strings.Contains(page, "bridge club meets</a>") || !strings.Contains(page, "bridge at harbor shut</a>") {
		t.Error("the page still shows the separated story")
	}
	if page := shelfTitles(t, h, 2, fmt.Sprintf("/story/%d", ids[2])); strings.Contains(page, "Other coverage") {
		t.Error("the separated story still has a stack")
	}
	// Coverage from sources a member does not follow stays out.
	tasteExec(t, h.store, "DELETE FROM subscriptions WHERE user_id=3 AND feed_id=(SELECT feed_id FROM entries WHERE id=?)", ids[1])
	if page := shelfTitles(t, h, 3, path); strings.Contains(page, "bridge at harbor shut") || !strings.Contains(page, "bridge club meets</a>") {
		t.Error("the page shows another member's sources")
	}
}

func TestSeparateRefusals(t *testing.T) {
	t.Parallel()
	h, ids := stackWorld(t)
	for _, form := range []url.Values{nil, separate(ids[0], ""), separate(ids[0], "same"), separate(0, "related"), {"entry": {"x"}, "answer": {"related"}},
		{"entry": {fmt.Sprint(ids[0]), fmt.Sprint(ids[1])}, "answer": {"related"}}, {"entry": {fmt.Sprint(ids[0])}, "answer": {"related", "unrelated"}}} {
		if w := h.request(2, http.MethodPost, "/stories/separate", form); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", form, w.Code)
		}
	}
	if w := h.request(2, http.MethodPost, "/stories/separate", separate(9999, "related")); w.Code != http.StatusNotFound {
		t.Errorf("a missing story: %d", w.Code)
	}
	form := separate(ids[0], "related")
	form.Set("return_to", "https://evil.example/")
	if w := h.request(2, http.MethodPost, "/stories/separate", form); w.Header().Get("Location") != "/" {
		t.Errorf("leads to %q", w.Header().Get("Location"))
	}
	// Someone who cannot read the stories learns nothing about them.
	tasteExec(t, h.store, "DELETE FROM subscriptions WHERE user_id=3")
	if w := h.request(3, http.MethodPost, "/stories/separate", separate(ids[1], "related")); w.Code != http.StatusNotFound {
		t.Errorf("another member's sources: %d", w.Code)
	}
	if w := h.request(2, http.MethodPost, "/stories/separated/x/remove", nil); w.Code != http.StatusNotFound {
		t.Errorf("a bad address: %d", w.Code)
	}
}

func TestDownloadSeparatedStories(t *testing.T) {
	t.Parallel()
	h, ids := stackWorld(t)
	for i, answer := range []string{"related", "unrelated"} {
		if err := h.store.splitStory(t.Context(), 2, ids[i], answer, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	w := h.request(2, http.MethodGet, "/stories/separated.jsonl", nil)
	lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n")
	var row map[string]string
	if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"title": "harbor bridge closes", "body": "Opening of harbor bridge closes", "with_title": "bridge club meets", "with_body": "Opening of bridge club meets", "answer": "related"}
	if len(lines) != 2 || len(row) != len(want) || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Errorf("%d lines, %v", len(lines), row)
	}
	for k, v := range want {
		if row[k] != v {
			t.Errorf("%s: %q, want %q", k, row[k], v)
		}
	}
	if w := h.request(3, http.MethodGet, "/stories/separated.jsonl", nil); w.Body.Len() != 0 {
		t.Error("another member's answers")
	}
	// The answers outlive the stories.
	tasteExec(t, h.store, "DELETE FROM story_variants")
	tasteExec(t, h.store, "DELETE FROM entries WHERE id=?", ids[0])
	if splits, err := h.store.storySplits(t.Context(), 2); err != nil || len(splits) != 2 || splits[1].Entry != 0 || splits[1].Title == "" {
		t.Errorf("%+v, %v", splits, err)
	}
}

func TestStorySplitLimitAndAtomicity(t *testing.T) {
	t.Parallel()
	h, ids := stackWorld(t)
	s := h.store
	tasteExec(t, s, "INSERT INTO states(user_id,entry_id,read) VALUES(2,?,1)", ids[0])
	tasteExec(t, s, "CREATE TRIGGER stop_unread BEFORE UPDATE ON states BEGIN SELECT raise(ABORT,'stop'); END")
	if err := s.splitStory(t.Context(), 2, ids[0], "related", time.Now()); err == nil {
		t.Fatal("no failure")
	}
	if splits, _ := s.storySplits(t.Context(), 2); len(splits) != 0 {
		t.Error("half a change was kept")
	}
	tasteExec(t, s, "DROP TRIGGER stop_unread")
	tasteExec(t, s, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO story_splits(user_id,answer,title,opening,other_title,other_opening,created) SELECT 2,1,'','','','',1 FROM n`, maxStorySplits)
	if err := s.splitStory(t.Context(), 2, ids[0], "related", time.Now()); !errors.Is(err, errStorySplitLimit) {
		t.Errorf("over the limit: %v", err)
	}
	if err := s.splitStory(t.Context(), 3, ids[0], "related", time.Now()); err != nil {
		t.Errorf("another member: %v", err)
	}
}

func TestStorySplitSchema(t *testing.T) {
	t.Parallel()
	h, ids := stackWorld(t)
	add := func(user, entry int64, answer int, title string) error {
		_, err := h.store.DB.Exec(`INSERT INTO story_splits(user_id,entry_id,answer,title,opening,other_title,other_opening,created) VALUES(?,?,?,?,'','','',1)`, user, entry, answer, title)
		return err
	}
	for name, err := range map[string]error{"answer 0": add(2, ids[0], 0, ""), "answer 3": add(2, ids[0], 3, ""), "no member": add(99, ids[0], 1, ""), "no story": add(2, 9999, 1, ""), "long title": add(2, ids[0], 1, strings.Repeat("a", 2001))} {
		if err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if err := add(2, ids[0], 1, ""); err != nil {
		t.Fatal(err)
	}
	if add(2, ids[0], 2, "") == nil {
		t.Error("one story has two answers")
	}
	tasteExec(t, h.store, "DELETE FROM users WHERE id=2")
	var left int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM story_splits").Scan(&left); err != nil || left != 0 {
		t.Errorf("%d answers outlive their member, %v", left, err)
	}
}
