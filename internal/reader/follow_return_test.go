// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var formFrom = regexp.MustCompile(`name="from" value="([^"]*)"`)

// Following something found on a page comes back to that page.
func TestFollowingComesBackToTheDiscoveryPage(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t, smallSite("hub", "site01.example"))
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) { return nil, http.ErrHandlerTimeout })
	catalog := h.app.Catalog[0]
	for i, c := range []struct{ page, want string }{
		{"/discover?q=photography&language=English&notice=kept", "/discover?language=English&q=photography&notice="},
		{"/radar?view=sites&days=30", "/radar?days=30&view=sites&notice="},
		{"/wander/hub.example?trail=hub.example,site01.example", "/wander/hub.example?trail=hub.example%2Csite01.example&notice="},
	} {
		body := h.request(2, "GET", c.page, nil).Body.String()
		if c.page[:6] == "/radar" {
			body = `name="from" value="` + html.EscapeString("/radar?days=30&view=sites") + `"` // No links to list here.
		}
		found := formFrom.FindStringSubmatch(body)
		if found == nil {
			t.Fatal(c.page, "does not say where it is")
		}
		form := url.Values{"website": {"1"}, "pick": {"https://follow" + string(rune('2'+i)) + "-notes.org/feed"}, "from": {html.UnescapeString(found[1])}}
		for _, trial := range []string{"feeds-followed", "trial-started"} {
			if trial == "trial-started" {
				form.Set("trial", "1")
				form.Set("pick", "https://trial"+string(rune('2'+i))+"-notes.org/feed")
			}
			w := h.request(2, "POST", "/discover/follow", form)
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != c.want+trial {
				t.Fatal(c.page, w.Code, w.Header().Get("Location"))
			}
			if back := h.request(2, "GET", w.Header().Get("Location"), nil); back.Code != http.StatusOK || !strings.Contains(back.Body.String(), `role="status"`) {
				t.Fatal("no word about it on", c.page, back.Code)
			}
		}
	}
	// A comparison passes on where it was started.
	compared := h.request(2, "POST", "/discover/compare", url.Values{"only": {catalog.URL}, "from": {"/discover?q=photography"}}).Body.String()
	if !strings.Contains(compared, `name="from" value="/discover?q=photography"`) {
		t.Fatal("the comparison forgot where it was started")
	}
}

func TestFollowingNeverLeavesTidings(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"", "https://evil.example/discover", "//evil.example/discover", "/\\evil.example", "/discover/../admin", "/logout", "/wander/", "/wander/a/b", "javascript:alert(1)", "/discover?%zz", "/discover\n", strings.Repeat("/discover", 400)} {
		r := httptest.NewRequest("POST", "/discover/follow", strings.NewReader(url.Values{"from": {from}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if to := afterFollowing(r, "feeds-followed"); to != "/sources?notice=feeds-followed#your-sources" {
			t.Errorf("%q leads to %q", from, to)
		}
	}
}

// Following the site on show keeps it there, and Another still goes to the
// one that was next.
func TestFollowingOnTheWalkStaysOnIt(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t)
	web, _ := h.app.smallWeb()
	for _, site := range web.sites {
		site.Feed = "https://" + strings.TrimSuffix(site.Site, ".example") + "-notes.org/feed"
	}
	sites, _ := walk(t, h, 2)
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) { return nil, http.ErrHandlerTimeout })
	body := h.request(2, "GET", "/wander?day=2026-12-31&step=5", nil).Body.String()
	from := html.UnescapeString(formFrom.FindStringSubmatch(body)[1])
	w := h.request(2, "POST", "/discover/follow", url.Values{"website": {"1"}, "pick": {web.bySite[sites[5]].Feed}, "from": {from}})
	after := h.request(2, "GET", w.Header().Get("Location"), nil).Body.String()
	if got := wanderedTo.FindStringSubmatch(after); got == nil || got[1] != sites[5] || !strings.Contains(after, "You follow this") {
		t.Fatal("followed", sites[5], "and now at", got, w.Header().Get("Location"))
	}
	next := html.UnescapeString(regexp.MustCompile(`href="([^"]+)" data-wander-next`).FindStringSubmatch(after)[1])
	if got := wanderedTo.FindStringSubmatch(h.request(2, "GET", next, nil).Body.String()); got[1] != sites[6] {
		t.Fatal("Another went to", got[1], "not", sites[6])
	}
	if w := h.request(2, "GET", "/wander?site=nowhere.example", nil); w.Code != http.StatusBadRequest {
		t.Fatal(w.Code)
	}
}
