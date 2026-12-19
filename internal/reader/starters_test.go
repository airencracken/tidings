// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/quick"
)

func TestStarterSchemaAndSelection(t *testing.T) {
	h := webHarness(t)
	enabled, err := h.store.CatalogCategories(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	sets := starterViews(h.app.Catalog, enabled, nil)
	if len(sets) != len(starters) {
		t.Fatal("missing collection")
	}
	seen := map[string]bool{}
	for _, v := range sets {
		if v.Available != 4 || v.Description == "" || v.Tag == "" {
			t.Fatal(v.Tag, v.Available)
		}
		for _, item := range v.Sources {
			if seen[item.URL] || item.Language != "English" || item.Title == "" {
				t.Fatal(item.Title)
			}
			seen[item.URL] = true
		}
	}
	const route = "/sources/collection"
	if w := h.request(2, "GET", "/sources", nil); w.Code != 200 || !strings.Contains(w.Body.String(), route) {
		t.Fatal("missing collection form")
	}
	set := sets[0]
	a, b := set.Sources[0], set.Sources[1]
	form := func(picks ...string) url.Values { return url.Values{"starter": {set.Tag}, "pick": picks} }
	for _, bad := range []url.Values{form(), form(a.Title, a.Title), form(a.Title, sets[1].Titles[0]), form("https://example.org"), form("bad\x00"), {"starter": {set.Tag, set.Tag}, "pick": {b.Title}}} {
		if w := h.request(2, "POST", route, bad); w.Code != 400 {
			t.Fatal(bad, w.Code)
		}
	}
	for _, key := range []string{"csrf", "scope"} {
		posted := form(b.Title)
		posted.Set(key, "household")
		if w := h.request(2, "POST", route, posted); w.Code != 403 {
			t.Fatal(key, w.Code)
		}
	}
	if _, err := h.store.DB.Exec("CREATE TRIGGER abort_follows BEFORE INSERT ON feeds WHEN NEW.title='ServeTheHome' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if w := h.request(2, "POST", route, form(a.Title, b.Title)); w.Code != 400 {
		t.Fatal("partial success", w.Code)
	}
	if feeds, err := h.store.Feeds(t.Context(), 2, false); err != nil || len(feeds) != 0 {
		t.Fatal("partial subscription", feeds, err)
	}
	if _, err := h.store.DB.Exec("DROP TRIGGER abort_follows"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.Subscribe(t.Context(), 2, []Feed{{URL: a.URL, Tags: []string{"mine"}}}, false); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		w := h.request(2, "POST", route, form(a.Title, b.Title))
		if w.Code != 303 || w.Header().Get("Location") != "/sources?notice=subscribed#your-sources" {
			t.Fatal(w.Code)
		}
		h.app.Wait()
	}
	feeds, err := h.store.Feeds(t.Context(), 2, false)
	if err != nil || len(feeds) != 2 {
		t.Fatal(feeds, err)
	}
	for _, feed := range feeds {
		if feed.URL == a.URL && !slices.Equal(feed.Tags, []string{"mine"}) || feed.URL == b.URL && !slices.Equal(feed.Tags, []string{"home lab", "personal computing"}) {
			t.Fatal(feed.Tags)
		}
	}
	if _, err := h.store.DB.Exec("DELETE FROM catalog_categories WHERE name='Personal Computing'"); err != nil {
		t.Fatal(err)
	}
	if w := h.request(3, "POST", route, form(a.Title)); w.Code != 400 {
		t.Fatal("followed a disabled category")
	}
}

func TestCatalogLanguageAndVariety(t *testing.T) {
	items := []Suggestion{
		{Title: "Radio mañana", URL: "https://a.example/rss", Language: "Spanish", Category: "Tech"},
		{Title: "Radio one", URL: "https://b.example/rss", Language: "English", Category: "Tech"},
		{Title: "Radio two", URL: "https://c.example/rss", Language: "English", Category: "Tech"},
		{Title: "Music", URL: "https://d.example/rss", Language: "English", Category: "Music"},
		{Title: "Other", URL: "https://e.example/rss", Language: "Spanish", Category: "Tech"},
	}
	enabled := map[string]bool{"Tech": true, "Music": true}
	topics := readingInterests([]string{"radio", "music"})
	// The landing page shows different subjects before second choices.
	picks := rankDirectory(items, enabled, nil, finderView{Language: "English"}, topics, directoryRanking{})
	if len(picks) != 3 || picks[0].Title != "Radio one" || picks[1].Title != "Music" {
		t.Fatal(picks)
	}
	if spanish := rankDirectory(items, enabled, nil, finderView{Language: "Spanish"}, topics, directoryRanking{}); len(spanish) != 1 || spanish[0].Title != "Radio mañana" {
		t.Fatal(spanish)
	}
	found := browseCatalog(items, enabled, nil, catalogFilter{Query: "manana", Language: "Spanish"})
	if len(found) != 1 || found[0].Count != 1 || found[0].Sources[0].Title != "Radio mañana" {
		t.Fatal(found)
	}
	if matchesCatalogTerms("daily mail", []string{"ai"}) {
		t.Fatal("matched a partial acronym")
	}
}

func TestDiscoveryUsesRealFeedOnce(t *testing.T) {
	var calls int
	f := &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{Request: r, StatusCode: 200, Body: io.NopCloser(strings.NewReader(rssFixture))}, nil
	})}}
	result := f.interestFeed(t.Context(), "https://example.org/feed")
	if calls != 1 || len(result.Headlines) == 0 || result.Title != "A & B" {
		t.Fatal(result, calls)
	}
	base, _ := url.Parse("https://example.org/notes/")
	feeds, err := discoverLinks(`<base href="/blog/"><a href="rss.xml">RSS</a><a href="rss.xml"></a><a href="//other.example/feed"></a><a href="/comments/feed/"></a><a href="javascript:alert(1)"></a><link rel="alternate" type="application/atom+xml" href="atom.xml">`, base)
	if err != nil || len(feeds) != 2 || feeds[0].URL != "https://example.org/blog/atom.xml" || feeds[1].URL != "https://example.org/blog/rss.xml" {
		t.Fatal(feeds, err)
	}
	if err := quick.Check(func(n uint8) bool {
		body := strings.Repeat(`<a href="/feed/">feed</a>`, int(n)+1)
		got, err := discoverLinks(body, base)
		return err == nil && len(got) == 1 && got[0].URL == "https://example.org/feed/"
	}, nil); err != nil {
		t.Fatal(err)
	}
}

// A site that offers only a JSON Feed is found by its alternate link, and
// other JSON documents are not.
func TestDiscoverJSONFeedLinks(t *testing.T) {
	t.Parallel()
	base, _ := url.Parse("https://example.org/blog/")
	feeds, err := discoverLinks(`<link rel="alternate" type="application/feed+json" title="JSON Feed" href="feed.json"><link rel="alternate" type="application/json" href="/wp-json/wp/v2/posts"><link rel="alternate" type="Application/Feed+JSON; charset=utf-8" href="/other.json">`, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(feeds) != 2 || feeds[0].URL != "https://example.org/blog/feed.json" || feeds[0].Title != "JSON Feed" || feeds[1].URL != "https://example.org/other.json" {
		t.Fatalf("JSON Feed links: %+v", feeds)
	}
}
