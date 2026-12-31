// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"html"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// personalFeed is the feed of someone who writes about what they do.
func personalFeed(site, title string, at time.Time, n int, text string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<rss version="2.0"><channel><title>%s</title>`, html.EscapeString(title))
	for i := range n {
		fmt.Fprintf(&b, `<item><title>Page %d about my garden</title><link>https://%s/%d</link><guid>%d</guid><description>%s</description><pubDate>%s</pubDate></item>`,
			i, site, i, i, html.EscapeString(text), at.Add(-time.Duration(i*4*24+1)*time.Hour).UTC().Format(time.RFC1123Z))
	}
	return b.String() + "</channel></rss>"
}

const (
	gardenText  = "This is the week I planted my beans in the cold frame. I was not sure of the soil, so I dug it over and it took me the whole of the day."
	companyText = "We are happy to announce the new version of our platform. Our team has worked with the community on it, and we think it is the best for all of our users."
)

// growHarness has two members with a source each, which link to small sites
// on a stand-in web.
func growHarness(t *testing.T) (h *harness, server *profileServer, feeds map[string]string, mine, theirs int64) {
	t.Helper()
	h = webHarness(t)
	now := time.Now()
	feeds = map[string]string{
		"garden-notes.org": personalFeed("garden-notes.org", "Garden <b>Notes</b>", now, 6, gardenText),
		"shed-diary.org":   personalFeed("shed-diary.org", "Shed Diary", now, 6, gardenText),
		"big-company.org":  personalFeed("big-company.org", "Big Company", now, 6, companyText),
	}
	server = &profileServer{reply: func(r *http.Request) (int, string) {
		body, ok := feeds[r.URL.Host]
		switch {
		case !ok:
			return 404, "nothing here"
		case r.URL.Path == "/":
			return 200, `<html><head><link rel="alternate" type="application/rss+xml" title="Comments" href="/comments/feed/"><link rel="alternate" type="application/rss+xml" title="Pages" href="/feed.xml"></head></html>`
		case r.URL.Path == "/feed.xml":
			return 200, body
		}
		t.Error("asked for", r.URL)
		return 404, ""
	}}
	h.app.Fetcher.Client.Transport = server
	web := newSmallWeb([]*webSite{smallSite("known")})
	h.app.smallWeb = func() (*smallWeb, error) { return web, nil }
	if err := h.store.SetWanderRefresh(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	tasteExec(t, h.store, "INSERT INTO small_web_checks(feed,checked) VALUES('https://known.example/feed',?)", now.Add(1000*time.Hour).Unix())
	a, b := recommendationSource(t, h.store, 2, "mine", false), recommendationSource(t, h.store, 3, "theirs", false)
	tasteExec(t, h.store, "UPDATE feeds SET url='https://my-weekly.org/feed',title='My Weekly' WHERE id=?", a.ID)
	tasteExec(t, h.store, "UPDATE feeds SET url='https://secret-letters.org/feed?key=hidden',title='Secret Letters' WHERE id=?", b.ID)
	return h, server, feeds, a.ID, b.ID
}

func linkStory(t *testing.T, h *harness, feed int64, key string, at time.Time, links ...string) {
	t.Helper()
	body := ""
	for _, l := range links {
		body += `<a href="` + html.EscapeString(l) + `">a page worth reading</a> `
	}
	tasteExec(t, h.store, "INSERT INTO entries(feed_id,key,title,body,body_html,url,published) SELECT id,?,'Links','',?,rtrim(url,'?key=hidden')||?,? FROM feeds WHERE id=?", key, body, "/"+key, at.Unix(), feed)
}

// tend works through everything there is to do now.
func tend(t *testing.T, h *harness, now time.Time) {
	t.Helper()
	for range 8 {
		if err := h.app.tendWeb(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
}

func foundNames(t *testing.T, h *harness) []string {
	t.Helper()
	return migratedTestColumn(t, h.store.DB, "SELECT site FROM found_sites WHERE small=1 ORDER BY site")
}

// Each member sees the sites their own sources link to, and nothing that
// tells what someone else follows.
func TestWanderGrowsFromAMembersOwnSources(t *testing.T) {
	t.Parallel()
	h, server, _, mine, theirs := growHarness(t)
	now := time.Now()
	linkStory(t, h, mine, "a", now.Add(-time.Hour), "https://garden-notes.org/confirm?token=abc123", "https://big-company.org/news", "https://github.com/someone/code", "https://known.example/1")
	linkStory(t, h, theirs, "b", now.Add(-time.Hour), "https://shed-diary.org/3")
	tend(t, h, now)
	if got := foundNames(t, h); !slices.Equal(got, []string{"garden-notes.org", "shed-diary.org"}) {
		t.Fatal("found", got)
	}
	for _, address := range server.asked {
		if strings.Contains(address, "token") || strings.Contains(address, "/news") {
			t.Fatal("asked for the address in a story:", address)
		}
	}
	for _, column := range []string{"site", "seen"} {
		for _, v := range migratedTestColumn(t, h.store.DB, "SELECT "+column+" FROM site_links") {
			if strings.Contains(v, "abc123") {
				t.Fatal("kept the address of a story's link")
			}
		}
	}
	page := h.request(2, "GET", "/wander/garden-notes.org", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "Page 0 about my garden") || strings.Contains(body, "<b>Notes") || !strings.Contains(body, "My Weekly") {
		t.Fatal(page.Code, body)
	}
	walked := html.UnescapeString(h.request(2, "GET", "/wander", nil).Body.String())
	if !strings.Contains(walked, "Linked from My Weekly, which you follow") {
		t.Fatal("the walk does not lead with it", walked)
	}
	for _, path := range []string{"/wander/shed-diary.org", "/wander/secret-letters.org", "/wander?trail=garden-notes.org,shed-diary.org"} {
		if w := h.request(2, "GET", path, nil); w.Code != http.StatusNotFound && w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "Secret Letters") {
			t.Fatal(path, "tells what another member follows:", w.Code)
		}
	}
	if w := h.request(2, "POST", "/wander/hide", map[string][]string{"site": {"shed-diary.org"}}); w.Code != http.StatusBadRequest {
		t.Fatal("hiding tells that a site is known:", w.Code)
	}
	if h.request(3, "GET", "/wander/garden-notes.org", nil).Code != http.StatusNotFound || h.request(3, "GET", "/wander/shed-diary.org", nil).Code != http.StatusOK {
		t.Fatal("the other member sees the wrong sites")
	}
	admin := h.request(1, "GET", "/admin", nil).Body.String()
	if !strings.Contains(admin, "2 more sites found through members") || strings.Contains(admin, "garden-notes.org") {
		t.Fatal("the owner is told too little or too much")
	}

	// Hiding one works as for the others.
	if w := h.request(2, "POST", "/wander/hide", map[string][]string{"site": {"garden-notes.org"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if strings.Contains(h.request(2, "GET", "/wander", nil).Body.String(), "Page 0 about my garden") {
		t.Fatal("still shown after hiding it")
	}
	// Turned off, only the shipped sites are left.
	if err := h.store.SetWanderRefresh(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	if h.request(2, "GET", "/wander/garden-notes.org", nil).Code != http.StatusNotFound {
		t.Fatal("still there with the checks off")
	}
}

// Unfollowing the source that led to a site takes it away again, and a site
// the member follows by another address is not offered.
func TestWanderForgetsWithTheSource(t *testing.T) {
	t.Parallel()
	h, _, _, mine, _ := growHarness(t)
	now := time.Now()
	linkStory(t, h, mine, "a", now.Add(-time.Hour), "https://garden-notes.org/1", "https://shed-diary.org/2")
	tend(t, h, now)
	other := recommendationSource(t, h.store, 2, "other", false)
	tasteExec(t, h.store, "UPDATE feeds SET url='https://www.shed-diary.org/atom' WHERE id=?", other.ID)
	if h.request(2, "GET", "/wander/shed-diary.org", nil).Code != http.StatusNotFound {
		t.Fatal("offers a site the member follows")
	}
	tasteExec(t, h.store, "DELETE FROM subscriptions WHERE feed_id=?", mine)
	if h.request(2, "GET", "/wander/garden-notes.org", nil).Code != http.StatusNotFound {
		t.Fatal("the site outlived the source")
	}
	tasteExec(t, h.store, "DELETE FROM feeds WHERE id=?", mine)
	if got := migratedTestColumn(t, h.store.DB, "SELECT site FROM site_links"); len(got) != 0 {
		t.Fatal("links outlived their source", got)
	}
	tend(t, h, now)
	linkStory(t, h, other.ID, "b", now.Add(-time.Hour), "https://nowhere-notes.org/1")
	tend(t, h, now)
	if got := foundNames(t, h); len(got) != 0 {
		t.Fatal("kept", got)
	}
	if got := migratedTestColumn(t, h.store.DB, "SELECT feed FROM small_web_checks WHERE feed LIKE '%garden%'"); len(got) != 0 {
		t.Fatal("kept what a look found", got)
	}
}

func TestWhatCountsAsASmallSite(t *testing.T) {
	t.Parallel()
	now := time.Now()
	german := "Heute habe ich im Garten die Bohnen gepflanzt und danach den Boden umgegraben, das hat den ganzen Tag gedauert und war sehr anstrengend."
	for name, c := range map[string]struct {
		feed string
		want bool
	}{
		"a gardener":     {personalFeed("garden-notes.org", "Garden Notes", now, 6, gardenText), true},
		"a company":      {personalFeed("garden-notes.org", "Garden Notes", now, 6, companyText), false},
		"quiet for long": {personalFeed("garden-notes.org", "Garden Notes", now.Add(-foundQuiet-24*time.Hour), 6, gardenText), false},
		"four pages":     {personalFeed("garden-notes.org", "Garden Notes", now, 4, gardenText), false},
		"in German":      {personalFeed("garden-notes.org", "Garden Notes", now, 6, german+" I my me I my me"), false},
		"casino":         {personalFeed("garden-notes.org", "Garden Notes", now, 6, gardenText+" I won at the online casino."), false},
		"someone else's": {personalFeed("other-place.org", "Garden Notes", now, 6, gardenText), true},
		"no words":       {personalFeed("garden-notes.org", "Garden Notes", now, 6, ""), false},
		"not a feed":     {"<html>hello</html>", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _, feeds, mine, _ := growHarness(t)
			feeds["garden-notes.org"] = c.feed
			linkStory(t, h, mine, "a", now.Add(-time.Hour), "https://garden-notes.org/1")
			tend(t, h, now)
			if got := len(foundNames(t, h)) == 1; got != c.want {
				t.Fatal("shown:", got)
			}
		})
	}
}

// A page can name any feed as its own. That does not make it so, and one feed
// belongs to one site.
func TestASiteCannotClaimAnothersFeed(t *testing.T) {
	t.Parallel()
	h, server, feeds, mine, _ := growHarness(t)
	now := time.Now()
	serve := server.reply
	server.reply = func(r *http.Request) (int, string) {
		if r.URL.Host == "copy-cat.org" {
			return 200, `<html><head><link rel="alternate" type="application/rss+xml" href="https://garden-notes.org/feed.xml"></head></html>`
		}
		if r.URL.Host == "feeds.feed-service.com" {
			return 200, feeds["shed-diary.org"]
		}
		if r.URL.Host == "shed-diary.org" {
			return 200, `<html><head><link rel="alternate" type="application/rss+xml" href="https://feeds.feed-service.com/shed"></head></html>`
		}
		return serve(r)
	}
	linkStory(t, h, mine, "a", now.Add(-time.Hour), "https://copy-cat.org/1", "https://garden-notes.org/1", "https://shed-diary.org/1")
	tend(t, h, now)
	if got := foundNames(t, h); !slices.Equal(got, []string{"garden-notes.org", "shed-diary.org"}) {
		t.Fatal("found", got)
	}
	// The feed service now has someone else's stories at that address.
	feeds["shed-diary.org"] = personalFeed("other-shed.org", "Shed Diary", now, 6, gardenText)
	for _, days := range []int{9, 11} {
		tend(t, h, now.AddDate(0, 0, days))
	}
	if got := migratedTestColumn(t, h.store.DB, "SELECT why FROM small_web_checks WHERE feed='https://feeds.feed-service.com/shed' AND doubts>=2"); !slices.Equal(got, []string{"moved"}) {
		t.Fatal("still trusts the address", got)
	}
	// The same site under another name is not shown twice.
	tasteExec(t, h.store, "DELETE FROM found_sites WHERE site='copy-cat.org'")
	feeds["garden-notes.org"] = strings.ReplaceAll(feeds["garden-notes.org"], "https://garden-notes.org/", "https://copy-cat.org/")
	tend(t, h, now)
	if got := foundNames(t, h); slices.Contains(got, "copy-cat.org") {
		t.Fatal("two sites share a feed", got)
	}
	if _, err := h.store.DB.Exec("INSERT INTO found_sites(site,again,small,title,feed) VALUES('twice.org',1,1,'Twice','https://garden-notes.org/feed.xml')"); err == nil {
		t.Fatal("the database takes one feed for two sites")
	}
}

// A newsroom posts too often to be one person.
func TestABusySiteIsNotSmall(t *testing.T) {
	t.Parallel()
	h, _, feeds, mine, _ := growHarness(t)
	now := time.Now()
	feeds["garden-notes.org"] = strings.ReplaceAll(profileFeed(now, "x", slices.Repeat([]string{gardenText}, 20)...), "source.example.org", "garden-notes.org")
	linkStory(t, h, mine, "a", now.Add(-time.Hour), "https://garden-notes.org/1")
	tend(t, h, now)
	if got := foundNames(t, h); len(got) != 0 {
		t.Fatal(got)
	}
}

// One look a minute, most linked first, and not again for months.
func TestLooksAtOneSiteAtATime(t *testing.T) {
	t.Parallel()
	h, server, _, mine, theirs := growHarness(t)
	now := time.Now()
	linkStory(t, h, mine, "a", now.Add(-time.Hour), "https://aaa-nothing.org/1", "https://shed-diary.org/1")
	linkStory(t, h, theirs, "b", now.Add(-time.Hour), "https://shed-diary.org/2")
	if err := h.app.tendWeb(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if got := server.asked; !slices.Equal(got, []string{"https://shed-diary.org/", "https://shed-diary.org/feed.xml"}) {
		t.Fatal(got)
	}
	tend(t, h, now)
	before := server.count()
	if tend(t, h, now.Add(time.Hour)); server.count() != before {
		t.Fatal("looked again within the hour", server.asked[before:])
	}
	h.app.linksRead = 0
	if tend(t, h, now.Add(lookAgain+time.Hour)); server.count() == before {
		t.Fatal("never looks again")
	}
}

func TestOneSourceBringsInALimitedNumber(t *testing.T) {
	t.Parallel()
	h, _, _, mine, _ := growHarness(t)
	now := time.Now()
	for i := range linksKept + 10 {
		linkStory(t, h, mine, fmt.Sprint("k", i), now.Add(-time.Duration(i+1)*time.Hour), fmt.Sprintf("https://site-number-%d.org/", i))
	}
	linkStory(t, h, mine, "old", now.Add(-linksFor-time.Hour), "https://long-ago.org/")
	tasteExec(t, h.store, "INSERT INTO entries(feed_id,key,title,body,body_html,url,published,import_owner) VALUES(?,'private','Links','','<a href=\"https://private-place.org/\">a private page</a>','https://source.example.org/p',?,2)", mine, now.Unix()-5)
	if err := h.app.collectSiteLinks(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	got := migratedTestColumn(t, h.store.DB, "SELECT site FROM site_links")
	if len(got) != linksKept || slices.Contains(got, "long-ago.org") || slices.Contains(got, "private-place.org") || !slices.Contains(got, "site-number-0.org") || slices.Contains(got, "site-number-69.org") {
		t.Fatal(len(got), got)
	}
}

// Links are stored all or none, and read again after a failure.
func TestCollectingLinksIsAllOrNothing(t *testing.T) {
	t.Parallel()
	h, _, _, mine, _ := growHarness(t)
	now := time.Now()
	linkStory(t, h, mine, "a", now.Add(-time.Hour), "https://garden-notes.org/1", "https://shed-diary.org/1")
	tasteExec(t, h.store, "CREATE TRIGGER stop BEFORE INSERT ON site_links WHEN NEW.site='shed-diary.org' BEGIN SELECT RAISE(ABORT,'injected'); END")
	if err := h.app.collectSiteLinks(t.Context(), now); err == nil {
		t.Fatal("no error")
	}
	if got := migratedTestColumn(t, h.store.DB, "SELECT site FROM site_links"); len(got) != 0 {
		t.Fatal("stored half", got)
	}
	tasteExec(t, h.store, "DROP TRIGGER stop")
	if err := h.app.collectSiteLinks(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if got := migratedTestColumn(t, h.store.DB, "SELECT site FROM site_links"); len(got) != 2 {
		t.Fatal(got)
	}
}

func TestFoundSiteSchemaRejectsBadRows(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	for _, statement := range []string{
		"INSERT INTO found_sites(site,again) VALUES('',1)",
		"INSERT INTO found_sites(site,again) VALUES('a.org',-1)",
		"INSERT INTO found_sites(site,again,small) VALUES('a.org',1,1)",
		"INSERT INTO found_sites(site,again,small,title,feed) VALUES('a.org',1,2,'A','https://a.org/feed')",
		"INSERT INTO site_links(feed_id,site,seen) VALUES(999,'a.org',1)",
	} {
		if _, err := s.DB.Exec(statement); err == nil {
			t.Errorf("accepted %s", statement)
		}
	}
}
