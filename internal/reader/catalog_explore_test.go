package reader

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestCatalogLanguageFollowStatusAndPages(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	const path = "/sources?catalog_category=East+Asia&catalog_language=Japanese&catalog_unfollowed=1"
	followed := Feed{URL: "https://rocketnews24.com/feed/"}
	if err := h.store.Subscribe(t.Context(), 2, []Feed{followed}, false); err != nil {
		t.Fatal(err)
	}
	got := h.request(2, "GET", path, nil)
	for _, want := range []string{`value="Japanese" selected`, "matching sources", "NHK Japanese News"} {
		if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), want) {
			t.Errorf("filtered directory missing %q", want)
		}
	}
	for _, excluded := range []string{"RocketNews24 Japan", "SoraNews24 (formerly RocketNews24)"} {
		if strings.Contains(got.Body.String(), excluded) {
			t.Errorf("filtered directory included %q", excluded)
		}
	}

	first := h.request(2, "GET", "/sources?catalog_category=Europe", nil)
	second := h.request(2, "GET", "/sources?catalog_category=Europe&catalog_page=2", nil)
	firstLinks := strings.Count(first.Body.String(), `class="paper catalog-card"`)
	secondLinks := strings.Count(second.Body.String(), `class="paper catalog-card"`)
	if first.Code != http.StatusOK || second.Code != http.StatusOK ||
		firstLinks != catalogPageSize || secondLinks != catalogPageSize ||
		!strings.Contains(first.Body.String(), "Next sources") || !strings.Contains(second.Body.String(), "Previous sources") ||
		!strings.Contains(first.Body.String(), "Euronews") || strings.Contains(second.Body.String(), "Euronews") {
		t.Fatal("category pages did not split European sources correctly", first.Code, second.Code, firstLinks, secondLinks)
	}
	for _, invalid := range []string{"catalog_page=2", "catalog_category=Europe&catalog_page=0", "catalog_category=Europe&catalog_page=101",
		"catalog_unfollowed=anything", "catalog_language=Japanese&catalog_language=English",
	} {
		if w := h.request(2, "GET", "/sources?"+invalid, nil); w.Code != http.StatusBadRequest {
			t.Errorf("invalid directory filter %s returned %d", invalid, w.Code)
		}
	}
}

func TestCatalogPreviewContractAndIsolation(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	const path = "/sources/preview"
	const address = "https://soranews24.com/feed/"
	now := time.Now().UTC().Truncate(time.Second)
	var payload strings.Builder
	payload.WriteString("<rss version=\"2.0\"><channel><title>Preview source</title>")
	for n := range 7 {
		published := now.Add(-time.Duration(7-n) * time.Hour).Format(time.RFC1123Z)
		fmt.Fprintf(&payload, "<item><title>Preview story %d</title><link>https://example.org/story/%d?utm_source=source</link><pubDate>%s</pubDate></item>", n, n, published)
	}
	payload.WriteString("</channel></rss>")
	count := 0
	upstream := http.StatusOK
	h.app.Fetcher = &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != address {
			t.Fatalf("preview fetched unexpected URL %s", r.URL)
		}
		count++
		return &http.Response{StatusCode: upstream, Request: r, Body: io.NopCloser(strings.NewReader(payload.String()))}, nil
	})}}
	for _, denied := range []struct {
		uid    int64
		method string
		input  url.Values
		code   int
	}{
		{2, "GET", nil, http.StatusMethodNotAllowed},
		{2, "POST", url.Values{"url": {address}, "csrf": {"bad"}}, http.StatusForbidden},
		{2, "POST", url.Values{"url": {address}, "scope": {"household"}}, http.StatusForbidden},
		{2, "POST", url.Values{"url": {address, address}}, http.StatusBadRequest},
		{2, "POST", url.Values{"url": {"http://127.0.0.1/feed"}}, http.StatusNotFound},
		{2, "POST", url.Values{"url": {"https://example.org/unlisted"}}, http.StatusNotFound},
	} {
		if got := h.request(denied.uid, denied.method, path, denied.input); got.Code != denied.code {
			t.Errorf("%s %+v returned %d, want %d", denied.method, denied.input, got.Code, denied.code)
		}
	}
	if count != 0 {
		t.Fatal("a rejected preview reached the publisher")
	}

	values := url.Values{"url": {address}, "catalog_category": {"East Asia"}, "catalog_q": {"sora"}, "catalog_language": {"English"}, "catalog_unfollowed": {"1"}}
	for range cap(h.app.previewSlots) {
		h.app.previewSlots <- struct{}{}
	}
	busy := h.request(2, "POST", path, values)
	for range cap(h.app.previewSlots) {
		<-h.app.previewSlots
	}
	if busy.Code != http.StatusServiceUnavailable || count != 0 {
		t.Fatal("preview bypassed its concurrency limit", busy.Code, count)
	}
	response := h.request(2, "POST", path, values)
	body := response.Body.String()
	if response.Code != http.StatusOK || count != 1 || response.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(body, "SoraNews24 (formerly RocketNews24)") || !strings.Contains(body, "Back to suggested sources") ||
		!strings.Contains(body, `name="catalog_unfollowed" value="1"`) || !strings.Contains(body, "catalog_language=English") ||
		strings.Contains(body, "utm_source=") || strings.Count(body, "Preview story ") != 5 ||
		strings.Index(body, "Preview story 6") > strings.Index(body, "Preview story 2") {
		t.Fatalf("unexpected preview response: %d after %d publisher calls", response.Code, count)
	}
	var subscriptions, entries int
	if err := h.store.DB.QueryRow("SELECT (SELECT count(*) FROM subscriptions),(SELECT count(*) FROM entries)").Scan(&subscriptions, &entries); err != nil ||
		subscriptions != 0 || entries != 0 {
		t.Fatal("preview persisted a follow or an article", subscriptions, entries, err)
	}
	upstream = http.StatusBadGateway
	if got := h.request(2, "POST", path, values); got.Code != http.StatusBadGateway ||
		!strings.Contains(got.Body.String(), "couldn’t load the publisher’s feed") {
		t.Fatal("upstream failure did not leave a usable preview page", got.Code)
	}
	if got := h.request(1, "POST", "/account/suggestions", nil); got.Code != http.StatusSeeOther {
		t.Fatal(got.Code)
	}
	if got := h.request(2, "POST", path, values); got.Code != http.StatusNotFound || count != 2 {
		t.Fatal("disabled source reached publisher", got.Code, count)
	}
}

func TestCatalogMatchesExplicitInterestsAndUsesSkips(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "mine", false)
	// Keep language preference tied so only skip feedback can move film ahead.
	saveTestInterests(t, h.store, 2, "radio", "film")
	h.app.Catalog = []Suggestion{
		{Title: "Radio libre", URL: "https://example.org/radio", Category: "Electronics", Language: "English"},
		{Title: "Film archive", URL: "https://example.org/film", Category: "Film & TV", Language: "English"},
		{Title: "Hidden radio", URL: "https://example.org/hidden", Category: "Disabled", Language: "English"},
		{Title: "Local radio", URL: "https://example.org/local-radio", Category: localNewsCategory, Language: "English"},
		{Title: "Followed radio", URL: feed.URL, Category: "Electronics", Language: "English"},
	}
	now := time.Now().Add(-time.Second)
	for _, title := range []string{"Radio story one", "Radio story two"} {
		id := recommendationStory(t, h.store, feed.ID, 0, title, now)
		if err := h.store.SetState(t.Context(), 2, id, "skipped", true); err != nil {
			t.Fatal(err)
		}
	}
	if sources := h.request(2, http.MethodGet, "/sources", nil); sources.Code != http.StatusOK || !strings.Contains(sources.Body.String(), `are on <a href="/discover">Discover</a>`) {
		t.Fatal("the sources page does not point to Discover", sources.Code)
	}
	w := h.request(2, http.MethodGet, "/discover?language=English", nil)
	matches := w.Body.String()
	film, radio := strings.Index(matches, "Film archive"), strings.Index(matches, "Radio libre")
	// Skipping radio stories counts against radio, here enough to drop it.
	if w.Code != http.StatusOK || film < 0 || radio >= 0 && radio < film || strings.Contains(matches, "Hidden radio") ||
		strings.Contains(matches, "Local radio") || strings.Contains(matches, "Followed radio") {
		t.Fatalf("wrong source ranking or visibility: %d %d", film, radio)
	}
	if strings.Contains(h.request(3, http.MethodGet, "/discover?language=English", nil).Body.String(), "Matches “film”") {
		t.Fatal("another reader's interest profile leaked")
	}
}

func TestCatalogUsesLearnedInterests(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "mine", false)
	h.app.Catalog = []Suggestion{
		{Title: "Radio Libre", URL: "https://example.org/radio", Category: "Electronics", Language: "French"},
	}
	now := time.Now().Add(-time.Second)
	for _, title := range []string{"Radio bench project", "News from a radio club"} {
		id := recommendationStory(t, h.store, feed.ID, 0, title, now)
		if err := h.store.recordStoryVisit(t.Context(), 2, id, now); err != nil {
			t.Fatal(err)
		}
	}
	w := h.request(2, http.MethodGet, "/discover?language=French", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "From your reading about “radio”") {
		t.Fatal("discovery ignored a repeated reading topic", w.Code)
	}
	if strings.Contains(h.request(3, http.MethodGet, "/discover?language=French", nil).Body.String(), "From your reading about") {
		t.Fatal("someone else saw the reading topic")
	}
}
