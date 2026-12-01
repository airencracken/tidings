// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestReadingPositionAfterStoryActions(t *testing.T) {
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "reading-position", false)
	now := time.Now().Unix()
	applyRepeatStories(t, h.store, feed,
		repeatStory("top", "Museum opens its new wing", now),
		repeatStory("middle", "Library expands weekend hours", now-60),
		repeatStory("end", "Town repairs riverside trail", now-120))
	top := repeatID(t, h.store, feed, "top")
	middle := repeatID(t, h.store, feed, "middle")
	end := repeatID(t, h.store, feed, "end")
	shelf := fmt.Sprintf("/?feed=%d&view=unread", feed.ID)
	middleReturn := fmt.Sprintf("/?feed=%d&resume=%d%%2C%d%%2C%d&view=unread#reading-position", feed.ID, middle, end, top)
	story := fmt.Sprintf("/story/%d", middle) + "?" + url.Values{"return_to": {middleReturn}}.Encode()
	page := h.request(2, http.MethodGet, shelf, nil)
	if page.Code != http.StatusOK || strings.Count(page.Body.String(), `href="`+html.EscapeString(story)+`"`) < 2 ||
		!strings.Contains(page.Body.String(), `name="return_to" value="`+html.EscapeString(middleReturn)+`"`) {
		t.Fatal("shelf did not include the filtered return context in story links and forms")
	}
	detail := h.request(2, http.MethodGet, story, nil)
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), `class="breadcrumb" href="`+html.EscapeString(middleReturn)+`"`) {
		t.Fatal("story did not link back to its shelf")
	}
	request := func(id int64, field, value, target string) string {
		t.Helper()
		w := h.request(2, http.MethodPost, fmt.Sprintf("/story/%d/state", id),
			url.Values{"field": {field}, "value": {value}, "return_to": {target}})
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != target {
			t.Fatalf("story action %s returned %d to %q, want %q", field, w.Code, w.Header().Get("Location"), target)
		}
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		return h.request(2, http.MethodGet, u.RequestURI(), nil).Body.String()
	}
	assertTarget := func(body string, id int64, title string) {
		t.Helper()
		_, row, ok := strings.Cut(body, `<article id="reading-position"`)
		row, _, _ = strings.Cut(row, "</article>")
		if !ok || !strings.Contains(row, fmt.Sprintf(`/story/%d?`, id)) || !strings.Contains(row, title) ||
			strings.Count(body, `id="reading-position"`) != 1 {
			t.Fatalf("wrong resume row for %q", title)
		}
	}
	assertTarget(request(middle, "saved", "true", middleReturn), middle, "Library expands weekend hours")
	// Saving clears skip, so remove the saved flag before skipping.
	request(middle, "saved", "false", middleReturn)
	assertTarget(request(middle, "skipped", "true", middleReturn), end, "Town repairs riverside trail")
	endReturn := fmt.Sprintf("/?feed=%d&resume=%d%%2C%d&view=unread#reading-position", feed.ID, end, top)
	assertTarget(request(end, "read", "true", endReturn), top, "Museum opens its new wing")
	if w := h.request(3, http.MethodPost, fmt.Sprintf("/story/%d/state", top),
		url.Values{"field": {"skipped"}, "value": {"true"}, "return_to": {middleReturn}}); w.Code != http.StatusNotFound || w.Header().Get("Location") != "" {
		t.Fatal("return context bypassed story permissions")
	}
	empty := request(top, "skipped", "true", fmt.Sprintf("/?feed=%d&resume=%d#reading-position", feed.ID, top))
	if !strings.Contains(empty, `class="paper empty-state" id="reading-position"`) {
		t.Fatal("empty shelf lost the reading position landmark")
	}
}

func TestReadingPositionRejectsUnsafeReturn(t *testing.T) {
	for _, target := range []string{
		"https://evil.example/?resume=1#reading-position", "//evil.example/", "/%2f/evil.example",
		"/account?resume=1#reading-position", "/?resume=1#something", "/?resume=0#reading-position",
		"/?resume=1&resume=2#reading-position", "/?resume=1,2,3,4#reading-position",
		"/?resume=9223372036854775808#reading-position", "/?resume=%00#reading-position", "/?resume=%ZZ#reading-position",
	} {
		if got := storyReturn(url.Values{"return_to": {target}}); got != "/" {
			t.Errorf("accepted unsafe return %q as %q", target, got)
		}
	}
	if got := storyReturn(url.Values{"return_to": {"/?view=saved", "/?view=all"}}); got != "/" {
		t.Fatalf("accepted repeated return_to as %q", got)
	}
}

func FuzzReadingPositionRoundTrip(f *testing.F) {
	for _, n := range []int64{0, 1, 27, 9223372036854775807} {
		f.Add(n, "open source & software")
	}
	f.Fuzz(func(t *testing.T, id int64, query string) {
		if id < 1 || len(query) > 300 {
			return
		}
		shelf := &url.URL{Path: "/", RawQuery: url.Values{"view": {"all"}, "q": {query}}.Encode()}
		entries := []Entry{{ID: id}}
		target := readingReturns(shelf, entries)[id]
		parsed := readingList(target)
		if parsed == nil || parsed.Query().Get("q") != query || resumeStory(entries, resumeCandidates(parsed.Query())) != id {
			t.Fatalf("lost shelf position in %q", target)
		}
	})
}
