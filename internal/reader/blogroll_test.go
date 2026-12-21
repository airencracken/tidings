// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const blogrollOPML = `<?xml version="1.0"?><opml version="2.0"><head><title>Reading</title></head><body>
<outline text="Friends"><outline text="Ana writes" type="rss" xmlUrl="https://ana.example.net/feed.xml"/>
<outline text="Ana again" type="rss" xmlUrl="https://www.ana.example.net/feed.xml/"/>
<outline title="Bo &amp; co" text="ignored" xmlUrl="https://bo.example.com/rss"/></outline>
<outline text="Inside" xmlUrl="http://127.0.0.1/feed"/><outline text="Odd" xmlUrl="javascript:alert(1)"/>
<outline text="" xmlUrl="https://untitled.example.com/atom.xml"/></body></opml>`

// blogSites answers for a small web of pages and records what was asked.
type blogSites struct {
	mu    sync.Mutex
	pages map[string]string
	asked []string
}

func (b *blogSites) fetcher() *Fetcher {
	return &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.asked = append(b.asked, r.URL.String())
		page, ok := b.pages[r.URL.String()]
		if !ok {
			return interestResponse(r, 404, ""), nil
		}
		return interestResponse(r, 200, page), nil
	})}}
}

func linkHosts(links []blogrollLink) string {
	var hosts []string
	for _, l := range links {
		hosts = append(hosts, l.Host)
	}
	return strings.Join(hosts, " ")
}

const blogrollLinks = `<nav><a href="https://nav.example.com/">Sister site</a></nav>
<main><a href="https://one.example.com/">One</a> <a href="https://www.one.example.com/about">One again</a>
<a href="https://two.example.net/blog"><b>Two</b> &amp; more</a> <a href="https://github.com/writer">My code</a>
<a href="https://mastodon.example/">M</a> <a href="/colophon">Colophon</a>
<a href="https://medium.com/@ana">Ana</a> <a href="https://medium.com/@bo">Bo at Medium</a></main>
<footer><a href="https://theme.example.com/">Theme</a></footer><script>"<a href='https://script.example.com/'>no</a>"</script>`

func TestBlogrollIsFound(t *testing.T) {
	t.Parallel()
	const fromPage = "one.example.com two.example.net medium.com medium.com"
	const fromOPML = "ana.example.net bo.example.com untitled.example.com"
	for _, c := range []struct {
		name, ask string
		pages     map[string]string
		page      string
		hosts     string
	}{
		{"announced OPML", "https://blog.example.org/post", map[string]string{
			"https://blog.example.org/post":         `<head><link rel="alternate blogroll" type="text/xml" href="/reading.opml"></head>`,
			"https://blog.example.org/reading.opml": blogrollOPML,
		}, "https://blog.example.org/reading.opml", fromOPML},
		{"OPML on another host", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":         `<link rel="blogroll" href="https://lists.example.net/me.opml">`,
			"https://lists.example.net/me.opml": blogrollOPML,
		}, "https://lists.example.net/me.opml", fromOPML},
		{"the list itself", "https://blog.example.org/me.xml", map[string]string{
			"https://blog.example.org/me.xml": blogrollOPML,
		}, "https://blog.example.org/me.xml", fromOPML},
		{"a page named in the menu", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":          `<nav><a href="/links">Links</a><a href="/blogroll/">Blogroll</a></nav><a href="https://ad.example.com/">Ad</a>`,
			"https://blog.example.org/links":     blogrollOPML,
			"https://blog.example.org/blogroll/": blogrollLinks,
		}, "https://blog.example.org/blogroll/", fromPage},
		{"the page itself", "https://blog.example.org/sites-i-read.html", map[string]string{
			"https://blog.example.org/sites-i-read.html": blogrollLinks,
		}, "https://blog.example.org/sites-i-read.html", fromPage},
		{"from an article by way of the home page", "https://blog.example.org/2026/a-post", map[string]string{
			"https://blog.example.org/2026/a-post": `<main><a href="https://cited.example.com/">A source</a><a href="https://cited2.example.com/">Another</a></main>`,
			"https://blog.example.org/":            `<a href="/reading">Blogs I read</a>`,
			"https://blog.example.org/reading":     blogrollLinks,
		}, "https://blog.example.org/reading", fromPage},
		{"OPML linked from the list page", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":          `<a href="/blogroll">Blogroll</a>`,
			"https://blog.example.org/blogroll":  `<a href="/full.opml">Download</a>` + blogrollLinks,
			"https://blog.example.org/full.opml": blogrollOPML,
		}, "https://blog.example.org/full.opml", fromOPML},
		{"no list", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/": `<main><a href="https://cited.example.com/">A source</a><a href="https://b.example.com/">Another</a></main>`,
		}, "", ""},
		{"a link blog called Links", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":      `<a href="/links">Links</a>`,
			"https://blog.example.org/links": `<a href="https://a.example.com/2026/story">Story</a><a href="https://b.example.net/essay">Essay</a><a href="https://c.example.net/">Site</a>`,
		}, "", ""},
		{"a link blog called Things I like", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":      `<a href="/liked">Things I like</a>`,
			"https://blog.example.org/liked": `<a href="https://a.example.com/2026/story">Story</a><a href="https://b.example.net/essay">Essay</a>`,
		}, "", ""},
		{"a plain links page of sites", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":      `<a href="/links">Links</a>`,
			"https://blog.example.org/links": `<a href="https://a.example.com/">A site</a><a href="https://b.example.net/blog/">B site</a><a href="https://c.example.net/essay">C essay</a>`,
		}, "https://blog.example.org/links", "a.example.com b.example.net c.example.net"},
		{"a customary address nobody links to", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":         `<p>Hello</p>`,
			"https://blog.example.org/blogroll": `<a href="https://a.example.com/">A site</a><a href="https://b.example.net/">B site</a>`,
		}, "https://blog.example.org/blogroll", "a.example.com b.example.net"},
		{"well-known recommendations", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":                                 `<p>Hello</p>`,
			"https://blog.example.org/.well-known/recommendations.opml": blogrollOPML,
		}, "https://blog.example.org/.well-known/recommendations.opml", fromOPML},
		{"the writer's own places", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":         `<a href="/blogroll">Blogroll</a>`,
			"https://blog.example.org/blogroll": `<a href="https://notes.example.org/">My notes</a><a rel="me noopener" href="https://social.example.net/@me">Me</a><a href="https://a.example.com/">A site</a><a href="https://b.example.net/">B site</a>`,
		}, "https://blog.example.org/blogroll", "a.example.com b.example.net"},
		{"a links page with one link", "https://blog.example.org/", map[string]string{
			"https://blog.example.org/":      `<a href="/links">Links</a>`,
			"https://blog.example.org/links": `<a href="https://only.example.com/">Only</a>`,
		}, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sites := &blogSites{pages: c.pages}
			page, links, err := sites.fetcher().Blogroll(t.Context(), c.ask)
			if err != nil || page != c.page || linkHosts(links) != c.hosts {
				t.Errorf("found %q with %q (%v)", page, linkHosts(links), err)
			}
			if len(sites.asked) > blogrollRequests {
				t.Errorf("asked %d times", len(sites.asked))
			}
		})
	}
}

func TestBlogrollLabels(t *testing.T) {
	t.Parallel()
	page, err := readBlogrollPage([]byte(blogrollLinks), mustURL(t, "https://blog.example.org/links"))
	if err != nil || len(page.links) != 4 {
		t.Fatal(page.links, err)
	}
	if page.links[1].Title != "Two & more" || page.links[1].URL != "https://two.example.net/blog" || page.links[1].Feed {
		t.Errorf("%+v", page.links[1])
	}
	links := opmlLinks([]byte(blogrollOPML))
	if len(links) != 3 || links[1].Title != "Bo & co" || links[2].Title != "untitled.example.com" || !links[0].Feed {
		t.Errorf("%+v", links)
	}
}

func TestSiteTitle(t *testing.T) {
	t.Parallel()
	for _, c := range [][3]string{
		{"11ty Blog www.11ty.dev/blog", "11ty.dev", "11ty Blog"},
		{"Ada (https://Ada.is)", "ada.is", "Ada"},
		{"ada.is", "ada.is", "ada.is"},
		{"Notes on ada.island", "ada.is", "Notes on ada.island"},
		{"Plain name", "ada.is", "Plain name"},
		{"", "ada.is", ""},
	} {
		if got := siteTitle(c[0], c[1]); got != c[2] {
			t.Errorf("%q at %s: %q", c[0], c[1], got)
		}
	}
}

func mustURL(t *testing.T, address string) *url.URL {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// A hostile or broken site costs a few requests to public addresses at most.
func TestBlogrollAdversarialSites(t *testing.T) {
	t.Parallel()
	var many strings.Builder
	for i := range 50 {
		fmt.Fprintf(&many, `<link rel="blogroll" href="/list%d.opml"><a href="/links?%d">Links</a>`, i, i)
	}
	sites := &blogSites{pages: map[string]string{"https://trap.example.org/": many.String()}}
	if page, links, err := sites.fetcher().Blogroll(t.Context(), "https://trap.example.org/"); err != nil || page != "" || links != nil {
		t.Error(page, links, err)
	}
	if len(sites.asked) != blogrollRequests {
		t.Errorf("asked %d times, want %d", len(sites.asked), blogrollRequests)
	}
	inside := &blogSites{pages: map[string]string{"https://trap.example.org/": `<base href="http://127.0.0.1/"><link rel="blogroll" href="http://169.254.169.254/latest"><a href="http://localhost/links">Links</a><a href="secret.opml">x</a><a href="file:///etc/passwd">Blogroll</a>`}}
	if page, _, err := inside.fetcher().Blogroll(t.Context(), "https://trap.example.org/"); err != nil || page != "" {
		t.Error(page, err)
	}
	for _, address := range inside.asked {
		if !strings.HasPrefix(address, "https://trap.example.org/") {
			t.Error("asked", address)
		}
	}
	for _, address := range []string{"http://127.0.0.1/", "file:///etc/passwd", "https://example.org:9090/", ""} {
		none := &blogSites{}
		if _, _, err := none.fetcher().Blogroll(t.Context(), address); err == nil || len(none.asked) != 0 {
			t.Errorf("%q: asked %v, %v", address, none.asked, err)
		}
	}
	if _, _, err := (&blogSites{}).fetcher().Blogroll(t.Context(), "https://gone.example.org/"); err == nil {
		t.Error("an unreachable site was reported as having no list")
	}
	entity := `<!DOCTYPE opml [<!ENTITY x SYSTEM "file:///etc/passwd">]><opml><body><outline text="&x;" xmlUrl="https://a.example.org/f"/></body></opml>`
	deep := "<opml><body>" + strings.Repeat("<outline>", 40) + strings.Repeat("</outline>", 40) + "</body></opml>"
	var long strings.Builder
	long.WriteString("<opml><body>")
	for i := range blogrollKept + 50 {
		fmt.Fprintf(&long, `<outline text="s" xmlUrl="https://s%d.example.org/f"/>`, i)
	}
	long.WriteString("</body></opml>")
	if opmlLinks([]byte(entity)) != nil || opmlLinks([]byte(deep)) != nil || opmlLinks([]byte("<opml")) != nil {
		t.Error("an unsafe list was read")
	}
	if n := len(opmlLinks([]byte(long.String()))); n != blogrollKept {
		t.Errorf("kept %d of a long list", n)
	}
}

func TestSitesTheyReadPage(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	const route = "/discover/blogroll"
	sites := &blogSites{pages: map[string]string{
		"https://blog.example.org/":      `<a href="/links">Links</a>`,
		"https://blog.example.org/links": blogrollLinks + `<a href="https://blog2.example.net/">"><script>alert(1)</script></a>`,
		"https://quiet.example.org/":     `<p>Hello</p>`,
	}}
	h.app.Fetcher = sites.fetcher()
	for _, form := range []url.Values{nil, {"site": {""}}, {"site": {"a.example.org", "b.example.org"}}, {"site": {"http://127.0.0.1/"}}, {"site": {"file:///etc/passwd"}}, {"site": {"blog.example.org"}, "scope": {"household"}}} {
		if w := h.request(2, "POST", route, form); w.Code != 400 {
			t.Errorf("%v: %d", form, w.Code)
		}
	}
	if w := h.request(2, "POST", route, url.Values{"csrf": {"forged"}, "site": {"blog.example.org"}}); w.Code != 403 {
		t.Error("forged form", w.Code)
	}
	if w := h.request(0, "POST", route, url.Values{"site": {"blog.example.org"}}); w.Code != 303 && w.Code != 403 {
		t.Error("signed out", w.Code)
	}
	if w := h.request(2, "GET", route, nil); w.Code != 405 && w.Code != 404 {
		t.Error("a link can start a lookup", w.Code)
	}
	if len(sites.asked) != 0 {
		t.Fatal("a refused request contacted", sites.asked)
	}
	// Member 2 follows one listed site, member 3 another.
	for uid, address := range map[int64]string{2: "https://www.two.example.net/feed.xml", 3: "https://one.example.com/feed"} {
		if err := h.store.Subscribe(t.Context(), uid, []Feed{{URL: address}}, false); err != nil {
			t.Fatal(err)
		}
	}
	w := h.request(2, "POST", route, url.Values{"site": {" blog.example.org "}})
	body := w.Body.String()
	for _, want := range []string{"Sites blog.example.org reads", `name="only" value="https://one.example.com/"`, `name="pick" value="https://medium.com/@ana"`, "leaving out 1 you do", `action="/discover/compare"`, `name="website" value="1"`} {
		if w.Code != 200 || !strings.Contains(body, want) {
			t.Errorf("%d, lacks %q", w.Code, want)
		}
	}
	if strings.Contains(body, `value="https://two.example.net/blog"`) || strings.Contains(body, "<script>alert(1)") {
		t.Error("offered a followed site, or let a label through as HTML")
	}
	if feeds, err := h.store.Feeds(t.Context(), 2, false); err != nil || len(feeds) != 1 {
		t.Error("looking followed something", err)
	}
	if body := h.request(2, "POST", route, url.Values{"site": {"quiet.example.org"}}).Body.String(); !strings.Contains(body, "No list found on quiet.example.org") {
		t.Error("no answer for a site without a list")
	}
	if body := h.request(2, "POST", route, url.Values{"site": {"absent.example.org"}}).Body.String(); !strings.Contains(body, "could not read absent.example.org") {
		t.Error("no answer for an unreachable site")
	}
}

func TestUnfollowedLinks(t *testing.T) {
	t.Parallel()
	link := func(address string, feed bool) blogrollLink {
		return blogrollLink{URL: address, Host: siteHost(address), Feed: feed}
	}
	feeds := []Feed{{URL: "https://medium.com/feed/@ana"}, {URL: "https://www.known.example.org/rss"}}
	links := []blogrollLink{link("https://medium.com/@bo", false), link("https://medium.com/feed/@ana/", true), link("https://known.example.org/", false), link("https://asked.example.org/other", false), link("https://new.example.org/", false)}
	got, known := unfollowedLinks(links, feeds, "asked.example.org")
	if known != 2 || linkHosts(got) != "medium.com new.example.org" {
		t.Fatal(linkHosts(got), known)
	}
}

func TestSourceSite(t *testing.T) {
	t.Parallel()
	for _, c := range [][3]string{
		{"https://example.org/feed", "https://blog.example.org/a", "https://blog.example.org/"},
		{"https://news.example.org/rss", "https://elsewhere.example.com/story", "https://news.example.org/"},
		{"https://feeds.feedburner.com/writer", "https://writer.example.net/post", "https://writer.example.net/"},
		{"https://feeds.feedburner.com/writer", "", ""},
		{"https://medium.com/feed/@ana", "https://medium.com/@ana/post", ""},
		{"https://example.org/feed", "javascript:alert(1)", "https://example.org/"},
		{"::", "", ""},
	} {
		if got := sourceSite(c[0], c[1]); got != c[2] {
			t.Errorf("%s, %s: %q", c[0], c[1], got)
		}
	}
}

// The landing page offers the reader's own favorites and contacts nobody.
func TestDiscoverOffersFavoriteSites(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Error("contacted", r.URL)
		return nil, errors.New("network")
	})
	now := time.Now()
	add := func(uid int64, name string, read, saved, skipped int, at time.Time) {
		f := Feed{URL: "https://" + name + ".example.net/feed", Title: name}
		if err := h.store.Subscribe(t.Context(), uid, []Feed{f}, false); err != nil {
			t.Fatal(err)
		}
		if err := h.store.DB.QueryRow("SELECT id FROM feeds WHERE url=?", f.URL).Scan(&f.ID); err != nil {
			t.Fatal(err)
		}
		story := recommendationStory(t, h.store, f.ID, 0, "Story from "+name, at)
		tasteExec(t, h.store, "INSERT INTO states(user_id,entry_id,read,saved,skipped) VALUES(?,?,?,?,?)", uid, story, read, saved, skipped)
	}
	add(2, "readonce", 1, 0, 0, now.Add(-time.Hour))
	add(2, "savedone", 0, 1, 0, now.Add(-time.Hour))
	add(2, "skippedone", 1, 0, 1, now.Add(-time.Hour))
	add(2, "longago", 1, 1, 0, now.Add(-60*24*time.Hour))
	add(3, "theirs", 1, 1, 0, now.Add(-time.Hour))
	favorites, err := h.store.favoriteSites(t.Context(), 2, now, 4)
	if err != nil || !slices.Equal(favorites, []favoriteSite{{"savedone", "https://savedone.example.net/"}, {"readonce", "https://readonce.example.net/"}}) {
		t.Fatal(favorites, err)
	}
	if one, err := h.store.favoriteSites(t.Context(), 2, now, 1); err != nil || len(one) != 1 {
		t.Fatal(one, err)
	}
	body := h.request(2, "GET", "/discover", nil).Body.String()
	if !strings.Contains(body, `name="site" value="https://savedone.example.net/"`) || strings.Contains(body, "theirs.example.net") {
		t.Error("the landing page offers the wrong sites")
	}
	if strings.Contains(h.request(2, "GET", "/discover?q=lenses", nil).Body.String(), `id="readers-title"`) {
		t.Error("search results show the landing extras")
	}
	var id int64
	if err := h.store.DB.QueryRow("SELECT id FROM feeds WHERE title='readonce'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.request(2, "GET", fmt.Sprintf("/source/%d", id), nil).Body.String(), `name="site" value="https://readonce.example.net/"`) {
		t.Error("the source page does not offer to look")
	}
}

// One card's button checks that source alone and reports its real rate.
func TestLookingAtOneSource(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	var feed strings.Builder
	feed.WriteString(`<rss><channel><title>Daily</title>`)
	for i := range 40 {
		at := time.Now().Add(-time.Duration(i) * 24 * time.Hour)
		fmt.Fprintf(&feed, `<item><title>Day %d</title><link>https://daily.example.org/%d</link><pubDate>%s</pubDate></item>`, i, i, at.Format(time.RFC1123Z))
	}
	feed.WriteString(`</channel></rss>`)
	var mu sync.Mutex
	asked := 0
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		asked++
		return interestResponse(r, 200, feed.String()), nil
	})
	first, second := h.app.Catalog[0].URL, h.app.Catalog[1].URL
	const compare = "/discover/compare"
	for _, form := range []url.Values{{"only": {first, second}}, {"only": {"https://offlist.example/rss"}}, {"only": {first}, "website": {"1"}, "sites": {"a.example.org"}}, {"only": {""}}} {
		if w := h.request(2, "POST", compare, form); w.Code != 400 {
			t.Errorf("%v: %d", form, w.Code)
		}
	}
	if asked != 0 {
		t.Fatal("a refused form contacted a publisher")
	}
	w := h.request(2, "POST", compare, url.Values{"only": {first}, "pick": {second}})
	body := w.Body.String()
	if w.Code != 200 || asked != 1 || strings.Count(body, `name="pick"`) != 1 || !strings.Contains(body, "Day 0") || !strings.Contains(body, "About 7 stories a week") {
		t.Fatal(w.Code, asked, strings.Count(body, `name="pick"`))
	}
	if site := h.request(2, "POST", compare, url.Values{"only": {"https://daily.example.org/"}, "website": {"1"}}); site.Code != 200 || !strings.Contains(site.Body.String(), "About 7 stories a week") {
		t.Fatal("a website card shows no rate", site.Code)
	}
	if livePostingRate(nil, time.Now()) != "" {
		t.Error("an empty feed has a rate")
	}
}

func FuzzBlogrollPage(f *testing.F) {
	f.Add([]byte(blogrollLinks))
	f.Add([]byte(blogrollOPML))
	f.Add([]byte(`<base href="//x"><link rel=blogroll href="?"><a href="http://[::1]/links">Links`))
	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 1<<16 {
			return
		}
		at := mustURL(t, "https://blog.example.org/")
		page, err := readBlogrollPage(body, at)
		if err != nil {
			return
		}
		links := append(slices.Clone(page.links), opmlLinks(body)...)
		for _, l := range links {
			if !cleanWebAddress(l.URL) || l.Host == "" || strings.ContainsAny(l.Title, "\x00\n") {
				t.Fatalf("unsafe link %+v", l)
			}
		}
		addresses := slices.Clone(page.lists)
		for _, c := range page.pages {
			addresses = append(addresses, c.address)
		}
		for _, address := range addresses {
			if !cleanWebAddress(address) {
				t.Fatalf("unsafe address %q", address)
			}
		}
		if len(page.lists) > blogrollRequests || len(page.links) > blogrollKept {
			t.Fatal("unbounded")
		}
	})
}
