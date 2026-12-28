// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/quick"
	"time"

	"github.com/airencracken/comfylib/autobackup"
	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/token"
)

const pageURL = "https://garden.example.org/pruning"

func pageFixture(title, words string) string {
	return `<html><head><title>` + title + `</title><meta property="og:image" content="https://garden.example.org/pear.jpg"></head><body><article><h1>` + title + `</h1><p>` +
		strings.Repeat(words+" and a few plain words about pruning old pear trees in winter. ", 20) + `</p></article></body></html>`
}

// pageHarness serves every fetch from answer and counts them by address.
func pageHarness(t *testing.T, answer func(*http.Request) (int, http.Header, string)) (*harness, map[string]int) {
	t.Helper()
	h := webHarness(t)
	asked := map[string]int{}
	var mu sync.Mutex
	f := NewFetcher()
	f.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		asked[r.URL.String()]++
		mu.Unlock()
		status, header, body := answer(r)
		if status == 0 {
			return nil, errors.New("no route to host")
		}
		if header == nil {
			header = http.Header{"Content-Type": {"text/html; charset=utf-8"}}
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	h.app.Fetcher = f
	return h, asked
}

func gardenHarness(t *testing.T) (*harness, map[string]int) {
	t.Helper()
	return pageHarness(t, func(*http.Request) (int, http.Header, string) {
		return http.StatusOK, nil, pageFixture("Pruning a pear tree", "Quincewood")
	})
}

// savePageAs saves an address as a member and returns the story it opened.
func savePageAs(t *testing.T, h *harness, uid int64, address, notice string) int64 {
	t.Helper()
	w := h.request(uid, "POST", "/save", url.Values{"url": {address}})
	target, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusSeeOther || target.Query().Get("notice") != notice || target.Query().Get("return_to") != "/?view=saved" {
		t.Fatalf("saving %q: %d to %q, want notice %q", address, w.Code, w.Header().Get("Location"), notice)
	}
	var id int64
	if _, err := fmt.Sscanf(target.Path, "/story/%d", &id); err != nil {
		t.Fatal(err)
	}
	return id
}

func pageCount(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func setSaved(t *testing.T, h *harness, uid, id int64, saved bool) {
	t.Helper()
	if w := h.request(uid, "POST", fmt.Sprintf("/story/%d/state", id), url.Values{"field": {"saved"}, "value": {fmt.Sprint(saved)}}); w.Code != http.StatusSeeOther {
		t.Fatalf("could not set saved to %v: %d", saved, w.Code)
	}
}

func TestSavePageOpensTheStory(t *testing.T) {
	t.Parallel()
	h, asked := gardenHarness(t)
	id := savePageAs(t, h, 2, " "+pageURL+"?utm_source=chat#top ", "page-saved")
	if asked[pageURL] != 1 || len(asked) != 1 {
		t.Fatalf("fetched %v", asked)
	}
	e, err := h.store.Entry(t.Context(), 2, id)
	if err != nil || e.Title != "Pruning a pear tree" || e.URL != pageURL || e.Source != "garden.example.org" || !e.Saved || e.Read ||
		!e.FullStory || !e.SavedPage || e.ViaShare || e.ImageURL != "https://garden.example.org/pear.jpg" || time.Since(time.Unix(e.Published, 0)) > time.Minute {
		t.Fatalf("saved %+v, %v", e, err)
	}
	body := h.request(2, "GET", fmt.Sprintf("/story/%d?notice=page-saved", id), nil).Body.String()
	for _, want := range []string{"Saved. It is on your Saved shelf.", "Quincewood", "garden.example.org · Saved ", "Remove from saved", "Fetch full story again", "Highlight a passage"} {
		if !strings.Contains(body, want) {
			t.Errorf("story page lacks %q", want)
		}
	}
	if strings.Contains(body, "/source/") || strings.Contains(body, "Only the link") || strings.Contains(body, "off your Saved shelf") {
		t.Error("story page links the internal source or says something untrue")
	}
	shelf := h.request(2, "GET", "/?view=saved", nil).Body.String()
	if !strings.Contains(shelf, "Pruning a pear tree") || strings.Contains(shelf, "/source/") || !strings.Contains(shelf, `href="/save"`) {
		t.Error("Saved shelf lacks the page or the way to save another")
	}
	for _, view := range []string{"/", "/?view=all", "/?view=group", "/?view=interests", "/radar"} {
		if strings.Contains(h.request(2, "GET", view, nil).Body.String(), "Pruning a pear tree") {
			t.Errorf("the page also appeared on %s", view)
		}
	}
}

func TestSavePageFormChangesNothing(t *testing.T) {
	t.Parallel()
	h, asked := gardenHarness(t)
	for query, want := range map[string]string{
		"":                                  "",
		"?url=" + url.QueryEscape(pageURL):  pageURL,
		"?url=garden.example.org%2Fpruning": pageURL,
		"?text=" + url.QueryEscape("Read this: "+pageURL+".") + "&title=Pears": pageURL,
		"?title=" + url.QueryEscape("Pears "+pageURL):                          pageURL,
		"?url=" + url.QueryEscape(`"><script>alert(1)</script>`):               "",
		"?url=" + url.QueryEscape("javascript:alert(1)"):                       "",
	} {
		w := h.request(2, "GET", "/save"+query, nil)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, `name="url" value="`+want+`"`) || strings.Contains(body, "<script>alert") {
			t.Errorf("%q: status %d, want the address %q", query, w.Code, want)
		}
	}
	if n := pageCount(t, h.store, "SELECT (SELECT count(*) FROM entries)+(SELECT count(*) FROM feeds)+(SELECT count(*) FROM states)"); n != 0 || len(asked) != 0 {
		t.Fatalf("opening the form stored %d rows and fetched %v", n, asked)
	}
	if w := h.request(2, "POST", "/save", url.Values{"csrf": {"forged"}, "url": {pageURL}}); w.Code != http.StatusForbidden || len(asked) != 0 {
		t.Fatalf("a forged form was accepted: %d", w.Code)
	}
}

func TestSavePageKeepsTheLinkWhenThePageCannotBeRead(t *testing.T) {
	t.Parallel()
	html := http.Header{"Content-Type": {"text/html"}}
	for name, tc := range map[string]struct {
		status int
		header http.Header
		body   string
		notice string
		title  string
	}{
		"refused":     {403, nil, "", "page-refused", "Shared title"},
		"busy":        {429, nil, "", "page-refused", "Shared title"},
		"sign in":     {401, nil, "", "page-sign-in", "Shared title"},
		"missing":     {404, nil, "", "page-missing", "Shared title"},
		"broken":      {500, nil, "", "page-unreachable", "Shared title"},
		"unreachable": {0, nil, "", "page-unreachable", "Shared title"},
		"file":        {200, http.Header{"Content-Type": {"application/pdf"}}, "%PDF", "page-file", "Shared title"},
		"huge":        {200, html, "<title>Huge</title>" + strings.Repeat("a", maxArticleBytes+1), "page-large", "Shared title"},
		"complex":     {200, html, "<title>Many parts</title>" + strings.Repeat("<p>a", maxArticleElements+1), "page-large", "Many parts"},
		"empty":       {200, html, "<html><head><title>An &amp; empty page</title></head><body></body></html>", "page-empty", "An & empty page"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fail := true
			h, asked := pageHarness(t, func(*http.Request) (int, http.Header, string) {
				if fail {
					return tc.status, tc.header, tc.body
				}
				return 200, nil, pageFixture("The real title", "Quincewood")
			})
			if w := h.request(2, "POST", "/account/auto-fetch", url.Values{"enabled": {"true"}}); w.Code != http.StatusSeeOther {
				t.Fatal(w.Code)
			}
			w := h.request(2, "POST", "/save", url.Values{"url": {pageURL}, "title": {"Shared title"}, "title_for": {pageURL}})
			location := w.Header().Get("Location")
			if w.Code != http.StatusSeeOther || !strings.Contains(location, "notice="+tc.notice) {
				t.Fatalf("%d to %q", w.Code, location)
			}
			body := h.request(2, "GET", location, nil).Body.String()
			if !strings.Contains(body, "Only the link was saved. ") || !strings.Contains(body, "Only the link is saved") || !strings.Contains(body, "Get full story") || strings.Contains(body, "data-auto-fetch") {
				t.Error("the story page does not say only the link was saved, or would fetch it again by itself")
			}
			saved := entries(t, h.store, 2, "saved")
			if len(saved) != 1 || saved[0].Title != tc.title || saved[0].Body != "" || saved[0].URL != pageURL {
				t.Fatalf("saved %+v", saved)
			}
			path := fmt.Sprintf("/story/%d", saved[0].ID)
			if w := h.request(2, "POST", path+"/fetch", nil); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), pageNotices[tc.notice]) {
				t.Errorf("trying again: %d", w.Code)
			}
			// Nothing other members can see learned of either failure.
			if len(h.app.articleSites.sites) != 0 {
				t.Error("the site was marked as refusing")
			}
			fail = false
			if w := h.request(2, "POST", path+"/fetch", nil); w.Code != http.StatusSeeOther {
				t.Fatalf("trying again once the site answers: %d", w.Code)
			}
			e, err := h.store.Entry(t.Context(), 2, saved[0].ID)
			if err != nil || !e.FullStory || e.Title != "The real title" || !strings.Contains(e.Body, "Quincewood") || asked[pageURL] != 3 {
				t.Fatalf("after trying again: %+v, %v, fetched %v", e, err, asked)
			}
			if n := pageCount(t, h.store, "SELECT count(*) FROM feeds WHERE article_results<>''"); n != 0 {
				t.Error("the internal source recorded the outcome")
			}
		})
	}
	h, _ := pageHarness(t, func(*http.Request) (int, http.Header, string) { return 403, nil, "" })
	id := savePageAs(t, h, 2, pageURL, "page-refused")
	if e, err := h.store.Entry(t.Context(), 2, id); err != nil || e.Title != "garden.example.org/pruning" {
		t.Errorf("a page nothing names is called %q, %v", e.Title, err)
	}
}

func TestSavePageIgnoresTheTitleOfAnotherAddress(t *testing.T) {
	t.Parallel()
	h, _ := pageHarness(t, func(*http.Request) (int, http.Header, string) { return 403, nil, "" })
	h.request(2, "POST", "/save", url.Values{"url": {pageURL}, "title": {"Another page"}, "title_for": {"https://other.example.org/"}})
	if saved := entries(t, h.store, 2, "saved"); len(saved) != 1 || saved[0].Title != "garden.example.org/pruning" {
		t.Fatalf("saved %+v", saved)
	}
}

func TestSavePageTwiceOpensTheSameOne(t *testing.T) {
	t.Parallel()
	h, asked := gardenHarness(t)
	id := savePageAs(t, h, 2, pageURL, "page-saved")
	if again := savePageAs(t, h, 2, pageURL+"?fbclid=1#x", "page-known"); again != id || asked[pageURL] != 1 {
		t.Fatalf("saved a second copy %d of %d, fetched %v", again, id, asked)
	}
	setSaved(t, h, 2, id, false)
	if again := savePageAs(t, h, 2, pageURL, "page-known"); again != id {
		t.Fatalf("saving a page taken off the shelf made another: %d", again)
	}
	if n := pageCount(t, h.store, "SELECT count(*) FROM entries e JOIN states s ON s.entry_id=e.id WHERE s.saved=1 AND e.dropped=0"); n != 1 {
		t.Fatal("the page did not come back to the shelf")
	}
	if other := savePageAs(t, h, 2, pageURL+"?page=2", "page-saved"); other == id {
		t.Fatal("a different page opened the first")
	}
}

func TestSavePageUsesAFollowedStory(t *testing.T) {
	t.Parallel()
	h, asked := pageHarness(t, func(r *http.Request) (int, http.Header, string) {
		if r.URL.Host == "short.example.org" {
			return 302, http.Header{"Location": {pageURL + "?utm_medium=short"}}, ""
		}
		return 200, nil, pageFixture("Pruning a pear tree", "Quincewood")
	})
	f := recommendationSource(t, h.store, 2, "garden-feed", false)
	story := recommendationStory(t, h.store, f.ID, 0, "From the feed", time.Now())
	if _, err := h.store.DB.Exec("UPDATE entries SET url=? WHERE id=?", pageURL+"?utm_source=rss", story); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetState(t.Context(), 2, story, "skipped", true); err != nil {
		t.Fatal(err)
	}
	if id := savePageAs(t, h, 2, pageURL, "page-known"); id != story || len(asked) != 0 {
		t.Fatalf("saved %d instead of the feed's story %d, fetched %v", id, story, asked)
	}
	if e, err := h.store.Entry(t.Context(), 2, story); err != nil || !e.Saved || e.Skipped {
		t.Fatalf("%+v %v", e, err)
	}
	if id := savePageAs(t, h, 2, "https://short.example.org/p", "page-known"); id != story {
		t.Fatalf("a short link to a followed story saved a copy: %d", id)
	}
	// Bob does not follow the source, so he is told nothing about it.
	if id := savePageAs(t, h, 3, pageURL, "page-saved"); id == story {
		t.Fatal("another member's story was opened")
	}
	// A short link to a page nobody has is named for where it leads.
	id := savePageAs(t, h, 1, "https://short.example.org/p", "page-saved")
	if e, err := h.store.Entry(t.Context(), 1, id); err != nil || e.Source != "garden.example.org" || e.URL != "https://short.example.org/p" {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestSavePageRejectsAdversarialInput(t *testing.T) {
	t.Parallel()
	h, asked := gardenHarness(t)
	for _, address := range []string{"", " ", "not an address", "javascript:alert(1)", "file:///etc/passwd", "ftp://example.org/a", "data:text/html,x", "tidings:saved-pages",
		"http://127.0.0.1/", "http://localhost/", "http://10.0.0.2/", "http://[::1]/", "http://169.254.169.254/latest/meta-data/", "http://2130706433/", "127.0.0.1/admin",
		"https://user:secret@example.org/", "https://example.org:8443/", "https://example.org/a b", "https://" + strings.Repeat("a", 3000) + ".org/", "https://example.org/\x00", "https://router.local/"} {
		w := h.request(2, "POST", "/save", url.Values{"url": {address}})
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `role="alert"`) || !strings.Contains(w.Body.String(), `name="url"`) {
			t.Errorf("%q: %d", address, w.Code)
		}
	}
	for _, field := range []string{"url", "title", "title_for"} {
		form := url.Values{"url": {pageURL}}
		form[field] = []string{pageURL, pageURL}
		if w := h.request(2, "POST", "/save", form); w.Code != http.StatusBadRequest {
			t.Errorf("two values of %s: %d", field, w.Code)
		}
	}
	if n := pageCount(t, h.store, "SELECT count(*) FROM entries"); n != 0 || len(asked) != 0 {
		t.Fatalf("stored %d, fetched %v", n, asked)
	}
}

func TestSavePageDoesNotFollowARedirectInside(t *testing.T) {
	t.Parallel()
	h, asked := pageHarness(t, func(*http.Request) (int, http.Header, string) {
		return 302, http.Header{"Location": {"http://169.254.169.254/latest/meta-data/"}}, ""
	})
	savePageAs(t, h, 2, pageURL, "page-unreachable")
	if len(asked) != 1 {
		t.Fatalf("fetched %v", asked)
	}
}

func TestSavePageEscapesPublisherText(t *testing.T) {
	t.Parallel()
	h, _ := pageHarness(t, func(*http.Request) (int, http.Header, string) {
		return 200, nil, pageFixture("&lt;script&gt;alert(1)&lt;/script&gt; pears", `Quincewood<script>alert(2)</script><img src=x onerror="alert(3)">`)
	})
	id := savePageAs(t, h, 2, pageURL, "page-saved")
	for _, path := range []string{fmt.Sprintf("/story/%d", id), "/?view=saved", "/?view=saved&q=pears"} {
		body := h.request(2, "GET", path, nil).Body.String()
		if !strings.Contains(body, "pears") || strings.Contains(body, "<script>alert") || strings.Contains(body, "onerror") {
			t.Errorf("%s shows the publisher's markup", path)
		}
	}
}

// TestSavedPageIsPrivate looks everywhere another member or an owner can.
func TestSavedPageIsPrivate(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	testSource(t, h.store, 1, "household-feed", true)
	look := func(uid int64) map[string]string {
		t.Helper()
		seen := map[string]string{}
		for _, path := range []string{"/", "/?view=all", "/?view=saved", "/?view=group", "/?view=search&q=pear", "/?view=saved&q=pear", "/sources", "/sources?scope=household", "/sources/fetching",
			"/groups", "/discover", "/radar", "/reading", "/highlights", "/shared", "/shared/links", "/account", "/subscriptions.opml", "/api/v1/export", "/admin", "/admin/metrics", "/save?url=" + url.QueryEscape(pageURL)} {
			w := h.request(uid, "GET", path, nil)
			seen[path] = fmt.Sprint(w.Code, w.Body.String())
		}
		return seen
	}
	metrics := func() string {
		t.Helper()
		all, err := h.store.Metrics(t.Context(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		out := ""
		for _, m := range all {
			if m.Label != "Database size" {
				out += fmt.Sprint(m.Label, m.Value, "\n")
			}
		}
		return out
	}
	before := metrics()
	id := savePageAs(t, h, 2, pageURL, "page-saved")
	if after := metrics(); after != before {
		t.Errorf("owner totals changed from\n%s to\n%s", before, after)
	}
	var feed int64
	if err := h.store.DB.QueryRow("SELECT id FROM feeds WHERE url=?", savedPagesURL).Scan(&feed); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []int64{1, 3} {
		for path, body := range look(uid) {
			if path != "/save?url="+url.QueryEscape(pageURL) && (strings.Contains(body, "garden.example.org") || strings.Contains(body, "Quincewood") || strings.Contains(body, "Pruning a pear")) || strings.Contains(body, "saved-pages") || strings.Contains(body, "Saved pages") {
				t.Errorf("member %d sees the page on %s", uid, path)
			}
		}
		story := fmt.Sprintf("/story/%d", id)
		for _, path := range []string{story, story + "/image"} {
			if w := h.request(uid, "GET", path, nil); w.Code != http.StatusNotFound {
				t.Errorf("member %d opened %s: %d", uid, path, w.Code)
			}
		}
		for path, form := range map[string]url.Values{
			story + "/state": {"field": {"saved"}, "value": {"true"}}, story + "/fetch": {}, story + "/read": {}, story + "/follow": {},
			story + "/send": {"recipient": {"2"}}, story + "/share-link": {"lifetime": {"7"}}, story + "/highlights": {"quote": {"Quincewood"}}, "/read-page": {"id": {fmt.Sprint(id)}},
		} {
			if w := h.request(uid, "POST", path, form); w.Code != http.StatusNotFound {
				t.Errorf("member %d posted to %s: %d", uid, path, w.Code)
			}
		}
	}
	for _, uid := range []int64{1, 3} {
		if found, err := h.store.readablePage(t.Context(), uid, pageURL); err != nil || found != 0 {
			t.Errorf("looking the address up as member %d found %d, %v", uid, found, err)
		}
	}
	// Saving the same page tells the next member nothing about the first.
	if mine := savePageAs(t, h, 3, pageURL, "page-saved"); mine == id {
		t.Fatal("two members share one page")
	}
	// The internal source opens for nobody, not even those with pages in it.
	source := fmt.Sprintf("/source/%d", feed)
	for _, uid := range []int64{1, 2, 3} {
		if w := h.request(uid, "GET", source, nil); w.Code != http.StatusNotFound {
			t.Errorf("member %d opened the internal source: %d", uid, w.Code)
		}
		if w := h.request(uid, "POST", source+"/follow", nil); w.Code != http.StatusNotFound {
			t.Errorf("member %d followed the internal source: %d", uid, w.Code)
		}
	}
	if err := h.store.Subscribe(t.Context(), 2, []Feed{{URL: savedPagesURL}}, false); err == nil {
		t.Error("subscribed to the internal source")
	}
	if feeds, err := h.store.RefreshFeeds(t.Context(), 0, true); err != nil || len(feeds) != 1 {
		t.Errorf("a refresh would check %v, %v", feeds, err)
	}
}

func TestSavedPageLeavesNoSiteInTheLog(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	h, _ := pageHarness(t, func(*http.Request) (int, http.Header, string) { return 403, nil, "" })
	id := savePageAs(t, h, 2, pageURL, "page-refused")
	h.request(2, "POST", fmt.Sprintf("/story/%d/fetch", id), nil)
	if !strings.Contains(log.String(), "saved page could not be read") || !strings.Contains(log.String(), "full-story fetch failed") || strings.Contains(log.String(), "garden") {
		t.Fatalf("log: %s", log.String())
	}
}

func TestSavedPageWorksLikeAnyStory(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	id := savePageAs(t, h, 2, pageURL, "page-saved")
	path := fmt.Sprintf("/story/%d", id)
	post := func(uid int64, path string, form url.Values, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := h.request(uid, "POST", path, form)
		if w.Code != want {
			t.Fatalf("POST %s: %d, want %d", path, w.Code, want)
		}
		return w
	}
	post(2, path+"/highlights", url.Values{"quote": {"pruning old pear trees"}, "note": {"Ask about loppers"}}, http.StatusSeeOther)
	for _, query := range []string{"quincewood", "loppers"} {
		if body := h.request(2, "GET", "/?view=saved&q="+query, nil).Body.String(); !strings.Contains(body, "saved-result") || !strings.Contains(body, "garden.example.org") {
			t.Errorf("searching Saved for %q did not find the page", query)
		}
	}
	if body := h.request(2, "GET", "/?view=search&q=garden.example.org", nil).Body.String(); !strings.Contains(body, path) {
		t.Error("story search did not find the page by its site")
	}
	post(2, path+"/state", url.Values{"field": {"read"}, "value": {"true"}}, http.StatusSeeOther)
	reading := h.request(2, "GET", "/reading", nil).Body.String()
	if !strings.Contains(reading, "<strong>Saved pages</strong>") || strings.Contains(reading, "Source settings") {
		t.Error("Your reading does not count the page, or links its internal source")
	}
	post(2, "/account/reading-pack", url.Values{"story": {fmt.Sprint(id)}}, http.StatusOK)

	post(2, path+"/send", url.Values{"recipient": {"3"}, "note": {"For the orchard"}}, http.StatusSeeOther)
	if shared := h.request(3, "GET", "/shared", nil).Body.String(); !strings.Contains(shared, "Pruning a pear tree") || !strings.Contains(shared, "garden.example.org") {
		t.Error("the recipient's shelf lacks the page or its site")
	}
	received := h.request(3, "GET", path, nil).Body.String()
	if !strings.Contains(received, "Quincewood") || strings.Contains(received, "loppers") || strings.Contains(received, "/source/") || strings.Contains(received, "off your Saved shelf") {
		t.Error("the recipient cannot read the page, or sees the sender's notes")
	}
	// The recipient fetching their own copy leaves the sender's alone.
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(pageFixture("Changed", "Medlarwood"))), Request: r}, nil
	})
	post(3, path+"/fetch", nil, http.StatusSeeOther)
	if n := pageCount(t, h.store, "SELECT count(*) FROM entries WHERE id=? AND body LIKE '%Quincewood%'", id); n != 1 {
		t.Error("the recipient changed the sender's page")
	}

	created, err := h.app.links.Create(t.Context(), sharelink.Request{Member: 2, Item: storyItem(id), Lifetime: sharelink.Lifetimes()[0]})
	if err != nil {
		t.Fatal(err)
	}
	public := h.request(0, "GET", sharePath+created.Token, nil)
	if public.Code != http.StatusOK || !strings.Contains(public.Body.String(), "Quincewood") || !strings.Contains(public.Body.String(), "garden.example.org") || strings.Contains(public.Body.String(), "loppers") {
		t.Errorf("share link: %d", public.Code)
	}
	if card, err := h.app.shareCard(t.Context(), created.Link, created.Token, false); err != nil || !card.Date.IsZero() {
		t.Errorf("the share page dates the page by when it was saved: %v %v", card.Date, err)
	}
}

func TestRemovingASavedPage(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	s, now := h.store, time.Now()
	id := savePageAs(t, h, 2, pageURL, "page-saved")
	path := fmt.Sprintf("/story/%d", id)
	sweep := func(at time.Time, want int64) {
		t.Helper()
		if n, err := s.deleteDroppedPages(t.Context(), at); err != nil || n != want {
			t.Fatalf("deleted %d pages, want %d: %v", n, want, err)
		}
	}
	sweep(now.Add(1000*time.Hour), 0)
	setSaved(t, h, 2, id, false)
	body := h.request(2, "GET", path, nil).Body.String()
	if !strings.Contains(body, "off your Saved shelf") || !strings.Contains(body, "Save for later") || !strings.Contains(body, "Quincewood") {
		t.Fatal("a removed page cannot be put back from its own page")
	}
	if len(entries(t, s, 2, "saved")) != 0 {
		t.Fatal("the page stayed on the shelf")
	}
	setSaved(t, h, 2, id, true)
	if n := pageCount(t, s, "SELECT dropped FROM entries WHERE id=?", id); n != 0 {
		t.Fatal("a page back on the shelf is still marked for deletion")
	}
	sweep(now.Add(48*time.Hour), 0)
	setSaved(t, h, 2, id, false)
	sweep(now.Add(droppedPageKept-time.Hour), 0)

	later := now.Add(25 * time.Hour)
	for name, use := range map[string][2]string{
		"highlight": {"INSERT INTO highlights(user_id,entry_id,quote,created,updated) VALUES(2,?,'pear',1,1)", "DELETE FROM highlights"},
		"sent":      {"INSERT INTO shared_stories(sender_id,recipient_id,entry_id,note,sent) VALUES(2,3,?,'',1)", "UPDATE shared_stories SET dismissed=1"},
		"kept":      {"INSERT INTO states(user_id,entry_id,saved) VALUES(3,?,1)", "DELETE FROM states WHERE user_id=3"},
		"followed":  {"INSERT INTO followed_stories(user_id,seed_id,starts,ends) VALUES(2,?,1,2)", "DELETE FROM followed_stories"},
	} {
		if _, err := s.DB.Exec(use[0], id); err != nil {
			t.Fatal(name, err)
		}
		sweep(later, 0)
		if _, err := s.DB.Exec(use[1]); err != nil {
			t.Fatal(name, err)
		}
	}
	link, _ := storeLink(t, s, 2, id, now, now.Add(72*time.Hour))
	sweep(later, 0)
	if _, err := s.DB.Exec("UPDATE share_links SET revoked_at=created_at WHERE id=?", link.ID); err != nil {
		t.Fatal(err)
	}
	h.app.deleteDroppedPages(t.Context(), later)
	if n := pageCount(t, s, "SELECT (SELECT count(*) FROM entries)+(SELECT count(*) FROM article_copies)+(SELECT count(*) FROM states)+(SELECT count(*) FROM saved_search_items)"); n != 0 {
		t.Fatalf("%d rows of a removed page are left", n)
	}
	if w := h.request(2, "GET", path, nil); w.Code != http.StatusNotFound {
		t.Fatal(w.Code)
	}
}

func TestRemovingAPageNeverTouchesFeedStories(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	id := entryID(t, h.store, testSource(t, h.store, 2, "a-feed", false))
	setSaved(t, h, 2, id, true)
	setSaved(t, h, 2, id, false)
	if n, err := h.store.deleteDroppedPages(t.Context(), time.Now().Add(1000*time.Hour)); err != nil || n != 0 || pageCount(t, h.store, "SELECT count(*) FROM entries WHERE dropped<>0") != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

func TestSavedPagesSurviveExportAndRestore(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	ctx := t.Context()
	id := savePageAs(t, h, 2, pageURL, "page-saved")
	if w := h.request(2, "POST", fmt.Sprintf("/story/%d/highlights", id), url.Values{"quote": {"pruning old pear trees"}, "note": {"Ask about loppers"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	// Bob saved the page himself and also kept the one Alice sent him.
	savePageAs(t, h, 3, pageURL, "page-saved")
	if err := h.store.ShareStory(ctx, 2, id, []int64{3}, ""); err != nil {
		t.Fatal(err)
	}
	setSaved(t, h, 3, id, true)
	for _, uid := range []int64{2, 3} {
		w := h.request(uid, "GET", "/account/export", nil)
		data, err := DecodeExport(w.Body.Bytes())
		if err != nil || len(data.Stories) != 1 || len(data.StorySources) != 1 || data.StorySources[0].URL != savedPagesURL || !data.Stories[0].Saved || !data.Stories[0].FullStory {
			t.Fatalf("member %d export: %+v %v", uid, data, err)
		}
		if uid == 3 {
			continue
		}
		other := testStore(t)
		for range 2 {
			if err := other.RestorePersonal(ctx, User{ID: 3}, data); err != nil {
				t.Fatal(err)
			}
		}
		saved := entries(t, other, 3, "saved")
		if len(saved) != 1 || !saved[0].SavedPage || saved[0].Source != "garden.example.org" || saved[0].Title != "Pruning a pear tree" || saved[0].URL != pageURL {
			t.Fatalf("restored %+v", saved)
		}
		e, err := other.Entry(ctx, 3, saved[0].ID)
		if err != nil || !e.FullStory || !strings.Contains(e.Body, "Quincewood") {
			t.Fatalf("%+v %v", e, err)
		}
		if marks, err := other.storyHighlights(ctx, 3, e.ID); err != nil || len(marks) != 1 || marks[0].Note != "Ask about loppers" {
			t.Fatalf("highlights %+v %v", marks, err)
		}
		if _, err := other.Entry(ctx, 2, e.ID); err == nil {
			t.Fatal("a restored page is not private")
		}
		if n := pageCount(t, other, "SELECT count(*) FROM feeds"); n != 1 {
			t.Fatalf("restoring made %d sources", n)
		}
		// Existing choices win: a page since taken off the shelf stays off.
		if err := other.SetState(ctx, 3, e.ID, "saved", false); err != nil {
			t.Fatal(err)
		}
		if err := other.RestorePersonal(ctx, User{ID: 3}, data); err != nil || len(entries(t, other, 3, "saved")) != 0 {
			t.Fatal("restoring undid a later choice", err)
		}
	}
}

func TestSavedPageImportIsValidated(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	doc := func(source string, change func(map[string]any)) []byte {
		story := map[string]any{"id": 1, "feed_id": 9, "key": pageURL, "title": "Pears <script>alert(1)</script>", "url": pageURL, "body": "Text", "body_html": `<p>Text</p><script>alert(1)</script>`,
			"published": 1, "read": false, "saved": true, "full_story": true, "source": "evil <b>name</b>", "category": "", "image_url": "http://127.0.0.1/x"}
		if change != nil {
			change(story)
		}
		feed := map[string]any{"id": 9, "url": savedPagesURL, "title": "Anything", "category": "", "checked": 0, "group": false, "tags": []string{}}
		out := map[string]any{"version": 1, "username": "x", "group_optin": false, "feeds": []any{}, "stories": []any{story}, "feed_groups": []any{}, source: []any{feed}}
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, source := range []string{"feeds", "household_feeds"} {
		if _, err := DecodeExport(doc(source, nil)); err == nil {
			t.Errorf("an import followed the internal source through %s", source)
		}
	}
	for name, change := range map[string]func(map[string]any){
		"private":    func(e map[string]any) { e["url"] = "http://10.0.0.1/" },
		"javascript": func(e map[string]any) { e["url"] = "javascript:alert(1)" },
		"no key":     func(e map[string]any) { e["key"] = "" },
	} {
		if _, err := DecodeExport(doc("story_sources", change)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	data, err := DecodeExport(doc("story_sources", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RestorePersonal(t.Context(), User{ID: 2}, data); err != nil {
		t.Fatal(err)
	}
	saved := entries(t, s, 2, "saved")
	if len(saved) != 1 || saved[0].Source != "garden.example.org" || saved[0].ImageURL != "" || strings.Contains(saved[0].BodyHTML, "script") {
		t.Fatalf("restored %+v", saved)
	}
}

func TestSavedPageOutlivesItsSendersAccount(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	ctx := t.Context()
	kept := savePageAs(t, h, 2, pageURL, "page-saved")
	alone := savePageAs(t, h, 2, pageURL+"/alone", "page-saved")
	if err := h.store.ShareStory(ctx, 2, kept, []int64{3}, ""); err != nil {
		t.Fatal(err)
	}
	setSaved(t, h, 3, kept, true)
	if err := h.store.ManageMember(ctx, 1, 2, "remove", "alice", testPassword); err != nil {
		t.Fatal(err)
	}
	if e, err := h.store.Entry(ctx, 3, kept); err != nil || !e.Saved || !strings.Contains(e.Body, "Quincewood") {
		t.Fatalf("a page the recipient saved went with its sender: %+v %v", e, err)
	}
	if n := pageCount(t, h.store, "SELECT count(*) FROM entries WHERE id=? OR import_owner=2", alone); n != 0 {
		t.Fatal("a removed member's own page was kept")
	}
	if err := h.store.ManageMember(ctx, 1, 3, "remove", "bob", testPassword); err != nil {
		t.Fatal(err)
	}
	if n := pageCount(t, h.store, "SELECT count(*) FROM entries"); n != 0 {
		t.Fatalf("%d pages left with nobody to read them", n)
	}
}

func TestSavedPageSurvivesABackup(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	savePageAs(t, h, 2, pageURL, "page-saved")
	config, err := autobackup.Load("tidings", t.TempDir(), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	archive, err := autobackup.Create(t.Context(), config, h.store.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "restored")
	if err := RestoreInstance(t.Context(), archive, dir, 5<<30); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if saved := entries(t, s, 2, "saved"); len(saved) != 1 || saved[0].Source != "garden.example.org" {
		t.Fatalf("restored %+v", saved)
	}
}

func TestSavingAPageIsAllOrNothing(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"entries", "article_copies", "states", "reading_events", "feeds"} {
		h, _ := gardenHarness(t)
		if _, err := h.store.DB.Exec(`CREATE TRIGGER broken AFTER INSERT ON ` + table + ` BEGIN SELECT RAISE(ABORT,'disk full'); END`); err != nil {
			t.Fatal(err)
		}
		if w := h.request(2, "POST", "/save", url.Values{"url": {pageURL}}); w.Code != http.StatusInternalServerError {
			t.Errorf("%s: %d", table, w.Code)
		}
		if n := pageCount(t, h.store, "SELECT (SELECT count(*) FROM entries)+(SELECT count(*) FROM article_copies)+(SELECT count(*) FROM states)+(SELECT count(*) FROM feeds)"); n != 0 {
			t.Errorf("a failure in %s left %d rows", table, n)
		}
	}
}

func TestSavingAPageAtTheSameTimeKeepsOne(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	var wg sync.WaitGroup
	places := make([]string, 8)
	for i := range places {
		wg.Go(func() {
			w := h.request(2, "POST", "/save", url.Values{"url": {pageURL}})
			places[i], _, _ = strings.Cut(w.Header().Get("Location"), "?")
		})
	}
	wg.Wait()
	for _, place := range places {
		if place == "" || place != places[0] {
			t.Fatalf("saves opened %v", places)
		}
	}
	if n := pageCount(t, h.store, "SELECT count(*) FROM entries"); n != 1 {
		t.Fatalf("%d copies", n)
	}
}

func TestSavingAPageFinishesAfterLeaving(t *testing.T) {
	t.Parallel()
	ctx, leave := context.WithCancel(t.Context())
	h, _ := pageHarness(t, func(r *http.Request) (int, http.Header, string) {
		leave()
		if r.Context().Err() != nil {
			return 0, nil, ""
		}
		return 200, nil, pageFixture("Pruning a pear tree", "Quincewood")
	})
	form := url.Values{"csrf": {token.SessionCSRF(h.tokens[2], "tidings:forms")}, "url": {pageURL}}
	r := httptest.NewRequestWithContext(ctx, "POST", "/save", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: h.app.cookieName(), Value: h.tokens[2]})
	h.app.ServeHTTP(httptest.NewRecorder(), r)
	if saved := entries(t, h.store, 2, "saved"); len(saved) != 1 || !strings.Contains(saved[0].Body, "Quincewood") {
		t.Fatalf("leaving lost the page: %+v", saved)
	}
}

func TestSavedPagesAreLimited(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	savePageAs(t, h, 2, pageURL, "page-saved")
	if _, err := h.store.DB.Exec(`WITH RECURSIVE n(i) AS (SELECT 2 UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO entries(feed_id,key,import_owner,title,url,body,published,site) SELECT (SELECT id FROM feeds),'k'||i,2,'t','https://example.org/'||i,'',1,'example.org' FROM n`, maxSavedPages); err != nil {
		t.Fatal(err)
	}
	w := h.request(2, "POST", "/save", url.Values{"url": {pageURL + "/more"}})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "You have 5000 saved pages") {
		t.Fatal(w.Code)
	}
	savePageAs(t, h, 3, pageURL+"/more", "page-saved")
}

func TestDemoSavesOnlyTheLink(t *testing.T) {
	t.Parallel()
	h, asked := gardenHarness(t)
	h.app.config.Demo = true
	savePageAs(t, h, 2, pageURL, "page-demo")
	if len(asked) != 0 {
		t.Fatalf("the demo fetched %v", asked)
	}
}

func TestSignInReturnsToTheSavePage(t *testing.T) {
	t.Parallel()
	h, asked := gardenHarness(t)
	b := newConnectBrowser(t, h, 0)
	shared := "/save?text=" + url.QueryEscape("Pears: "+pageURL) + "&title=Pears&evil=//attacker.example"
	if got := b.do(http.MethodGet, shared, nil); got.location != "/login" {
		t.Fatalf("signed out: %+v", got)
	}
	if got := b.submit("/login", "/login", url.Values{"username": {"alice"}, "password": {testPassword}}); got.location != signedInPath {
		t.Fatalf("sign-in went to %q", got.location)
	}
	want := "/save?" + url.Values{"url": {pageURL}, "title": {"Pears"}}.Encode()
	if got := b.do(http.MethodGet, signedInPath, nil); got.location != want {
		t.Fatalf("went to %q, want %q", got.location, want)
	}
	if got := b.do(http.MethodGet, signedInPath, nil); got.location != "/" {
		t.Fatalf("a second sign-in went to %q", got.location)
	}
	if len(asked) != 0 {
		t.Fatal("signing in fetched the page")
	}
}

func TestSaveCookieLeadsOnlyToTheSavePage(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	if err := quick.Check(func(value string) bool {
		r := httptest.NewRequest("GET", signedInPath, nil)
		r.AddCookie(&http.Cookie{Name: h.app.saveCookieName(), Value: url.QueryEscape(value)})
		target := h.app.afterSignIn(httptest.NewRecorder(), r)
		u, err := url.Parse(target)
		return err == nil && u.Host == "" && u.Scheme == "" && (target == "/" || u.Path == savePath)
	}, nil); err != nil {
		t.Fatal(err)
	}
	// A cookie over 4 KiB would be dropped, so the title goes first.
	r := httptest.NewRequest("GET", "/save?"+url.Values{"url": {"https://example.org/" + strings.Repeat("a", 1900)}, "title": {strings.Repeat("ẞ", 300)}}.Encode(), nil)
	w := httptest.NewRecorder()
	h.app.keepForSignIn(w, r)
	if cookies := w.Result().Cookies(); len(cookies) != 1 || len(cookies[0].Value) > 3500 || !strings.Contains(cookies[0].Value, "example.org") || !cookies[0].HttpOnly {
		t.Fatalf("cookies %v", cookies)
	}
}

func TestSharedAddress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fields []string
		want   string
	}{
		{[]string{"", "Look at this https://example.org/a.", ""}, "https://example.org/a"},
		{[]string{"", "(https://example.org/wiki/Pear_(tree))", ""}, "https://example.org/wiki/Pear_(tree)"},
		{[]string{"", "“HTTPS://Example.org/A”", ""}, "https://example.org/A"},
		{[]string{"", "http://127.0.0.1/ then https://example.org/b", ""}, "https://example.org/b"},
		{[]string{"", "http://127.0.0.1/", ""}, "http://127.0.0.1/"},
		{[]string{"https://example.org/url", "https://example.org/text", ""}, "https://example.org/url"},
		{[]string{"", "", "A title https://example.org/title"}, "https://example.org/title"},
		{[]string{"", "https://example.org/?q=a&utm_source=x&b=2", ""}, "https://example.org/?q=a&b=2"},
		{[]string{"", "no address here", "none"}, ""},
		{[]string{"", strings.Repeat("ẞ", maxSharedText) + "https://example.org/", ""}, ""},
	} {
		if got := sharedAddress(tc.fields...); got != tc.want {
			t.Errorf("%.80q gave %q, want %q", tc.fields, got, tc.want)
		}
	}
}

// Any page address survives being put in a sentence.
func TestSharedAddressProperty(t *testing.T) {
	t.Parallel()
	if err := quick.Check(func(before, after, path, query string) bool {
		u := url.URL{Scheme: "https", Host: "example.org", Path: "/" + path, RawQuery: url.Values{"q": {query}, "end": {"1"}}.Encode()}
		want, err := pageAddress(u.String())
		if err != nil {
			return true
		}
		before = strings.ReplaceAll(strings.ToLower(before), "http", "")
		return sharedAddress("", before+" "+u.String()+" "+after) == want
	}, nil); err != nil {
		t.Fatal(err)
	}
}

func FuzzSharedAddress(f *testing.F) {
	for _, seed := range []string{"", "https://example.org/a", "see https://example.org/a).", "http://http://", "hTTps://例え.jp/ページ", "https://user:p@example.org", "\xff\xfehttps://a.org"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		found := sharedAddress("", text)
		if found == "" {
			return
		}
		address, err := pageAddress(found)
		if err != nil {
			return // shown to the member, and refused when they press Save
		}
		if again, err := pageAddress(address); err != nil || again != address || address != found {
			t.Fatalf("%q gave %q, then %q %v", text, found, again, err)
		}
	})
}

func TestInstallManifest(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	w := h.request(0, "GET", "/static/manifest.json", nil)
	var manifest struct {
		ID, Name  string
		ShortName string `json:"short_name"`
		StartURL  string `json:"start_url"`
		Scope     string
		Display   string
		Icons     []struct{ Src, Sizes, Type, Purpose string }
		Share     struct {
			Action, Method string
			Params         map[string]string
		} `json:"share_target"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil || w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatal(w.Code, w.Header(), err)
	}
	if manifest.Name != "Tidings" || manifest.ShortName != "Tidings" || manifest.StartURL != "/" || manifest.Scope != "/" || manifest.Display != "standalone" ||
		manifest.Share.Action != savePath || manifest.Share.Method != "GET" || fmt.Sprint(manifest.Share.Params) != "map[text:text title:title url:url]" {
		t.Fatalf("%+v", manifest)
	}
	sizes := map[string]bool{}
	for _, icon := range manifest.Icons {
		w := h.request(0, "GET", icon.Src, nil)
		config, err := png.DecodeConfig(w.Body)
		if err != nil || w.Code != 200 || w.Header().Get("Content-Type") != icon.Type || fmt.Sprintf("%dx%d", config.Width, config.Height) != icon.Sizes {
			t.Errorf("%s: %d %v %v", icon.Src, w.Code, config, err)
		}
		sizes[icon.Sizes+icon.Purpose] = true
	}
	if !sizes["192x192any"] || !sizes["512x512any"] || !sizes["512x512maskable"] {
		t.Errorf("icons %v", sizes)
	}
	for uid, path := range map[int64]string{0: "/login", 2: "/"} {
		w := h.request(uid, "GET", path, nil)
		if !strings.Contains(w.Body.String(), `<link rel="manifest" href="/static/manifest.json">`) || !strings.Contains(w.Header().Get("Content-Security-Policy"), "manifest-src 'self'") {
			t.Errorf("%s does not link or allow the manifest", path)
		}
	}
}

func TestSavedPagesMigrationFromSchema31(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "data")
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO users(id,username,password) VALUES(2,'alice','x'); INSERT INTO feeds(id,url,title) VALUES(1,'https://example.org/feed','Feed');
INSERT INTO entries(id,feed_id,key,title,url,body,published,import_owner,original_key) VALUES(1,1,'a','Restored','https://example.org/a','x',1,2,'a'),(2,1,'b','Restored twice','https://example.org/a','x',1,2,'b');
INSERT INTO states(user_id,entry_id,saved) VALUES(2,1,1);
DROP INDEX entries_saved_pages; DROP INDEX entries_dropped_pages; ALTER TABLE entries DROP COLUMN site; ALTER TABLE entries DROP COLUMN dropped; ALTER TABLE entries DROP COLUMN page_date; PRAGMA user_version=31`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err = OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if n := pageCount(t, s, `SELECT count(*) FROM entries WHERE site='' AND dropped=0 AND page_date=''`); n != 2 || pageCount(t, s, "PRAGMA user_version") != currentSchema {
			t.Fatalf("%d stories migrated", n)
		}
		if e, err := s.Entry(t.Context(), 2, 1); err != nil || e.SavedPage || e.Source != "Feed" {
			t.Fatalf("%+v %v", e, err)
		}
		// One copy of a page per member; restored feed stories are not pages.
		if _, err := s.DB.Exec(`INSERT INTO entries(feed_id,key,title,url,body,published,import_owner,site) VALUES(1,'p','P','https://example.org/p','',1,2,'example.org'),(1,'q','P','https://example.org/p','',1,2,'example.org')`); err == nil {
			t.Fatal("two copies of one page were stored")
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Overlook finds a page its reader saved, under the site's name, and never
// one another member saved.
func TestSearchAPIFindsOnlyOwnSavedPages(t *testing.T) {
	t.Parallel()
	h, _ := gardenHarness(t)
	id := savePageAs(t, h, 2, pageURL, "page-saved")
	mine := decodeSearch(t, askSearch(h, forYouToken(t, h, 2), "q=quincewood"))
	if len(mine.Items) != 1 || mine.Items[0].ID != id || mine.Items[0].From != "garden.example.org" || mine.Items[0].About != "Pruning a pear tree" {
		t.Errorf("own search: %+v", mine)
	}
	for _, query := range []string{"q=quincewood", "q=garden.example.org", "q=saved+pages"} {
		if other := decodeSearch(t, askSearch(h, forYouToken(t, h, 1), query)); len(other.Items) != 0 {
			t.Errorf("another member's %s: %+v", query, other)
		}
	}
}
