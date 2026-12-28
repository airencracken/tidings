// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The week the tests ask about.
const (
	paperWeek  = "from=2026-12-20T08:00:00Z&until=2026-12-27T08:00:00Z"
	paperStart = int64(1797753600)
	paperEnd   = int64(1798358400)
)

func askShared(h *harness, raw, query string) *httptest.ResponseRecorder {
	return shelfRequest(h, http.MethodGet, "https://read.example/api/v1/shared?"+query, raw, "192.0.2.1:1234")
}

func decodeShared(t *testing.T, w *httptest.ResponseRecorder) sharedItems {
	t.Helper()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	var page sharedItems
	decoder := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&page); err != nil || page.Items == nil {
		t.Fatal(err, w.Body)
	}
	return page
}

func TestSharedAPIContract(t *testing.T) {
	t.Parallel()
	h, story, other := sharingFixture(t)
	raw := map[int64]string{1: forYouToken(t, h, 1), 2: forYouToken(t, h, 2), 3: forYouToken(t, h, 3)}
	if w := askShared(h, raw[2], paperWeek); w.Body.String() != "{\"items\":[],\"more\":false}\n" {
		t.Fatal("empty", w.Code, w.Body)
	}
	if _, err := h.store.DB.Exec("UPDATE entries SET body=? WHERE id=?", "It begins <b>here</b>.\n\n"+strings.Repeat("and goes on ", 80), story); err != nil {
		t.Fatal(err)
	}
	send := func(entry int64, to []int64, note string, at int64) {
		t.Helper()
		if err := h.store.shareStory(t.Context(), 2, entry, to, note, time.Unix(at, 0)); err != nil {
			t.Fatal(err)
		}
	}
	send(story, []int64{1, 3}, "For the\nweekend, if x < 3", paperStart)
	send(other, []int64{3}, strings.Repeat("long ", 100), paperEnd-1)

	// The sender reads one item naming both people.
	page := decodeShared(t, askShared(h, raw[2], paperWeek))
	if len(page.Items) != 2 || page.More || page.Items[0].Page != other {
		t.Fatalf("%+v", page)
	}
	got := page.Items[1]
	slices.Sort(got.To)
	if got.Kind != "story" || got.Page != story || got.From != "alice" || got.About != "A story worth passing along" || got.Text != "For the weekend, if x < 3" || len(got.To) != 2 ||
		!strings.HasPrefix(got.Excerpt, "It begins") || utf8.RuneCountInString(got.Excerpt) > sharedExcerpt || got.Group == "" || !got.At.Equal(time.Unix(paperStart, 0)) {
		t.Errorf("%+v", got)
	}
	// Each recipient reads what they were sent, and not who else was.
	for member, want := range map[int64]int{1: 1, 3: 2} {
		w := askShared(h, raw[member], paperWeek)
		if page := decodeShared(t, w); len(page.Items) != want || page.Items[want-1].Page != story || strings.Contains(w.Body.String(), `"to"`) {
			t.Errorf("member %d reads %s", member, w.Body)
		}
	}
	if page := decodeShared(t, askShared(h, raw[3], paperWeek+"&limit=1")); len(page.Items) != 1 || !page.More {
		t.Errorf("limit %+v", page)
	}
	if page := decodeShared(t, askShared(h, raw[3], paperWeek+"&limit=2")); len(page.Items) != 2 || page.More {
		t.Errorf("exact limit %+v", page)
	}
	if _, err := h.store.DB.Exec("UPDATE shared_stories SET sent=? WHERE entry_id=?", paperStart-1, story); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("UPDATE shared_stories SET sent=? WHERE entry_id=?", paperEnd, other); err != nil {
		t.Fatal(err)
	}
	if page := decodeShared(t, askShared(h, raw[3], paperWeek)); len(page.Items) != 0 {
		t.Errorf("another week's stories: %+v", page)
	}
	if w := askShared(h, raw[2], "from=2026-12-20"); w.Code != http.StatusBadRequest {
		t.Error("a bad request", w.Code)
	}
	if w := askShared(h, "", paperWeek); w.Code != http.StatusUnauthorized {
		t.Error("no token", w.Code)
	}
}

// What anybody opened, dismissed, read or saved stays theirs, and asking marks
// nothing.
func TestSharedAPIPrivacy(t *testing.T) {
	t.Parallel()
	h, story, other := sharingFixture(t)
	sender, recipient := forYouToken(t, h, 2), forYouToken(t, h, 3)
	for _, entry := range []int64{story, other} {
		if err := h.store.shareStory(t.Context(), 2, entry, []int64{3}, "", time.Unix(paperStart+entry, 0)); err != nil {
			t.Fatal(err)
		}
		// Saved, so the recipient could open it however it reached them.
		if err := h.store.SetState(t.Context(), 3, entry, "saved", true); err != nil {
			t.Fatal(err)
		}
	}
	before := askShared(h, sender, paperWeek).Body.String()
	askShared(h, recipient, paperWeek)
	if n := shareCount(t, h.store, "opened IS NOT NULL OR dismissed=1"); n != 0 {
		t.Fatal("asking marked a story", n)
	}
	if w := h.request(3, http.MethodGet, fmt.Sprintf("/story/%d?return_to=%%2Fshared", story), nil); w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	if err := h.store.dismissShare(t.Context(), 3, mustShareID(t, h.store, 3)); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetState(t.Context(), 2, story, "read", true); err != nil {
		t.Fatal(err)
	}
	if after := askShared(h, sender, paperWeek).Body.String(); after != before {
		t.Errorf("the sender can tell what was opened or dismissed: %s then %s", before, after)
	}
	if page := decodeShared(t, askShared(h, recipient, paperWeek)); len(page.Items) != 1 {
		t.Errorf("a dismissed story: %+v", page)
	}
	if page := decodeShared(t, askShared(h, forYouToken(t, h, 1), paperWeek)); len(page.Items) != 0 {
		t.Errorf("a story between two others: %+v", page)
	}
	// A sender who can no longer open a story does not see how it begins.
	if _, err := h.store.DB.Exec("DELETE FROM subscriptions WHERE user_id=2; DELETE FROM states WHERE user_id=2"); err != nil {
		t.Fatal(err)
	}
	if page := decodeShared(t, askShared(h, sender, paperWeek)); len(page.Items) != 0 {
		t.Errorf("stories the sender cannot open: %+v", page)
	}
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if page := decodeShared(t, askShared(h, recipient, paperWeek)); len(page.Items) != 0 {
		t.Errorf("a suspended sender: %+v", page)
	}
	if _, err := h.store.DB.Exec("UPDATE reading_tokens SET terms=1"); err != nil {
		t.Fatal(err)
	}
	if w := askShared(h, recipient, paperWeek); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"error":"approval_needed"`) {
		t.Error("an older token", w.Code, w.Body)
	}
	read, _ := TokenScopes.Lookup(ScopeRead)
	for _, words := range []string{"the stories you sent, to whom and with what note", "how a story you sent or were sent begins"} {
		if !strings.Contains(read.Description, words) {
			t.Errorf("the approval does not mention %q", words)
		}
	}
}

// The caller says when, exactly and within a week or so; anything else is
// refused rather than guessed at.
func TestSharedWindow(t *testing.T) {
	t.Parallel()
	const ends = "from=2026-12-20T08:00:00Z&until=2026-12-27T08:00:00Z"
	for query, limit := range map[string]int{ends: 20, ends + "&limit=1": 1, "limit=20&" + ends: 20,
		"from=2026-10-25T00:00:00%2B01:00&until=2026-11-01T00:00:00Z": 20, "from=2026-12-20T00:00:00Z&until=2026-12-28T00:00:00Z": 20} {
		if from, until, got, ok := sharedWindow(query); !ok || got != limit || !until.After(from) {
			t.Errorf("%s: %v %v %d %t", query, from, until, got, ok)
		}
	}
	for _, query := range []string{"", "from=2026-12-20T08:00:00Z", "until=2026-12-20T08:00:00Z", ends + "&from=2026-12-20T08:00:00Z", ends + "&until=2026-12-27T08:00:00Z",
		ends + "&limit=0", ends + "&limit=21", ends + "&limit=02", ends + "&limit=", ends + "&limit=1&limit=1", ends + "&user=2", ends + "&page=2", ends + "&%zz",
		"from=2026-12-20&until=2026-12-27", "from=1&until=2", "from=2026-12-27T08:00:00Z&until=2026-12-20T08:00:00Z", "from=2026-12-20T08:00:00Z&until=2026-12-20T08:00:00Z",
		"from=2026-12-20T00:00:00Z&until=2026-12-28T00:00:01Z", "from=1999-12-28T00:00:00Z&until=1999-12-31T00:00:00Z", "from=0001-01-01T00:00:00Z&until=9999-01-01T00:00:00Z"} {
		if _, _, _, ok := sharedWindow(query); ok {
			t.Errorf("%q was accepted", query)
		}
	}
}

func FuzzSharedWindow(f *testing.F) {
	f.Add("from=2026-12-20T08:00:00Z&until=2026-12-27T08:00:00Z&limit=3")
	f.Add("from=0000-01-01T00:00:00Z&until=9999-12-31T23:59:59-23:59")
	f.Fuzz(func(t *testing.T, query string) {
		from, until, limit, ok := sharedWindow(query)
		if ok && (!until.After(from) || until.Sub(from) > sharedSpan || limit < 1 || limit > sharedMax || from.Year() < 2000) {
			t.Fatal(query, from, until, limit)
		}
	})
}
