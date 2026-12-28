// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/comfylib/token"
)

func TestArticleBackoffGrowsOnlyWithRefusals(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	refused := &publisherError{Status: http.StatusForbidden}
	story := func(i int) string { return fmt.Sprintf("https://WWW.Example.org/%d", i) }
	b := newArticleBackoff()
	// Only the publisher turning Tidings away counts.
	for i, err := range []error{errArticleType, errArticleEmpty, errArticleParse, errArticleTooLarge, context.DeadlineExceeded, errors.New("reset"), &publisherError{Status: 404}, &publisherError{Status: 503}} {
		b.record(story(i), err, now)
	}
	if len(b.sites) != 0 {
		t.Fatalf("trouble with single pages was held against the site: %v", b.sites)
	}
	for range 5 {
		b.record(story(0), refused, now)
	}
	if b.waiting(story(1), now) {
		t.Error("one story opened again and again paused the whole site")
	}
	for i, want := range []time.Duration{10 * time.Minute, 30 * time.Minute, 90 * time.Minute, 270 * time.Minute, maxBackoff, maxBackoff} {
		b.record(story(i+1), refused, now)
		if !b.waiting("https://example.org/new", now.Add(want-time.Second)) || b.waiting(story(9), now.Add(want)) {
			t.Errorf("refusal %d: waits until %v, want %v", i+2, b.sites["example.org"].until.Sub(now), want)
		}
		if b.waiting("https://other.example.net/", now) {
			t.Error("one site's refusals paused another")
		}
	}
	b.record(story(20), nil, now)
	if b.waiting(story(1), now) {
		t.Error("a success did not end the pause")
	}
	b.record(story(1), errArticleBlocked, now)
	if b.waiting(story(1), now) {
		t.Error("a success did not start the count afresh")
	}
	b.record(story(1), &publisherError{Status: 503, Retry: now.Add(2 * time.Hour)}, now)
	if !b.waiting(story(2), now.Add(119*time.Minute)) || b.waiting(story(2), now.Add(2*time.Hour)) {
		t.Error("the site's own Retry-After was not kept")
	}
	for _, address := range []string{"", "://", "\x00", "mailto:a@example.org"} {
		b.record(address, refused, now)
		if b.waiting(address, now) {
			t.Errorf("%q is held back", address)
		}
	}
}

func TestArticleBackoffIsBounded(t *testing.T) {
	t.Parallel()
	b, now := newArticleBackoff(), time.Now()
	for i := range maxArticleSites + 50 {
		b.record(fmt.Sprintf("https://s%d.example.org/", i), &publisherError{Status: 429, Retry: now.Add(time.Duration(i+1) * time.Second)}, now)
	}
	if len(b.sites) != maxArticleSites || b.waiting("https://s0.example.org/", now) || !b.waiting(fmt.Sprintf("https://s%d.example.org/", maxArticleSites+49), now) {
		t.Errorf("%d sites remembered, or the wrong ones dropped", len(b.sites))
	}
}

// openFixture is a reader who fetches full stories on opening, with one feed
// whose stories live at the given addresses.
func openFixture(t *testing.T, addresses []string, answer func(*http.Request) (int, string)) (*harness, []string) {
	t.Helper()
	h := webHarness(t)
	f := recommendationSource(t, h.store, 2, "opened", false)
	var paths []string
	for i, address := range addresses {
		id := recommendationStory(t, h.store, f.ID, 0, fmt.Sprintf("Opened story %d", i), time.Now())
		if _, err := h.store.DB.Exec("UPDATE entries SET url=? WHERE id=?", address, id); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, fmt.Sprintf("/story/%d", id))
	}
	h.app.Fetcher = &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		status, kind := answer(r)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(fullArticleFixture())), Request: r}, nil
	})}}
	if w := h.request(2, "POST", "/account/auto-fetch", url.Values{"enabled": {"true"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	return h, paths
}

func TestOpeningStoriesBacksOffBySite(t *testing.T) {
	t.Parallel()
	asked := map[string]int{}
	h, paths := openFixture(t, []string{
		"https://pdf.example.org/a", "https://pdf.example.org/b", "https://pdf.example.org/c",
		"https://no.example.org/a", "https://no.example.org/b", "https://no.example.org/c", "https://yes.example.org/a",
	}, func(r *http.Request) (int, string) {
		asked[r.URL.String()]++
		switch {
		case r.URL.Host == "no.example.org":
			return http.StatusForbidden, "text/html"
		case r.URL.Host == "pdf.example.org" && r.URL.Path != "/c":
			return http.StatusOK, "application/pdf"
		}
		return http.StatusOK, "text/html"
	})
	for i, want := range []bool{false, false, true, false, false, false, true} {
		body := h.request(2, "GET", paths[i], nil).Body.String()
		paused := i == 5
		if strings.Contains(body, "data-auto-fetch ") == paused || strings.Contains(body, "/static/auto-fetch.js") == paused || strings.Contains(body, "giving it a rest") != paused {
			t.Errorf("story %d: paused should be %v", i, paused)
		}
		if other := h.request(1, "GET", paths[i], nil).Body.String(); strings.Contains(other, "data-auto-fetch") || strings.Contains(other, "giving it a rest") {
			t.Errorf("story %d: the setting reached another member", i)
		}
		h.request(2, "POST", paths[i]+"/read", nil)
		if got := strings.Contains(h.request(2, "GET", paths[i], nil).Body.String(), "This is the original article"); got != want {
			t.Errorf("story %d: full %v, want %v", i, got, want)
		}
	}
	if len(asked) != 6 || asked["https://no.example.org/c"] != 0 {
		t.Errorf("a resting site was asked anyway: %v", asked)
	}
	h.request(2, "POST", paths[5]+"/fetch", nil)
	if asked["https://no.example.org/c"] != 1 {
		t.Error("Get full story did not try a resting site")
	}
	if body := h.request(2, "GET", paths[6], nil).Body.String(); strings.Contains(body, "data-auto-fetch") || !strings.Contains(body, " data-full-story") {
		t.Error("a story with its full copy would be fetched again")
	}
	if shelf := h.request(2, "GET", "/", nil).Body.String(); strings.Contains(shelf, "/read\"") || strings.Contains(shelf, "/read?") {
		t.Error("the shelf still has its own way to fetch")
	}
}

func TestLeavingEarlyStillSavesTheFullStory(t *testing.T) {
	t.Parallel()
	ctx, leave := context.WithCancel(t.Context())
	h, paths := openFixture(t, []string{"https://slow.example.org/a"}, func(*http.Request) (int, string) {
		leave()
		time.Sleep(20 * time.Millisecond)
		return http.StatusOK, "text/html"
	})
	form := url.Values{"csrf": {token.SessionCSRF(h.tokens[2], "tidings:forms")}}
	r := httptest.NewRequestWithContext(ctx, "POST", paths[0]+"/read", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: h.app.cookieName(), Value: h.tokens[2]})
	h.app.ServeHTTP(httptest.NewRecorder(), r)
	if !strings.Contains(h.request(2, "GET", paths[0], nil).Body.String(), "This is the original article") {
		t.Error("leaving the page threw the full story away")
	}
}

func TestOpeningKeepsAFullerFeedCopy(t *testing.T) {
	t.Parallel()
	h, paths := openFixture(t, []string{"https://full.example.org/a"}, func(*http.Request) (int, string) { return http.StatusOK, "text/html" })
	words := strings.Repeat("The feed had every last word of it. ", 200)
	if _, err := h.store.DB.Exec("UPDATE entries SET body=?,body_html=?", words, "<p>"+words+"</p>"); err != nil {
		t.Fatal(err)
	}
	if w := h.request(2, "POST", paths[0]+"/read", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != paths[0] {
		t.Fatal(w.Code, w.Header())
	}
	if !strings.Contains(h.request(2, "GET", paths[0], nil).Body.String(), "every last word") {
		t.Error("a shorter page replaced the feed's whole story")
	}
	// Asking for the page by hand still gets it.
	h.request(2, "POST", paths[0]+"/fetch", nil)
	if !strings.Contains(h.request(2, "GET", paths[0], nil).Body.String(), "This is the original article") {
		t.Error("Get full story did not fetch the page")
	}
}
