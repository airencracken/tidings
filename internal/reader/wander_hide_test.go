// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// hideForms are the Hide buttons of a page, as what each would send.
func hideForms(body string) (forms []url.Values, anchors []string) {
	for _, m := range regexp.MustCompile(`action="/wander/hide(#leg-\d+)?">(?s:.*?)name="from" value="([^"]*)"(?s:.*?)name="site" value="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		forms = append(forms, url.Values{"from": {html.UnescapeString(m[2])}, "site": {m[3]}})
		anchors = append(anchors, m[1])
	}
	return forms, anchors
}

// Hiding a site goes straight on to the next one, for that member alone, and
// bringing it back undoes it.
func TestHidingASiteMovesOn(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t)
	sites, _ := walk(t, h, 2)
	theirs, _ := walk(t, h, 3)
	forms, _ := hideForms(h.request(2, "GET", "/wander?day=2026-12-31&step=5", nil).Body.String())
	if len(forms) != 1 || forms[0].Get("site") != sites[5] {
		t.Fatal(forms)
	}
	for range 2 { // Pressing it twice is no error.
		w := h.request(2, "POST", "/wander/hide", forms[0])
		if w.Code != http.StatusSeeOther {
			t.Fatal(w.Code, w.Body.String())
		}
		body := h.request(2, "GET", w.Header().Get("Location"), nil).Body.String()
		if got := wanderedTo.FindStringSubmatch(body); got == nil || got[1] != sites[6] || !strings.Contains(body, "will not show you that site again") || !strings.Contains(body, "Sites you turned down (1)") {
			t.Fatal("hiding went to", got, w.Header().Get("Location"))
		}
	}
	want := slices.Delete(slices.Clone(sites), 5, 6)
	if got, _ := walk(t, h, 2); !slices.Equal(got, want) {
		t.Fatal("the walk changed in other ways", got, want)
	}
	if got, _ := walk(t, h, 3); !slices.Equal(got, theirs) {
		t.Fatal("one member's choice changed another's walk")
	}

	// Back it comes, while looking at the one after it.
	here := "/wander?day=2026-12-31&site=" + sites[6] + "&step=5"
	w := h.request(2, "POST", "/wander/show", url.Values{"site": {sites[5]}, "from": {here}})
	body := h.request(2, "GET", w.Header().Get("Location"), nil).Body.String()
	if got := wanderedTo.FindStringSubmatch(body); w.Code != http.StatusSeeOther || got == nil || got[1] != sites[6] || strings.Contains(body, "Sites you turned down") {
		t.Fatal(w.Code, got)
	}
	next := html.UnescapeString(regexp.MustCompile(`href="([^"]+)" data-wander-next`).FindStringSubmatch(body)[1])
	if got := wanderedTo.FindStringSubmatch(h.request(2, "GET", next, nil).Body.String()); got[1] != sites[7] {
		t.Fatal("Another repeated or skipped a site:", got[1])
	}
	if got, _ := walk(t, h, 2); !slices.Equal(got, sites) {
		t.Fatal("bringing it back did not restore the walk")
	}
}

// On a trail, hiding a site steps back to the one before it, which no longer
// offers it.
func TestHidingASiteStepsBackOnATrail(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t, smallSite("hub", "site01.example", "site02.example"))
	for _, start := range []string{"/wander/hub.example?trail=hub.example,site01.example", "/wander?day=2026-12-31&step=3&trail=hub.example,site01.example"} {
		forms, anchors := hideForms(h.request(2, "GET", start, nil).Body.String())
		if len(forms) != 2 || forms[1].Get("site") != "site01.example" || anchors[0] != "" || anchors[1] != "#leg-1" {
			t.Fatal(start, forms, anchors)
		}
		w := h.request(2, "POST", "/wander/hide", forms[1])
		to := w.Header().Get("Location")
		body := h.request(2, "GET", to, nil).Body.String()
		if !strings.Contains(to, "trail=hub.example&") || strings.Contains(body, `id="leg-2"`) || strings.Contains(body, "The site01") || !strings.Contains(body, "The site02") || !strings.Contains(body, "Sites you turned down (1)") {
			t.Fatal(start, "led to", to)
		}
		// An old address to it still opens, and says so.
		if old := h.request(2, "GET", start, nil).Body.String(); !strings.Contains(old, "You turned this site down") {
			t.Fatal("a hidden site does not say so")
		}
		if w := h.request(2, "POST", "/wander/show", url.Values{"site": {"site01.example"}, "from": {to}}); w.Code != http.StatusSeeOther {
			t.Fatal(w.Code)
		}
		// The first site leaves no trail, so the walk goes on.
		w = h.request(2, "POST", "/wander/hide", forms[0])
		if to := w.Header().Get("Location"); !strings.HasPrefix(to, "/wander?") || strings.Contains(to, "trail=") {
			t.Fatal(start, "led to", to)
		}
		h.request(2, "POST", "/wander/show", url.Values{"site": {"hub.example"}})
	}
}

func TestHidingASiteRefusesBadForms(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t)
	for _, path := range []string{"/wander/hide", "/wander/show"} {
		for _, bad := range []url.Values{{}, {"site": {""}}, {"site": {"site01.example", "site02.example"}}, {"site": {"nowhere.example"}}, {"site": {"' OR 1=1 --"}}, {"site": {strings.Repeat("a", 5000)}}} {
			if w := h.request(2, "POST", path, bad); w.Code != http.StatusBadRequest {
				t.Errorf("%s %v: %d", path, bad, w.Code)
			}
		}
		if w := h.request(2, "POST", path, url.Values{"site": {"site01.example"}, "csrf": {"bogus"}}); w.Code != http.StatusForbidden {
			t.Errorf("%s accepted a forged form: %d", path, w.Code)
		}
		if w := h.request(0, "POST", path, url.Values{"site": {"site01.example"}}); w.Code == http.StatusOK {
			t.Errorf("%s answered someone signed out", path)
		}
	}
	var n int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM frontpage_hidden").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	w := h.request(2, "POST", "/wander/hide", url.Values{"site": {"site01.example"}, "from": {"https://evil.example/wander"}})
	if to := w.Header().Get("Location"); to != "/wander?notice=wander-hidden" {
		t.Fatal("led to", to)
	}
	tasteExec(t, h.store, "CREATE TRIGGER no_hiding BEFORE INSERT ON frontpage_hidden BEGIN SELECT RAISE(ABORT,'injected'); END")
	if w := h.request(2, "POST", "/wander/hide", url.Values{"site": {"site02.example"}}); w.Code != http.StatusInternalServerError {
		t.Fatal("a failed choice looked saved:", w.Code)
	}
}
