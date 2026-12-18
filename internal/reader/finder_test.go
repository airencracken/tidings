// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFinderRoutesAndPrivacy(t *testing.T) {
	h := webHarness(t)
	var calls atomic.Int32
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return interestResponse(r, 200, rssFixture), nil
	})
	for _, path := range []string{"/discover", "/discover?q=photography", "/discover?language=Spanish&q=Tech", "/discover?language=&q=photography"} {
		if w := h.request(0, "GET", path, nil); w.Code == 200 {
			t.Fatal("anonymous access", path)
		}
		w := h.request(2, "GET", path, nil)
		text := w.Body.String()
		if w.Code != 200 || !strings.Contains(text, "/discover/compare") || !strings.Contains(text, "Search directory") {
			t.Fatal(path, w.Code)
		}
		if path == "/discover?q=photography" && (!strings.Contains(text, "Photography Life") || strings.Contains(text, "Photolari")) {
			t.Fatal("wrong default language")
		}
		if strings.Contains(path, "Spanish") && (!strings.Contains(text, "Xataka") || strings.Contains(text, "Ars Technica")) {
			t.Fatal("incorrect language filter")
		}
	}
	for _, path := range []string{"/discover?language=French&language=Spanish", "/discover?language=invalid", "/discover?q=%00", "/discover?q=one&q=two", "/discover?like=bad", "/discover?like=-1", "/discover?like=13&q=test", "/discover?scope=household"} {
		if w := h.request(2, "GET", path, nil); w.Code != 400 {
			t.Fatal(path, w.Code)
		}
	}
	for _, path := range []string{"/discover/compare", "/discover/follow", "/sources/collection"} {
		if w := h.request(2, "POST", path, url.Values{"csrf": {"bogus"}}); w.Code != 403 {
			t.Fatal(path, w.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("contacted publishers without a preview request")
	}
}

func TestFinderSimilarSourceScope(t *testing.T) {
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "art", false)
	story := repeatStory("night", "Light in the evening", time.Now().Unix())
	story.Topics = []string{"Photography"}
	applyRepeatStories(t, h.store, feed, story)
	path := fmt.Sprintf("/discover?like=%d", feed.ID)
	w := h.request(2, "GET", path, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Photography Life") || !strings.Contains(w.Body.String(), "More like art") {
		t.Fatal("no results from the publisher labels", w.Code)
	}
	spanish := h.request(2, "GET", path+"&language=Spanish", nil)
	if spanish.Code != 200 || !strings.Contains(spanish.Body.String(), fmt.Sprintf(`name="like" value="%d"`, feed.ID)) || strings.Contains(spanish.Body.String(), "Photography Life") {
		t.Fatal("language change lost the similar-source filter")
	}
	if denied := h.request(3, "GET", path, nil); denied.Code != 404 || strings.Contains(denied.Body.String(), "More like art") {
		t.Fatal("private subscription disclosed", denied.Code)
	}
}

func TestFinderCompareFollowAndRollback(t *testing.T) {
	h := webHarness(t)
	var calls atomic.Int32
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if strings.HasPrefix(r.URL.Host, "broken.") {
			return interestResponse(r, 404, ""), nil
		}
		return interestResponse(r, 200, rssFixture), nil
	})
	const compare, follow = "/discover/compare", "/discover/follow"
	first, second := h.app.Catalog[0], h.app.Catalog[1]
	values := func() url.Values { return url.Values{"pick": {first.URL, second.URL}} }
	for _, form := range []url.Values{nil, {"pick": {first.URL, first.URL}}, {"pick": {"https://offlist.example/rss"}}, {"pick": {first.URL}, "scope": {"household"}}, {"website": {"1"}, "sites": {"example.org\nfile:///tmp/test"}}, {"website": {"1"}, "sites": {"example.org\nhttps://example.org:9090"}}, {"website": {"1"}, "sites": {strings.Repeat("example.org\n", 7)}}} {
		if got := h.request(2, "POST", compare, form); got.Code != 400 {
			t.Fatal(form, got.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid batch queried a publisher")
	}
	w := h.request(2, "POST", compare, values())
	if w.Code != 200 || calls.Load() != 2 || strings.Count(w.Body.String(), `name="pick"`) != 2 || !strings.Contains(w.Body.String(), "A good story") {
		t.Fatal(w.Code, calls.Load())
	}
	site := h.request(2, "POST", compare, url.Values{"website": {"1"}, "sites": {"one.example.org\nbroken.example.org"}})
	if site.Code != 200 || !strings.Contains(site.Body.String(), "No recent stories found") || !strings.Contains(site.Body.String(), "A good story") || strings.Count(site.Body.String(), `name="pick"`) != 1 {
		t.Fatal("partial website results lost", site.Code)
	}
	if got, err := h.store.Feeds(t.Context(), 2, false); err != nil || len(got) != 0 {
		t.Fatal("preview created a subscription", err)
	}
	if _, err := h.store.DB.Exec("CREATE TRIGGER fail_selected BEFORE INSERT ON feeds WHEN (SELECT count(*) FROM feeds) > 0 BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if w := h.request(2, "POST", follow, values()); w.Code != 400 || strings.Contains(w.Body.String(), "injected") {
		t.Fatal("batch did not fail", w.Code)
	}
	if got, err := h.store.Feeds(t.Context(), 2, false); err != nil || len(got) != 0 {
		t.Fatal("partially followed", err)
	}
	if _, err := h.store.DB.Exec("DROP TRIGGER fail_selected"); err != nil {
		t.Fatal(err)
	}
	form := values()
	form.Set("tags", "Weekend, tools")
	if w := h.request(2, "POST", follow, form); w.Code != 303 || !strings.Contains(w.Header().Get("Location"), "feeds-followed") {
		t.Fatal(w.Code)
	}
	h.app.Wait()
	feeds, err := h.store.Feeds(t.Context(), 2, false)
	if err != nil || len(feeds) != 2 || !slices.Equal(feeds[0].Tags, []string{"weekend", "tools"}) {
		t.Fatal(feeds, err)
	}
	if body := h.request(2, "GET", "/discover?q=AI", nil).Body.String(); strings.Contains(body, `value="`+first.URL+`"`) {
		t.Fatal("recommended a followed feed")
	}
	if _, err := h.store.DB.Exec("DELETE FROM catalog_categories WHERE name='AI'"); err != nil {
		t.Fatal(err)
	}
	if w := h.request(3, "POST", follow, values()); w.Code != 400 {
		t.Fatal("disabled sources accepted")
	}
}

func TestFinderNextPageAndSimilarUntagged(t *testing.T) {
	h := webHarness(t)
	for _, bad := range []string{"page=0", "page=01", "page=1&page=2", "page=9223372036854775808", "page=-1"} {
		if w := h.request(2, "GET", "/discover?"+bad, nil); w.Code != 400 {
			t.Fatal("accepted", bad)
		}
	}
	path := "/discover?q=photography&language=English"
	first := h.request(2, "GET", path, nil).Body.String()
	if !strings.Contains(first, "/discover?language=English&amp;page=2&amp;q=photography#find-title") || strings.Count(first, `name="pick"`) != 12 {
		t.Fatal("incomplete first page")
	}
	second := h.request(2, "GET", path+"&page=2", nil).Body.String()
	if !strings.Contains(second, ">Previous</a>") || !strings.Contains(second, `name="pick"`) {
		t.Fatal("no more results")
	}
	feed := recommendationSource(t, h.store, 2, "test", false)
	for _, title := range []string{"Photography at night", "Travel photography guide"} {
		recommendationStory(t, h.store, feed.ID, 0, title, time.Now())
	}
	like := fmt.Sprintf("/discover?like=%d", feed.ID)
	detail := h.request(2, "GET", fmt.Sprintf("/source/%d", feed.ID), nil)
	if !strings.Contains(detail.Body.String(), like) {
		t.Fatal("no way to discover similar sources")
	}
	if w := h.request(2, "GET", like, nil); !strings.Contains(w.Body.String(), "Photography Life") {
		t.Fatal("missed recurring untagged subject")
	}
}

// For every subset of followed publishers, enabled categories and languages,
// filtering must preserve the order of all remaining search results.
func TestFinderFilterProperties(t *testing.T) {
	catalog := []Suggestion{
		{Title: "Radio", Category: "Music", Language: "English", URL: "https://one.example/rss"},
		{Title: "Radio Madrid", Category: "Music", Language: "Spanish", URL: "https://two.example/rss"},
		{Title: "Community radio", Category: "News", Language: "English", URL: "https://three.example/rss"},
		{Title: "Radio Barcelona", Category: "News", Language: "Spanish", URL: "https://four.example/rss"},
	}
	topics := readingInterests([]string{"radio"})
	view := finderView{Query: "radio"}
	all := rankDirectory(catalog, map[string]bool{"Music": true, "News": true}, nil, view, topics, directoryRanking{})
	if len(all) != len(catalog) {
		t.Fatal("incomplete baseline")
	}
	for mask := 0; mask < 1<<len(catalog); mask++ {
		followed := map[string]bool{}
		for i, item := range catalog {
			followed[item.URL] = mask&(1<<i) != 0
		}
		for flags := 0; flags < 4; flags++ {
			enabled := map[string]bool{"Music": flags&1 != 0, "News": flags&2 != 0}
			for _, language := range []string{"", "English", "Spanish"} {
				view.Language = language
				var want []string
				for _, m := range all {
					if !followed[m.URL] && enabled[m.Category] && (language == "" || language == m.Language) {
						want = append(want, m.URL)
					}
				}
				var got []string
				for _, m := range rankDirectory(catalog, enabled, followed, view, topics, directoryRanking{}) {
					got = append(got, m.URL)
				}
				if !slices.Equal(want, got) {
					t.Fatalf("followed=%d categories=%d language=%q: got %v want %v", mask, flags, language, got, want)
				}
			}
		}
	}
}
