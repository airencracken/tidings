// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

func smallSite(name string, recommends ...string) *webSite {
	return &webSite{Site: name + ".example", Title: "The " + name, URL: "https://" + name + ".example/", Feed: "https://" + name + ".example/feed", Small: true,
		Stories: []webStory{{"A page from " + name, "https://" + name + ".example/1"}}, Recommends: recommends}
}

// wanderHarness is a map of forty small sites and one big one.
func wanderHarness(t *testing.T, more ...*webSite) *harness {
	t.Helper()
	h := webHarness(t)
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Error("wandering contacted", r.URL)
		return nil, errors.New("network")
	})
	sites := []*webSite{{Site: "big.example", Title: "Big Paper", URL: "https://big.example/", Feed: "https://big.example/feed", Stories: []webStory{{"Front page", "https://big.example/1"}}, Mentions: []string{"site01.example"}}}
	for i := range 40 {
		sites = append(sites, smallSite(fmt.Sprintf("site%02d", i)))
	}
	web := newSmallWeb(append(sites, more...))
	h.app.smallWeb = func() (*smallWeb, error) { return web, nil }
	return h
}

var wanderedTo = regexp.MustCompile(`id="leg-1">(?s:.*?)</strong> · ([^<]+)</p>`)

// walk presses Another until the end and returns the sites it passed.
func walk(t *testing.T, h *harness, uid int64) (sites, pages []string) {
	t.Helper()
	next := "/wander?day=2026-12-31"
	for next != "" {
		w := h.request(uid, "GET", next, nil)
		body := w.Body.String()
		found := wanderedTo.FindStringSubmatch(body)
		if w.Code != http.StatusOK || found == nil || len(sites) > 200 {
			t.Fatal(next, w.Code, len(sites))
		}
		sites, pages = append(sites, found[1]), append(pages, body)
		next = ""
		if m := regexp.MustCompile(`href="([^"]+)" data-wander-next`).FindStringSubmatch(body); m != nil {
			next = html.UnescapeString(m[1])
		}
	}
	return sites, pages
}

func TestWanderPassesEverySmallSiteOnce(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t)
	mine, _ := walk(t, h, 2)
	seen := map[string]bool{}
	for _, s := range mine {
		if seen[s] || s == "big.example" {
			t.Fatal("repeated or not small:", s)
		}
		seen[s] = true
	}
	if len(seen) != 40 {
		t.Fatal(len(seen))
	}
	if again, _ := walk(t, h, 2); strings.Join(again, " ") != strings.Join(mine, " ") {
		t.Fatal("going back would show other sites")
	}
	if theirs, _ := walk(t, h, 3); strings.Join(theirs, " ") == strings.Join(mine, " ") {
		t.Fatal("two members got the same walk")
	}
	if body := h.request(2, "GET", "/wander?day=2026-12-31&step=40", nil).Body.String(); !strings.Contains(body, "That’s everything for today") {
		t.Fatal("no end to the walk")
	}
}

// What a member follows, saves, mutes and turned down shapes the walk.
func TestWanderKnowsTheReader(t *testing.T) {
	t.Parallel()
	friend, muted, followed := smallSite("friend"), smallSite("muted"), smallSite("followed", "friend.example")
	muted.Stories[0].Title = "A long look at cricket"
	lens := smallSite("lens")
	lens.About = "Notes on film photography"
	h := wanderHarness(t, friend, muted, followed, lens)
	f := recommendationSource(t, h.store, 2, "followed", false)
	tasteExec(t, h.store, "UPDATE feeds SET url=? WHERE id=?", followed.Feed, f.ID)
	if w := h.request(2, "POST", "/sources/search/save", url.Values{"interest": {"film photography"}}); w.Code >= 400 {
		t.Fatal(w.Code)
	}
	tasteExec(t, h.store, "INSERT INTO muted_keywords(user_id,phrase,words,in_summary,everywhere) VALUES(2,'cricket','cricket',0,1)")
	sites, pages := walk(t, h, 2)
	reasons := map[string]string{}
	for i, s := range sites {
		reasons[s] = html.UnescapeString(regexp.MustCompile(`wander-why">([^<]*)`).FindStringSubmatch(pages[i])[1])
	}
	if reasons["friend.example"] != "Recommended by The followed, which you follow" || !strings.Contains(reasons["lens.example"], "film photography") || reasons["site03.example"] != "A surprise" {
		t.Fatal(reasons)
	}
	if reasons["muted.example"] != "" || reasons["followed.example"] != "" {
		t.Fatal("showed a muted story or a followed site")
	}
	if friendly := pages[slices.Index(sites, "friend.example")]; strings.Count(friendly, "Recommended by The followed") != 1 {
		t.Fatal("the card says who recommends it twice")
	}
	// Two sites are near, so they lead and surprises follow.
	if a, b := reasons[sites[0]], reasons[sites[1]]; a == "A surprise" || b == "A surprise" {
		t.Fatal("near sites do not lead", a, b)
	}
	if theirs, _ := walk(t, h, 3); len(theirs) != 44 {
		t.Fatal("one member's choices changed another's walk", len(theirs))
	}
}

func TestEveryThirdSiteIsASurprise(t *testing.T) {
	t.Parallel()
	var sites []*webSite
	for i := range 24 {
		s := smallSite(fmt.Sprintf("s%02d", i))
		if i < 12 {
			s.About = "All about trains"
		}
		sites = append(sites, s)
	}
	web := newSmallWeb(sites)
	reader := webReader{topics: readingInterests([]string{"trains"}), muted: func(lookStory) bool { return false }}
	for i, stop := range web.path(2, "2026-12-31", reader)[:18] {
		if (stop.Reason == "A surprise") != (i%3 == 2) {
			t.Error(i, stop.Reason)
		}
	}
}

// One busy interest shares the walk with a quiet one, and a word on another of
// a site's pages is no reason to show it.
func TestInterestsTakeTurnsInWander(t *testing.T) {
	t.Parallel()
	var sites []*webSite
	for i := range 20 {
		s := smallSite(fmt.Sprintf("train%02d", i))
		s.About = "All about trains"
		sites = append(sites, s)
	}
	lamps := smallSite("lamps")
	lamps.About = "Old lamps"
	passing := smallSite("passing")
	passing.Stories = []webStory{{"Notes on lamps", "https://passing.example/1"}, {"Notes on hats", "https://passing.example/2"}}
	web := newSmallWeb(append(sites, lamps, passing))
	reader := webReader{topics: readingInterests([]string{"trains", "lamps"}), muted: func(lookStory) bool { return false }}
	for day := range 20 {
		walk := web.path(2, fmt.Sprintf("2026-12-%02d", day+1), reader)
		if i := slices.IndexFunc(walk, func(s wanderStop) bool { return s.Site == "lamps.example" }); i > 4 {
			t.Error("the quiet interest waits until", i)
		}
		i := slices.IndexFunc(walk, func(s wanderStop) bool { return s.Site == "passing.example" })
		if stop := walk[i]; (stop.Reason == "A surprise") != (stop.Story.Title == "Notes on hats") {
			t.Error(stop.Reason, stop.Story.Title)
		}
	}
}

func TestTrailShowsBothDirections(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t, smallSite("hub", "site01.example", "gone.example"), smallSite("fan", "hub.example"))
	section := func(body, id string) string {
		_, rest, _ := strings.Cut(body, `id="`+id+`-1"`)
		rest, _, _ = strings.Cut(rest, "</section>")
		return rest
	}
	hub := h.request(2, "GET", "/wander/hub.example", nil).Body.String()
	if !strings.Contains(section(hub, "recommended-by"), `trail=hub.example%2Cfan.example#leg-2`) || !strings.Contains(section(hub, "recommends"), `trail=hub.example%2Csite01.example#leg-2`) || strings.Contains(hub, "gone.example") {
		t.Fatal(hub)
	}
	one := h.request(2, "GET", "/wander/site01.example", nil).Body.String()
	if !strings.Contains(section(one, "recommended-by"), "trail=site01.example%2Chub.example") || !strings.Contains(section(one, "mentioned-by"), "trail=site01.example%2Cbig.example") || strings.Contains(section(one, "recommended-by"), "big.example") {
		t.Fatal("a mention counts as a recommendation, or is missing")
	}
	if !strings.Contains(h.request(2, "GET", "/wander/site05.example", nil).Body.String(), "The trail ends here") {
		t.Fatal("no way on from a site without links")
	}
}

// A trail opens below the site it starts from, and going on keeps every fork.
func TestTrailOpensBelowTheWalk(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t, smallSite("hub", "site01.example", "site02.example"), smallSite("fan", "hub.example"))
	get := func(path string) string {
		w := h.request(2, "GET", path, nil)
		if w.Code != http.StatusOK {
			t.Fatal(path, w.Code)
		}
		return html.UnescapeString(w.Body.String())
	}
	order := func(body string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			_, rest, found := strings.Cut(body, part)
			if !found {
				t.Fatalf("%q is missing or out of order", part)
			}
			body = rest
		}
	}
	const walk = "/wander?day=2026-12-31&step=3"
	body := get(walk + "&trail=fan.example,hub.example,site02.example")
	order(body, `id="leg-1"`, "The fan", "step=4", "Other ways from The fan", "You went this way", `id="leg-2"`, "Recommended by The fan", "Other ways from The hub", "You went this way", `id="leg-3"`, "Recommended by The hub", `id="recommended-by-3"`)
	if strings.Count(body, "data-wander-next") != 1 || strings.Contains(body, "Follow the trail") {
		t.Fatal("the walk's own buttons are repeated")
	}
	// From the last site, the way back to an earlier one shortens the trail.
	if !strings.Contains(body, `/wander?day=2026-12-31&step=3&trail=fan.example%2Chub.example#leg-2"`) || strings.Contains(body, "hub.example%2Csite02.example%2Chub.example") {
		t.Fatal("a trail runs in circles")
	}
	order(get("/wander/hub.example?trail=hub.example,site01.example"), `id="leg-1"`, `id="leg-2"`, "Recommended by The hub")
	for _, bad := range []string{"trail=site01.example", "trail=hub.example&step=1", "trail="} {
		if w := h.request(2, "GET", "/wander/hub.example?"+bad, nil); w.Code != http.StatusBadRequest {
			t.Error(bad, w.Code)
		}
	}
	long := make([]string, trailLimit)
	for i := range long {
		long[i] = fmt.Sprintf("site%02d.example", i)
	}
	get(walk + "&trail=" + strings.Join(long, ","))
}

func TestWanderRefusesBadAddresses(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t)
	for _, q := range []string{"step=-1", "step=01", "step=x", "step=999999999", "step=1&step=2", "day=today", "day=2026-02-30", "day=", "go=1", "%zz", "trail=", "trail=nowhere.example", "trail=site01.example,site01.example", "trail=site01.example&trail=site02.example", "trail=" + strings.Repeat("site01.example,", 40)} {
		if w := h.request(2, "GET", "/wander?"+q, nil); w.Code != http.StatusBadRequest {
			t.Error(q, w.Code)
		}
	}
	for _, site := range []string{"nowhere.example", "%3Cscript%3E", "..%2Fadmin"} {
		if w := h.request(2, "GET", "/wander/"+site, nil); w.Code != http.StatusNotFound {
			t.Error(site, w.Code)
		}
	}
	for _, path := range []string{"/wander", "/wander/site01.example"} {
		if w := h.request(0, "GET", path, nil); w.Code != http.StatusSeeOther || strings.Contains(w.Body.String(), "site01") {
			t.Error("signed out:", path, w.Code)
		}
	}
	h.app.smallWeb = func() (*smallWeb, error) { return nil, errors.New("damaged") }
	if w := h.request(2, "GET", "/wander", nil); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "damaged") {
		t.Error(w.Code)
	}
}

// Whatever a site calls itself, it is only text.
func TestWanderEscapesWhatSitesSay(t *testing.T) {
	t.Parallel()
	bad := smallSite("bad")
	bad.Title, bad.About = `<script>alert(1)</script>`, `"><img src=x onerror=alert(1)>`
	bad.Stories = []webStory{{`<b>bold</b>`, "javascript:alert(1)"}}
	h := wanderHarness(t, bad)
	body := h.request(2, "GET", "/wander/bad.example", nil).Body.String()
	if strings.Contains(body, "<script>alert") || strings.Contains(body, "<img src=x") || strings.Contains(body, "<b>bold") || strings.Contains(body, `href="javascript:`) {
		t.Fatal(body)
	}
}

func TestDiscoverAndRadarLeadToWander(t *testing.T) {
	t.Parallel()
	lenses := smallSite("lenses")
	lenses.Site = "lens-notes.org"
	h := wanderHarness(t, lenses)
	if !strings.Contains(h.request(2, "GET", "/discover", nil).Body.String(), `href="/wander"`) {
		t.Fatal("Discover does not mention Wander")
	}
	f := recommendationSource(t, h.store, 2, "one.org", false)
	story := repeatStory("one", "Notes", time.Now().Unix())
	story.BodyHTML = `<a href="https://lens-notes.org/lenses">Lenses</a> <a href="https://unknown-notes.org/x">Other</a>`
	applyRepeatStories(t, h.store, f, story)
	body := h.request(2, "GET", "/radar?view=sites&days=30", nil).Body.String()
	if !strings.Contains(body, `href="/wander/lens-notes.org"`) || strings.Contains(body, "/wander/unknown") {
		t.Fatal("the radar does not lead to trails")
	}
	first := h.request(2, "GET", "/wander", nil).Body.String()
	if !strings.Contains(first, "Linked by one of your sources this month") || !strings.Contains(first, "lens-notes.org") {
		t.Fatal("a site the member's sources link to does not lead")
	}
	if strings.Contains(h.request(3, "GET", "/wander", nil).Body.String(), "of your sources this month") {
		t.Fatal("another member's sources count")
	}
}

func TestWalkNeverRepeats(t *testing.T) {
	t.Parallel()
	check := func(uid int64, day string, n uint8) bool {
		var sites []*webSite
		for i := range int(n) {
			sites = append(sites, smallSite(fmt.Sprintf("s%d", i)))
		}
		seen := map[string]bool{}
		for _, stop := range newSmallWeb(sites).path(uid, day, webReader{muted: func(lookStory) bool { return false }}) {
			seen[stop.Site] = true
		}
		return len(seen) == int(n)
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 60}); err != nil {
		t.Fatal(err)
	}
}

func TestSmallWebSchema(t *testing.T) {
	t.Parallel()
	data, err := assets.ReadFile("small_web.json")
	if err != nil {
		t.Fatal(err)
	}
	var sites []webSite
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&sites); err != nil {
		t.Fatal(err)
	}
	if len(sites) < 200 {
		t.Fatal("only", len(sites), "sites")
	}
	have, small := map[string]bool{}, 0
	for _, s := range sites {
		if have[s.Site] || s.Site == "" || s.Site != strings.ToLower(s.Site) || strings.ContainsAny(s.Site, "/ ?#") || strings.TrimSpace(s.Title) == "" {
			t.Error("bad or repeated site", s.Site)
		}
		have[s.Site] = true
		if s.Small {
			small++
			if len(s.Stories) < 2 {
				t.Error(s.Site, "has nothing to show")
			}
		}
		for _, address := range []string{s.URL, s.Feed} {
			if _, err := WebURL(address); err != nil {
				t.Error(s.Site, address, err)
			}
		}
		for _, story := range s.Stories {
			if _, err := WebURL(story.URL); err != nil || story.Title == "" {
				t.Error(s.Site, story, err)
			}
		}
	}
	for _, s := range sites {
		for _, to := range append(s.Recommends, s.Mentions...) {
			if !have[to] || to == s.Site {
				t.Error(s.Site, "leads to", to)
			}
		}
	}
	t.Log(len(sites), "sites,", small, "small")
}
