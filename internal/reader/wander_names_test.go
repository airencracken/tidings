// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"time"

	"github.com/airencracken/tidings/internal/names"
)

func titledSite(name string, small bool, titles ...string) *webSite {
	s := &webSite{Site: name, Title: "Notes of " + name, URL: "https://" + name + "/", Feed: "https://" + name + "/feed", Small: small}
	for i, title := range titles {
		s.Stories = append(s.Stories, webStory{title, fmt.Sprintf("https://%s/%d", name, i)})
	}
	return s
}

func shownSites(page string, sites []*webSite) (shown []string) {
	for _, s := range sites {
		if strings.Contains(page, `href="/wander/`+s.Site+`"`) {
			shown = append(shown, s.Site)
		}
	}
	return shown
}

// A name in the news leads to small sites that write about it, and to their
// trails, without contacting them.
func TestNamesLeadToSmallSites(t *testing.T) {
	t.Parallel()
	h, _ := nameWorld(t)
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Error("contacted", r.URL)
		return nil, http.ErrServerClosed
	})
	sites := []*webSite{
		titledSite("tea-walks.org", true, "Nothing here", "Three days in Osaka <b>", "Back to Osaka"),
		titledSite("big-paper.com", false, "Osaka votes"),
		titledSite("lower-case.org", true, "the osakan way"),
		titledSite("part-word.org", true, "Osakans at home"),
	}
	h.app.smallWeb = func() (*smallWeb, error) { return newSmallWeb(sites), nil }
	followed := follow(t, h, 2, "Osaka")
	for _, path := range []string{"/news", followed} {
		page := shelfTitles(t, h, 2, path)
		if got := shownSites(page, sites); !slices.Equal(got, []string{"tea-walks.org"}) {
			t.Error(path, got)
		}
		if !strings.Contains(page, `<a href="https://tea-walks.org/1" target="_blank" rel="noopener noreferrer">Three days in Osaka &lt;b&gt;</a>`) || strings.Contains(page, "Back to Osaka") || strings.Contains(page, "Nothing here") {
			t.Error(path, "does not show one page that names it")
		}
	}
	if w := h.request(2, "GET", "/wander/tea-walks.org", nil); w.Code != http.StatusOK {
		t.Error("the trail is not there", w.Code)
	}

	// Muted topics apply, for that member alone.
	if w := h.request(2, "POST", "/interests/mute", url.Values{"topic": {"three days"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if page := shelfTitles(t, h, 2, followed); strings.Contains(page, "Three days") || !strings.Contains(page, "Back to Osaka") {
		t.Error("a muted page is shown, or the other one is not")
	}
	// So does turning the site down.
	if w := h.request(2, "POST", "/wander/hide", url.Values{"site": {"tea-walks.org"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if page := shelfTitles(t, h, 2, followed); strings.Contains(page, "From small sites") {
		t.Error("a site they turned down is shown")
	}
	if page := shelfTitles(t, h, 3, follow(t, h, 3, "Osaka")); !strings.Contains(page, "Three days in Osaka") {
		t.Error("one member's choices changed another's page")
	}
	// A site they follow is among their sources, not here.
	if err := h.store.Subscribe(t.Context(), 3, []Feed{{URL: "https://tea-walks.org/feed"}}, false); err != nil {
		t.Fatal(err)
	}
	if page := shelfTitles(t, h, 3, follow(t, h, 3, "Osaka")); strings.Contains(page, "From small sites") {
		t.Error("a site they follow is shown")
	}
}

func TestSmallPagesTakeTurns(t *testing.T) {
	t.Parallel()
	var sites []*webSite
	for i := range 20 {
		sites = append(sites, titledSite(fmt.Sprintf("site%02d.org", i), true, "Osaka", "Osaka again"))
	}
	web := newSmallWeb(sites)
	reader := webReader{muted: func(lookStory) bool { return false }}
	first := map[string]bool{}
	for day := range 30 {
		date := time.Date(2026, 1, 1+day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		got := pagesNaming(web.smallPages(2, date, reader), "Osaka")
		if len(got) != smallPagesShown || got[0].Site == got[1].Site || got[1].Site == got[2].Site {
			t.Fatal(date, got)
		}
		first[got[0].Site.Site] = true
	}
	if len(first) < 10 {
		t.Error("the same sites come first every day:", len(first))
	}
	property := func(title, name string) bool {
		got := pagesNaming([]smallPage{{webStory{Title: title}, sites[0]}}, name)
		return (len(got) == 1) == (names.Locate(title, name) >= 0)
	}
	if err := quick.Check(property, nil); err != nil {
		t.Error(err)
	}
}

func TestNamesPageWithoutTheSmallWeb(t *testing.T) {
	t.Parallel()
	h, _ := nameWorld(t)
	path := follow(t, h, 2, "Osaka")
	h.app.smallWeb = func() (*smallWeb, error) { return nil, os.ErrInvalid }
	for _, p := range []string{"/news", path} {
		if w := h.request(2, "GET", p, nil); w.Code != http.StatusInternalServerError {
			t.Error(p, w.Code)
		}
	}
}
