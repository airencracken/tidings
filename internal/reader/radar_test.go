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

func TestRadarPrivacyAndRanking(t *testing.T) {
	h := webHarness(t)
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Error("unexpected request")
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
		if _, err := h.store.DB.Exec("UPDATE feeds SET url=? WHERE id=?", f.URL, f.ID); err != nil {
			t.Fatal(err)
		}
		story := repeatStory(host, "Notes from "+host, now-int64(i))
		story.URL = "https://" + host + "/notes"
		story.BodyHTML = `<a href="https://world-example.org/lenses?utm_source=test#part"><strong>Vintage</strong> lenses</a><a href="https://world-example.org/lenses">Duplicate link</a><a href="https://solo.` + host + `/stuff">Same domain</a>`
		if i == 0 {
			story.BodyHTML += `<a href="https://unique-example.org/post">Another interesting article</a>`
		}
		applyRepeatStories(t, h.store, f, story)
		if i == 1 {
			if err := h.store.SetState(t.Context(), uid, repeatID(t, h.store, f, host), "saved", true); err != nil {
				t.Fatal(err)
			}
		}
	}
	get := func(path string) string {
		w := h.request(2, "GET", path, nil)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	page := get("/radar")
	for _, b := range []string{"2 publishers", "2 stories", "Vintage lenses", "Check for feed", "1 saved"} {
		if !strings.Contains(page, b) {
			t.Error("missing", b)
		}
	}
	for _, b := range []string{"private.org", "utm_source=test", "Same domain", "Duplicate link"} {
		if strings.Contains(page, b) {
			t.Error("unexpected", b)
		}
	}
	if strings.Index(page, "Vintage lenses") >= strings.Index(page, "Another interesting article") {
		t.Error("ranking")
	}
	if saved := get("/radar?saved=1"); strings.Contains(saved, "unique-example.org") || !strings.Contains(saved, "1 publisher") {
		t.Error("wrong saved filter")
	}
	if strings.Contains(get("/radar?q=lenses"), "unique-example.org") {
		t.Error("wrong keyword")
	}
	if sites := get("/radar?view=sites"); strings.Count(sites, `name="pick"`) != 2 || !strings.Contains(sites, "Compare feeds") {
		t.Fatal("could not select sites")
	}
	if err := h.store.addMutedKeyword(t.Context(), 2, "one", false, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	if muted := get("/radar"); strings.Contains(muted, "unique-example.org") || !strings.Contains(muted, "1 publisher") {
		t.Fatal("mute not applied")
	}

	if err := h.store.Subscribe(t.Context(), 2, []Feed{{URL: "https://world-example.org/feed", Title: "Existing"}}, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(get("/radar?view=sites"), "world-example.org") {
		t.Error("recommended existing domain")
	}
	if h.request(0, "GET", "/radar", nil).Code == 200 {
		t.Fatal("anonymous access")
	}
	for _, bad := range []string{"?days=90", "?q=%00", "?saved=0", "?view=sites&view=links", "?uid=3"} {
		if h.request(2, "GET", "/radar"+bad, nil).Code != 400 {
			t.Error(bad)
		}
	}
}

func TestRadarBoundedLinks(t *testing.T) {
	for n := 0; n < 80; n++ {
		body := `<a href="file:///dev/null">Invalid</a><a href="javascript:void(0)">Unsafe</a><a href="https://out-example.org/unsubscribe">Settings</a>` + strings.Repeat(`<a href="https://out-example.org/post">Visible</a>`, n)
		links := outboundLinks("https://source.org", "Example", body, "source.org")
		if len(links) != min(n, 16) {
			t.Fatal(n, len(links))
		}
		for _, c := range links {
			if c.URL != "https://out-example.org/post" {
				t.Fatal(c.URL)
			}
		}
	}
}

func TestRadarSiteComparison(t *testing.T) {
	h := webHarness(t)
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return interestResponse(r, 200, rssFixture), nil
	})
	form := url.Values{"website": {"1"}, "pick": {"https://site-one.org/blog", "https://site-two.org/news"}}
	preview := h.request(2, "POST", "/discover/compare", form)
	if preview.Code != 200 || strings.Count(preview.Body.String(), `name="pick"`) != 2 {
		t.Fatal("failed comparison", preview.Code)
	}
	form.Set("sites", "https://another.org")
	if h.request(2, "POST", "/discover/compare", form).Code != 400 {
		t.Fatal("mixed picks and pasted URLs")
	}
}
