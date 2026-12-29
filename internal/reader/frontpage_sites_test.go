// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

// siteStoriesIn stores one story for a site in each of the given months.
func siteStoriesIn(t *testing.T, s *Store, now time.Time, site string, months ...int) {
	t.Helper()
	for _, month := range months {
		key := fmt.Sprintf("%d", frontCount(t, s, "SELECT count(*)+1 FROM frontpage_stories"))
		frontAdd(t, s, frontHN, key, now.AddDate(0, 0, -30*month-2), "A story from "+site, fmt.Sprintf("https://%s/%d", site, month), 100+month)
	}
}

func TestRecurringSitesCountMonthsNotMentions(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	siteStoriesIn(t, s, frontNow, "steady-example.org", 0, 2, 5, 9)
	siteStoriesIn(t, s, frontNow, "three-example.org", 0, 1, 2)
	for i := range 12 {
		frontAdd(t, s, frontHN, fmt.Sprintf("70%d", i), frontNow.AddDate(0, 0, -3), "In the news", fmt.Sprintf("https://burst-example.org/%d", i), 900)
	}
	for i := range siteStories + 1 {
		frontAdd(t, s, frontHN, fmt.Sprintf("80%d", i), frontNow.AddDate(0, 0, -11*i), "Everywhere", fmt.Sprintf("https://everywhere-example.org/%d", i), 900)
	}
	for _, site := range []string{"github.com", "nytimes.com", "status.steady-example.org", "githubstatus.com"} {
		siteStoriesIn(t, s, frontNow, site, 0, 1, 2, 3, 4)
	}
	frontAdd(t, s, frontLobsters, "abc", frontNow, "On the other one", "https://steady-example.org/other", 0)
	sites, err := s.recurringSites(t.Context(), frontNow)
	if err != nil || len(sites) != 1 {
		t.Fatalf("recurring: %+v %v", sites, err)
	}
	got := sites[0]
	if got.Site != "steady-example.org" || got.Months != 4 || got.Stories != 5 || got.Address != "https://steady-example.org/9" {
		t.Errorf("%+v", got)
	}
	if got.Evidence() != "On Hacker News or Lobsters in 4 of the last 12 months" {
		t.Error(got.Evidence())
	}
	// The same story on both front pages is one story.
	frontAdd(t, s, frontLobsters, "abd", frontNow, "Again", "https://steady-example.org/9", 0)
	if sites, _ := s.recurringSites(t.Context(), frontNow); sites[0].Stories != 5 {
		t.Errorf("one story on both counted twice: %+v", sites[0])
	}
}

func siteFeedXML(now time.Time, title string, stories ...string) string {
	return strings.ReplaceAll(strings.Replace(profileFeed(now, "x", stories...), "Directory source", title, 1), "source-example.org.org", "feed-example.org")
}

func TestCheckingASiteFindsItsFeed(t *testing.T) {
	t.Parallel()
	h, server := frontHarness(t)
	siteStoriesIn(t, h.store, frontNow, "home-example.org", 0, 1, 2, 3, 4)
	siteStoriesIn(t, h.store, frontNow, "deep-example.org", 0, 1, 2, 3)
	siteStoriesIn(t, h.store, frontNow, "none-example.org", 0, 1, 2, 4)
	siteStoriesIn(t, h.store, frontNow, "listed-example.org", 0, 1, 2, 5)
	h.app.Catalog = []Suggestion{{Title: "Listed", URL: "https://feeds.listed-example.org/all", Category: "Tech", Language: "English"}}
	link := func(href, title string) string {
		return `<link rel="alternate" type="application/rss+xml" href="` + href + `" title="` + title + `">`
	}
	server.sites = map[string]string{
		"https://home-example.org/":             "<html>" + link("/comments.xml", "Comments") + link("/feed.xml", "Posts") + "</html>",
		"https://home-example.org/comments.xml": siteFeedXML(frontNow, "Comments on Home notes", "A reply"),
		"https://home-example.org/feed.xml":     siteFeedXML(frontNow, "Home notes", "Darkroom notes", "Darkroom chemistry", "Film notes", "Film stock", "Film scans"),
		"https://deep-example.org/3":            "<html>" + link("https://deep-example.org/rss", "") + "</html>",
		"https://deep-example.org/rss":          siteFeedXML(frontNow, "Deep", "One story"),
	}
	for range 6 {
		if err := h.app.checkFrontSite(t.Context(), frontNow); err != nil {
			t.Fatal(err)
		}
	}
	sites, err := h.store.recurringSites(t.Context(), frontNow)
	if err != nil {
		t.Fatal(err)
	}
	feeds := map[string]string{}
	for _, s := range sites {
		feeds[s.Site] = s.Feed + " " + s.Title
	}
	if feeds["home-example.org"] != "https://home-example.org/feed.xml Home notes" || feeds["deep-example.org"] != "https://deep-example.org/rss Deep" || feeds["none-example.org"] != " " {
		t.Errorf("found %q", feeds)
	}
	if server.count("listed-example.org") != 0 {
		t.Error("contacted a site the directory lists")
	}
	asked := len(server.asked)
	if err := h.app.checkFrontSite(t.Context(), frontNow.Add(siteRecheck-time.Hour)); err != nil || len(server.asked) != asked {
		t.Errorf("checked a site again too soon: %v", err)
	}
	// A site that is down later keeps its feed.
	server.sites = map[string]string{}
	for range 3 {
		if err := h.app.checkFrontSite(t.Context(), frontNow.Add(siteRecheck+time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if n := frontCount(t, h.store, "SELECT count(*) FROM frontpage_sites WHERE feed<>'' AND profile<>''"); n != 2 {
		t.Errorf("%d sites kept their feed", n)
	}
	if n := frontCount(t, h.store, "SELECT count(*) FROM frontpage_sites WHERE checked=?", frontNow.Unix()); n != 0 {
		t.Errorf("%d sites were not checked again", n)
	}
}

func TestAFeedThatStoppedIsNotSuggested(t *testing.T) {
	t.Parallel()
	h, server := frontHarness(t)
	server.sites = map[string]string{
		"https://quiet-example.org/":     `<link rel="alternate" type="application/rss+xml" href="/feed">`,
		"https://quiet-example.org/feed": siteFeedXML(frontNow.AddDate(-2, 0, 0), "Quiet", "Old story"),
	}
	if found := h.app.siteFeed(t.Context(), recurringSite{Site: "quiet-example.org", Address: "https://quiet-example.org/a"}, frontNow); found.Feed != "" {
		t.Errorf("found %+v", found)
	}
}

// knownSites stores recurring sites with a feed and a profile about a subject.
func knownSites(t *testing.T, h *harness, now time.Time, subjects map[string]string) {
	t.Helper()
	for site, subject := range subjects {
		siteStoriesIn(t, h.store, now, site, 0, 1, 2, 3)
		tasteExec(t, h.store, "INSERT INTO frontpage_sites(site,checked,feed,title,profile) VALUES(?,?,?,?,?)", site, now.Unix(), "https://"+site+"/feed", "About "+subject,
			`{"terms":[{"word":"`+subject+`","weight":0.9}],"weekly":2,"headlines":["Latest `+subject+`"],"stories":10,"profiled":"2026-12-29"}`)
	}
}

func suggestedSites(t *testing.T, h *harness, uid int64, now time.Time) []string {
	t.Helper()
	list, err := h.app.siteSuggestions(t.Context(), uid, now)
	if err != nil {
		t.Fatal(err)
	}
	var sites []string
	for _, s := range list {
		sites = append(sites, s.Site)
	}
	return sites
}

func TestSiteSuggestionsFollowEachReader(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	now := time.Now()
	knownSites(t, h, now, map[string]string{"film-example.org": "darkroom", "bread-example.org": "sourdough", "mine-example.org": "darkroom", "gone-example.org": "darkroom"})
	if got := suggestedSites(t, h, 3, now); len(got) != 4 {
		t.Errorf("a new reader sees %v", got)
	}
	feed := recommendationSource(t, h.store, 2, "film-reading", false)
	for _, id := range tasteStories(t, h.store, feed.ID, "darkroom", 12, now) {
		if err := h.store.SetState(t.Context(), 2, id, "saved", true); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.store.Subscribe(t.Context(), 2, []Feed{{URL: "https://mine-example.org/other-feed", Title: "Mine"}}, false); err != nil {
		t.Fatal(err)
	}
	if err := h.store.hideSite(t.Context(), 2, "gone-example.org", true); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(suggestedSites(t, h, 2, now), " "); got != "film-example.org" {
		t.Errorf("a darkroom reader sees %q", got)
	}
	if got := suggestedSites(t, h, 3, now); len(got) != 4 {
		t.Errorf("one member's choices changed another's list: %v", got)
	}
}

func TestRecurringPageAndTurningASiteDown(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	now := time.Now()
	knownSites(t, h, now, map[string]string{"a-example.org": "darkroom", "b-example.org": "darkroom", "c-example.org": "darkroom", "d-example.org": "darkroom", "e-example.org": `darkroom`})
	tasteExec(t, h.store, "UPDATE frontpage_sites SET title='<script>x</script>' WHERE site='e-example.org'")
	page := h.request(2, "GET", "/discover/recurring", nil)
	body := page.Body.String()
	if page.Code != 200 || strings.Count(body, `name="pick"`) != 5 || strings.Contains(body, "<script>x") || !strings.Contains(body, "On Hacker News in 4 of the last") {
		t.Fatalf("%d %s", page.Code, body)
	}
	if !strings.Contains(body, "/static/finder.js") {
		t.Error("the page does not count what is ticked")
	}
	landing := h.request(2, "GET", "/discover", nil).Body.String()
	if strings.Count(landing, "See its headlines") != sitesOnLanding || !strings.Contains(landing, `href="/discover/recurring"`) {
		t.Error("Discover does not show the first few with a link to the rest")
	}
	if strings.Contains(h.request(2, "GET", "/discover?q=darkroom", nil).Body.String(), "See its headlines") {
		t.Error("a search shows the landing page's sites")
	}
	for _, bad := range []url.Values{{}, {"site": {"a-example.org", "b-example.org"}}, {"site": {"unknown-example.org"}}, {"site": {"' OR 1=1 --"}}} {
		for _, path := range []string{"/discover/recurring/hide", "/discover/recurring/show"} {
			if w := h.request(2, "POST", path, bad); w.Code != 400 {
				t.Errorf("%s %v: %d", path, bad, w.Code)
			}
		}
	}
	for _, path := range []string{"/discover/recurring/hide", "/discover/recurring/show"} {
		if w := h.request(2, "POST", path, url.Values{"site": {"a-example.org"}, "csrf": {"bogus"}}); w.Code != 403 {
			t.Errorf("%s accepted a forged form: %d", path, w.Code)
		}
		if w := h.request(0, "POST", path, url.Values{"site": {"a-example.org"}}); w.Code == 200 {
			t.Errorf("%s answered someone signed out", path)
		}
	}
	for range 2 {
		if w := h.request(2, "POST", "/discover/recurring/hide", url.Values{"site": {"a-example.org"}}); w.Code != 303 {
			t.Fatal(w.Code)
		}
	}
	body = h.request(2, "GET", "/discover/recurring", nil).Body.String()
	if strings.Count(body, `name="pick"`) != 4 || !strings.Contains(body, "Sites you turned down (1)") {
		t.Error("the site is still suggested, or cannot be brought back")
	}
	if w := h.request(2, "POST", "/discover/recurring/show", url.Values{"site": {"a-example.org"}}); w.Code != 303 {
		t.Fatal(w.Code)
	}
	if got := suggestedSites(t, h, 2, now); len(got) != 5 {
		t.Errorf("after bringing it back: %v", got)
	}
	for name, want := range map[string]string{"site-hidden": "Tidings will not suggest that site again.", "site-shown": "Tidings can suggest that site again."} {
		if !strings.Contains(h.request(2, "GET", "/discover/recurring?notice="+name, nil).Body.String(), want) {
			t.Errorf("the page does not say %q", want)
		}
	}
	// Following from the list uses the ordinary check of a website's address.
	if w := h.request(2, "POST", "/discover/follow", url.Values{"website": {"1"}, "pick": {"https://b-example.org/feed"}}); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := suggestedSites(t, h, 2, now); len(got) != 4 {
		t.Errorf("a followed site is still suggested: %v", got)
	}
}
