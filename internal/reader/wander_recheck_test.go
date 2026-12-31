// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/tidings/internal/topics"
)

var recheckTime = time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC)

const breadSite = "https://bread-notes.org/feed"

func breadTitles(n int) []string {
	all := []string{"A sourdough loaf with rye flour", "How to knead the dough for a soft crumb", "Baking bread in a cast iron pot", "The best recipe for cinnamon buns", "My oven and the crust it makes", "Feeding a sourdough starter in winter", "Baguettes at home with a hot stone", "Butter, flour and a good pie crust"}
	return all[:n]
}

func betTitles(n int) []string {
	all := []string{"The best online casino bonus of the month", "Bet on football with the top bookmakers", "Crypto casino slots with free spins", "How to win at online slots", "Sports betting odds for the weekend", "The new poker sites with a deposit bonus", "Bitcoin betting sites compared", "Roulette strategy for the online casino"}
	return all[:n]
}

func fillerTitles() []string {
	return []string{"Ten tips to grow your business", "How to choose a digital marketing agency", "Why your company needs SEO services", "The best software for your sales team", "How to raise money for a startup", "Managing remote employees in your company", "Cloud servers for a small business", "Social media marketing for beginners"}
}

// named gives a feed the title of its site.
func named(feed, title string) string {
	return strings.Replace(feed, "<title>Directory source</title>", "<title>"+title+"</title>", 1)
}

// recheckHarness has one small site about bread, placed by the topics net
// among the shipped ones, and a stand-in for the web.
func recheckHarness(t *testing.T) (*harness, *profileServer) {
	t.Helper()
	h := webHarness(t)
	server := &profileServer{reply: func(*http.Request) (int, string) {
		return 200, named(profileFeed(recheckTime, "new", breadTitles(8)...), "Bread Notes")
	}}
	h.app.Fetcher.Client.Transport = server
	shipped, err := loadSmallWeb()
	if err != nil {
		t.Fatal(err)
	}
	var stories []Entry
	for _, title := range breadTitles(8) {
		stories = append(stories, Entry{Title: title, Body: "Notes on " + title})
	}
	bread := &webSite{Site: "bread-notes.org", Title: "Bread Notes", URL: "https://bread-notes.org/", Feed: breadSite, Small: true,
		Stories: []webStory{{"The shipped page", "https://bread-notes.org/old"}, {"Another one", "https://bread-notes.org/older"}}, Sense: storiesSense(stories).String()}
	friend := smallSite("friend", "bread-notes.org")
	sites := []*webSite{bread, friend}
	for _, s := range shipped.sites {
		if len(sites) < 100 {
			big := *s
			big.Small, big.Recommends, big.Mentions = false, nil, nil
			sites = append(sites, &big)
		}
	}
	web := newSmallWeb(sites)
	h.app.smallWeb = func() (*smallWeb, error) { return web, nil }
	if err := h.store.SetWanderRefresh(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	for _, s := range sites[1:] {
		tasteExec(t, h.store, "INSERT INTO small_web_checks(feed,checked) VALUES(?,?)", s.Feed, recheckTime.Add(1000*time.Hour).Unix())
	}
	return h, server
}

func recheck(t *testing.T, h *harness, at time.Time) webCheck {
	t.Helper()
	if err := h.app.recheckWeb(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	checks, err := h.store.webChecks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return checks[breadSite]
}

func shows(t *testing.T, h *harness) bool {
	t.Helper()
	web, err := h.app.liveWeb(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return web.bySite["bread-notes.org"] != nil
}

func TestRecheckBringsNewPages(t *testing.T) {
	t.Parallel()
	h, server := recheckHarness(t)
	now := time.Now()
	server.reply = func(*http.Request) (int, string) {
		return 200, named(profileFeed(now, "new", append([]string{"<b>Hot</b> <script>x</script>rolls"}, breadTitles(7)...)...), "Bread Notes")
	}
	if !strings.Contains(h.request(2, "GET", "/wander/bread-notes.org", nil).Body.String(), "The shipped page") {
		t.Fatal("the shipped page is missing")
	}
	c := recheck(t, h, now)
	if c.checked != now.Unix() || len(c.stories) != webStories || c.stories[0].URL != "https://source.example.org/new/0" || c.sense == "" || c.etag != `"v1"` || c.doubts != 0 {
		t.Fatalf("%+v", c)
	}
	body := h.request(2, "GET", "/wander/bread-notes.org", nil).Body.String()
	if strings.Contains(body, "The shipped page") || !strings.Contains(body, "source.example.org/new/0") || strings.Contains(body, "<script>x") || !strings.Contains(body, "looks at each site about once a week") {
		t.Fatal(body)
	}
	// A week later it asks only whether anything changed, and keeps the pages.
	if recheck(t, h, now.Add(6*24*time.Hour)); server.count() != 1 {
		t.Fatal("asked again too soon")
	}
	server.reply = func(*http.Request) (int, string) { return http.StatusNotModified, "" }
	later := now.Add(8 * 24 * time.Hour)
	if c = recheck(t, h, later); server.count() != 2 || server.headers[1].Get("If-None-Match") != `"v1"` || len(c.stories) != webStories || c.checked != later.Unix() || c.failures != 0 {
		t.Fatalf("%+v %d", c, server.count())
	}
}

// Down once is nothing. Down for a month takes a site out of the walk and off
// the trails, and one good answer brings it back.
func TestRecheckLeavesOutASiteThatStopsAnswering(t *testing.T) {
	t.Parallel()
	h, server := recheckHarness(t)
	good := server.reply
	at := recheckTime
	for i, bad := range []func(*http.Request) (int, string){
		func(*http.Request) (int, string) { return 404, "gone" },
		func(*http.Request) (int, string) { return 200, "<html>for sale</html>" },
		func(*http.Request) (int, string) { return 200, profileFeed(at, "none") },
		func(*http.Request) (int, string) { return 500, "" },
	} {
		if !shows(t, h) {
			t.Fatal("left out after", i, "failures")
		}
		server.reply = bad
		if c := recheck(t, h, at); c.failures != int64(i+1) {
			t.Fatalf("%d: %+v", i, c)
		}
		at = at.Add(8 * 24 * time.Hour)
	}
	if shows(t, h) || h.request(2, "GET", "/wander/bread-notes.org", nil).Code != http.StatusNotFound {
		t.Fatal("a site that is down is still shown")
	}
	if strings.Contains(h.request(2, "GET", "/wander/friend.example", nil).Body.String(), "Bread Notes") {
		t.Fatal("a trail still offers it")
	}
	if admin := h.request(1, "GET", "/admin", nil).Body.String(); !strings.Contains(admin, "Left out for now (1)") || !strings.Contains(admin, "Bread Notes (bread-notes.org): it has not answered for about a month.") {
		t.Fatal("the owner is not told")
	}
	server.reply = good
	if c := recheck(t, h, at); c.failures != 0 || !shows(t, h) {
		t.Fatalf("not back: %+v", c)
	}
}

type movedServer struct{ to, links string }

// RoundTrip answers as if every redirect to another address was followed.
func (m movedServer) RoundTrip(r *http.Request) (*http.Response, error) {
	if to, _ := url.Parse(m.to); r.URL.Host != to.Host {
		resp := interestResponse(r, http.StatusFound, "")
		resp.Header = http.Header{"Location": {m.to}}
		return resp, nil
	}
	return interestResponse(r, 200, strings.ReplaceAll(named(profileFeed(recheckTime, "new", breadTitles(8)...), "Bread Notes"), "https://source.example.org/", cmp.Or(m.links, "https://source.example.org/"))), nil
}

func TestRecheckLeavesOutASiteThatChanged(t *testing.T) {
	t.Parallel()
	german := make([]string, 8)
	for i := range german {
		german[i] = fmt.Sprintf("Nummer %d: Heute backen wir ein Brot mit Roggenmehl und Sauerteig, das schmeckt der ganzen Familie immer wieder sehr gut", i)
	}
	feed := func(title string, titles []string) http.RoundTripper {
		return &profileServer{reply: func(*http.Request) (int, string) { return 200, named(profileFeed(recheckTime, "x", titles...), title) }}
	}
	for name, c := range map[string]struct {
		web  http.RoundTripper
		want string
	}{
		"moved":             {movedServer{to: "https://parked-names.com/feed"}, "moved"},
		"its own subdomain": {movedServer{to: "https://blog.bread-notes.org/feed"}, ""},
		"a feed service":    {movedServer{"https://feeds.feed-service.com/bread", "https://bread-notes.org/"}, ""},
		"German":            {feed("Bread Notes", german), "language"},
		"betting":           {feed("Bread Notes", betTitles(8)), "spam"},
		"one bad bet":       {feed("Bread Notes", append(betTitles(1), breadTitles(8)...)), ""},
		"filler, renamed":   {feed("Growth Hub", fillerTitles()), "subject"},
		"renamed only":      {feed("The Daily Crumb", breadTitles(8)), ""},
		"too few to tell":   {feed("Growth Hub", fillerTitles()[:3]), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _ := recheckHarness(t)
			good := h.app.Fetcher.Client.Transport
			h.app.Fetcher.Client.Transport = c.web
			first := recheck(t, h, recheckTime)
			if first.why != c.want || first.failures != 0 || !shows(t, h) {
				t.Fatalf("first look: %+v", first)
			}
			if c.want == "" {
				return
			}
			if len(first.stories) != 0 || first.etag != "" || first.sense != "" {
				t.Fatalf("kept something from the new owner: %+v", first)
			}
			// The second look comes a day later, not a week.
			if again := recheck(t, h, recheckTime.Add(23*time.Hour)); again.doubts != 1 {
				t.Fatal("looked again too soon")
			}
			if second := recheck(t, h, recheckTime.Add(25*time.Hour)); second.doubts != 2 || shows(t, h) {
				t.Fatalf("still shown: %+v", second)
			}
			h.app.Fetcher.Client.Transport = good
			if back := recheck(t, h, recheckTime.Add(20*24*time.Hour)); back.doubts != 0 || back.why != "" || !shows(t, h) {
				t.Fatalf("not back once it is itself again: %+v", back)
			}
		})
	}
}

// A site that was never in English is not out for that, and says what it is in.
func TestRecheckKeepsASiteInItsOwnLanguage(t *testing.T) {
	t.Parallel()
	h, server := recheckHarness(t)
	web, _ := h.app.smallWeb()
	web.bySite["bread-notes.org"].Language = "Spanish"
	titles := make([]string, 8)
	for i := range titles {
		titles[i] = fmt.Sprintf("Receta %d: pan con harina de centeno y masa madre para toda la familia, muy sabroso y sencillo", i)
	}
	server.reply = func(*http.Request) (int, string) {
		return 200, named(profileFeed(recheckTime, "x", titles...), "Bread Notes")
	}
	if c := recheck(t, h, recheckTime); c.why == "language" {
		t.Fatalf("%+v", c)
	}
	if !strings.Contains(h.request(2, "GET", "/wander/bread-notes.org", nil).Body.String(), "bread-notes.org · Spanish") {
		t.Fatal("the page does not say what language it is in")
	}
}

func TestRecheckContactsNobodyWhenOff(t *testing.T) {
	t.Parallel()
	h, server := recheckHarness(t)
	if err := h.store.SetWanderRefresh(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	if c := recheck(t, h, recheckTime); server.count() != 0 || c.checked != 0 {
		t.Fatal("asked although it is off")
	}
	if on, err := testStore(t).WanderRefreshEnabled(t.Context()); err != nil || on {
		t.Fatal("a new server starts with it on", err)
	}
}

// A site someone here follows is not asked again.
func TestRecheckUsesFollowedStories(t *testing.T) {
	t.Parallel()
	h, server := recheckHarness(t)
	f := recommendationSource(t, h.store, 3, "bread", false)
	tasteExec(t, h.store, "UPDATE feeds SET url=? WHERE id=?", breadSite, f.ID)
	for i, title := range breadTitles(7) {
		tasteExec(t, h.store, "INSERT INTO entries(feed_id,key,title,body,url,published) VALUES(?,?,?,'',?,?)", f.ID, fmt.Sprint("b", i), title, fmt.Sprintf("https://bread-notes.org/%d", i), recheckTime.Unix()-int64(i))
	}
	if c := recheck(t, h, recheckTime); server.count() != 0 || len(c.stories) != webStories || c.stories[0].URL != "https://bread-notes.org/0" {
		t.Fatalf("%d %+v", server.count(), c)
	}
}

func TestRecheckTakesTheLongestWaitingOneAtATime(t *testing.T) {
	t.Parallel()
	h, server := recheckHarness(t)
	tasteExec(t, h.store, "UPDATE small_web_checks SET checked=?", recheckTime.Add(-60*24*time.Hour).Unix())
	tasteExec(t, h.store, "UPDATE small_web_checks SET checked=checked-100 WHERE feed='https://friend.example/feed'")
	tasteExec(t, h.store, "INSERT INTO small_web_checks(feed,checked) VALUES(?,?)", breadSite, recheckTime.Add(-90*24*time.Hour).Unix())
	if recheck(t, h, recheckTime); server.count() != 1 || server.asked[0] != breadSite {
		t.Fatal(server.asked)
	}
}

// Addresses can be long, and each "&" takes six characters in JSON. A site
// with five of those is stored with fewer pages.
func TestRecheckStoresVeryLongAddresses(t *testing.T) {
	t.Parallel()
	h, server := recheckHarness(t)
	long := "https://bread-notes.org/?" + strings.Repeat("a&", 1000) + "n="
	server.reply = func(*http.Request) (int, string) {
		return 200, strings.ReplaceAll(named(profileFeed(recheckTime, "x", breadTitles(8)...), "Bread Notes"), "https://source.example.org/x/", html.EscapeString(long))
	}
	c := recheck(t, h, recheckTime)
	if c.checked != recheckTime.Unix() || c.failures != 0 || len(c.stories) == 0 || len(c.stories) >= webStories || !strings.HasSuffix(c.stories[0].URL, "n=0") {
		t.Fatalf("checked %d, failures %d, %d pages", c.checked, c.failures, len(c.stories))
	}
}

// A site whose result cannot be stored does not hold up the others.
func TestRecheckGoesOnAfterAResultItCannotStore(t *testing.T) {
	t.Parallel()
	h, server := recheckHarness(t)
	tasteExec(t, h.store, "UPDATE small_web_checks SET checked=? WHERE feed='https://friend.example/feed'", recheckTime.Add(-60*24*time.Hour).Unix())
	tasteExec(t, h.store, "CREATE TRIGGER stop BEFORE INSERT ON small_web_checks WHEN NEW.stories<>'[]' AND NEW.feed='"+breadSite+"' BEGIN SELECT RAISE(ABORT,'injected'); END")
	if err := h.app.recheckWeb(t.Context(), recheckTime); err == nil {
		t.Fatal("the failure is not reported")
	}
	if c := recheck(t, h, recheckTime.Add(time.Minute)); c.checked != recheckTime.Unix() || c.failures != 1 {
		t.Fatalf("%+v", c)
	}
	if n := server.count(); n != 1 {
		t.Fatal("asked the same site again, or another one twice", server.asked)
	}
	checks, err := h.store.webChecks(t.Context())
	if err != nil || checks["https://friend.example/feed"].checked != recheckTime.Add(time.Minute).Unix() {
		t.Fatal("the next site was not checked", err)
	}
}

// A failed write leaves the last check as it was.
func TestRecheckKeepsTheLastResultWhenItCannotSave(t *testing.T) {
	t.Parallel()
	h, _ := recheckHarness(t)
	before := recheck(t, h, recheckTime)
	tasteExec(t, h.store, "CREATE TRIGGER stop BEFORE UPDATE ON small_web_checks BEGIN SELECT RAISE(ABORT,'injected'); END")
	if err := h.app.recheckWeb(t.Context(), recheckTime.Add(9*24*time.Hour)); err == nil {
		t.Fatal("no error")
	}
	after, err := h.store.webChecks(t.Context())
	if err != nil || after[breadSite].checked != before.checked || !slices.Equal(after[breadSite].stories, before.stories) {
		t.Fatal(after[breadSite], err)
	}
	h.app.smallWeb = func() (*smallWeb, error) { return nil, errors.New("damaged") }
	if err := h.app.recheckWeb(t.Context(), recheckTime); err == nil {
		t.Fatal("no error for a damaged list")
	}
}

func TestSmallWebCheckSchemaRejectsBadRows(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	for _, statement := range []string{
		"INSERT INTO small_web_checks(feed) VALUES('')",
		"INSERT INTO small_web_checks(feed,checked) VALUES('https://a.example',-1)",
		"INSERT INTO small_web_checks(feed,why,doubts) VALUES('https://a.example','bored',1)",
		"INSERT INTO small_web_checks(feed,doubts) VALUES('https://a.example',1)",
		"INSERT INTO small_web_checks(feed,why) VALUES('https://a.example','moved')",
		"INSERT INTO small_web_checks(feed,stories) VALUES('https://a.example','{}')",
		"UPDATE instance_options SET wander_refresh=2",
	} {
		if _, err := s.DB.Exec(statement); err == nil {
			t.Errorf("accepted %s", statement)
		}
	}
}

func TestWanderRefreshUpgrade(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	tasteExec(t, s, "DROP TABLE small_web_checks; ALTER TABLE instance_options DROP COLUMN wander_refresh; PRAGMA user_version=38")
	dir := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upgraded.Close() }()
	if on, err := upgraded.WanderRefreshEnabled(t.Context()); err != nil || on {
		t.Fatal(on, err)
	}
	if checks, err := upgraded.webChecks(t.Context()); err != nil || len(checks) != 0 {
		t.Fatal(checks, err)
	}
}

func TestAdminWanderSwitch(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t)
	admin := h.request(1, "GET", "/admin", nil).Body.String()
	for _, want := range []string{`id="wander"`, "0 of 41 sites checked on this server.", "contacts 41 small sites", `action="/admin/wander"`} {
		if !strings.Contains(admin, want) {
			t.Errorf("admin page lacks %q", want)
		}
	}
	if strings.Contains(admin, "checked><span>Check the small sites") {
		t.Error("it starts on")
	}
	if w := h.request(2, "POST", "/admin/wander", url.Values{"enabled": {"true"}}); w.Code != http.StatusForbidden {
		t.Errorf("a member changed the switch: %d", w.Code)
	}
	if err := h.store.SetWanderRefresh(t.Context(), 2, true); err == nil {
		t.Error("the store let a member change it")
	}
	if w := h.request(1, "POST", "/admin/wander", url.Values{"enabled": {"true"}, "csrf": {"bogus"}}); w.Code != http.StatusForbidden {
		t.Errorf("a forged form changed the switch: %d", w.Code)
	}
	for _, bad := range []url.Values{{"enabled": {"yes"}}, {"enabled": {"true", "true"}}} {
		if w := h.request(1, "POST", "/admin/wander", bad); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", bad, w.Code)
		}
	}
	for _, on := range []bool{true, false} {
		form := url.Values{}
		if on {
			form.Set("enabled", "true")
		}
		w := h.request(1, "POST", "/admin/wander", form)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin?notice=wander-refresh#wander" {
			t.Fatal(w.Code, w.Header().Get("Location"))
		}
		if got := strings.Contains(h.request(1, "GET", "/admin?notice=wander-refresh", nil).Body.String(), "checked><span>Check the small sites"); got != on {
			t.Fatal("the switch shows", got)
		}
	}
}

// The shipped senses have to be from the net that ships with them, or every
// site starts without one.
func TestShippedSitesHaveASense(t *testing.T) {
	t.Parallel()
	web, err := loadSmallWeb()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range web.sites {
		if _, ok := topics.ParseSense(s.Sense); ok {
			n++
		} else if s.Sense != "" {
			t.Error(s.Site, "has a sense from another net")
		}
	}
	if n < len(web.sites)*9/10 {
		t.Fatal("only", n, "of", len(web.sites))
	}
}

func FuzzRenamed(f *testing.F) {
	f.Add("Bread Notes", "bread-notes.org", "Lucky Spins")
	f.Add("", "", "\xff\x00")
	f.Fuzz(func(t *testing.T, title, site, feed string) {
		s := &webSite{Title: title, Site: site}
		if s.renamed(title) && len(tellingWords(title)) > 0 {
			t.Fatal("a site is not its own namesake")
		}
		s.renamed(feed)
		s.leadsHome(feed)
	})
}
