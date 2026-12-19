// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The Discover landing page gathers what used to be spread across pages:
// sources picked from reading, the sites the reader's sources cite, the
// collections and the way to local news. It contacts no publisher.
func TestDiscoverLandingGathersEveryWayToFind(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Error("the landing page contacted", r.URL)
		return nil, fmt.Errorf("network")
	})
	now := time.Now().Unix()
	for i, host := range []string{"one.org", "two.org", "private.org"} {
		uid := int64(2)
		if i == 2 {
			uid = 3
		}
		f := recommendationSource(t, h.store, uid, host, false)
		f.URL = "https://" + host + "/feed"
		tasteExec(t, h.store, "UPDATE feeds SET url=? WHERE id=?", f.URL, f.ID)
		story := repeatStory(host, "Notes from "+host, now-int64(i))
		story.URL = "https://" + host + "/notes"
		story.BodyHTML = `<a href="https://cited-example.org/lenses">Vintage lenses compared</a>`
		if i == 2 {
			story.BodyHTML = `<a href="https://secret-example.org/diary">A private find</a>`
		}
		applyRepeatStories(t, h.store, f, story)
	}
	body := h.request(2, "GET", "/discover", nil).Body.String()
	cited := strings.SplitN(body, `id="cited-title"`, 2)
	if len(cited) != 2 {
		t.Fatal("no cited sites on the landing page")
	}
	section := strings.SplitN(cited[1], "</section>", 2)[0]
	for _, want := range []string{"cited-example.org", "Cited by 2 sources in 2 stories", "“Vintage lenses compared”", `name="sites" value="https://cited-example.org/lenses"`, `name="website" value="1"`, `action="/discover/compare"`, `/radar?view=sites&amp;days=30`} {
		if !strings.Contains(section, want) {
			t.Errorf("cited sites lack %q", want)
		}
	}
	if strings.Contains(body, "secret-example.org") {
		t.Fatal("member 2 saw a site cited only in member 3's sources")
	}
	more := strings.SplitN(body, `id="more-title"`, 2)
	if len(more) != 2 {
		t.Fatal("no collections or local news on the landing page")
	}
	for _, set := range starters {
		if !strings.Contains(more[1], "/discover?q="+strings.ReplaceAll(url.QueryEscape(set.Tag), "+", "&#43;")) {
			t.Errorf("collection %q missing", set.Tag)
		}
	}
	if !strings.Contains(more[1], "catalog_category=Local&#43;News") {
		t.Error("no way to local news")
	}

	// The extras belong to the landing page only.
	for _, path := range []string{"/discover?q=lenses", "/discover?page=2"} {
		w := h.request(2, "GET", path, nil)
		if w.Code != 200 || strings.Contains(w.Body.String(), `id="cited-title"`) || strings.Contains(w.Body.String(), `id="more-title"`) {
			t.Errorf("%s: %d, showed landing extras", path, w.Code)
		}
	}
	// A reader whose sources cite nothing gets no empty section.
	if strings.Contains(h.request(1, "GET", "/discover", nil).Body.String(), `id="cited-title"`) {
		t.Error("an empty cited section")
	}
}

// Checking a cited site posts the same form a pasted address does.
func TestDiscoverCitedSiteChecksForAFeed(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	var asked []string
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.Host)
		return interestResponse(r, 200, rssFixture), nil
	})
	w := h.request(2, "POST", "/discover/compare", url.Values{"website": {"1"}, "sites": {"https://cited-example.org/lenses"}})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `name="pick"`) {
		t.Fatal("checking a cited site found no feed", w.Code)
	}
	for _, host := range asked {
		if host != "cited-example.org" {
			t.Errorf("contacted %s", host)
		}
	}
}
