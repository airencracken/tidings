// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Many writers publish the sites they read, as an OPML file their pages
// announce with rel="blogroll" or as an ordinary page of links. Tidings
// looks for that list only when a member asks about one site, using the same
// public-only transport as adding a source, and follows nothing by itself.

const (
	blogrollLimit    = 8 * time.Second
	blogrollRequests = 6
	// blogrollShown is how many sites of a list one page shows.
	blogrollShown = 250
	// blogrollKept bounds how much of a very long list is read.
	blogrollKept = 500
	// blogrollLeast is how many other sites a page of links must name
	// before it counts as a list; one stray link is not one.
	blogrollLeast = 2
)

type blogrollLink struct {
	URL, Title, Host string
	// Feed marks an address the list itself gives as a feed.
	Feed bool
}

type blogrollView struct {
	Site, Host string
	// Page is where the list was found; empty when there was none.
	Page   string
	Failed bool
	Links  []blogrollLink
	// Total counts the sites the member does not follow yet, and Known the
	// ones left out because they do.
	Total, Known int
}

// siteHost names a site for comparing addresses: its host without "www.".
func siteHost(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
}

// sharedHosts hold many writers at one host, told apart by path.
var sharedHosts = []string{"medium.com", "dev.to", "write.as", "bearblog.dev", "feeds.feedburner.com", "feeds2.feedburner.com"}

// linkKey is what makes two entries of a list the same site.
func (l blogrollLink) key() string {
	if l.Feed || slices.Contains(sharedHosts, l.Host) {
		u, err := url.Parse(l.URL)
		if err != nil {
			return l.URL
		}
		return l.Host + strings.TrimRight(u.EscapedPath(), "/") + "?" + u.RawQuery
	}
	return l.Host
}

// notWriters are hosts a page of links names for other reasons than reading
// them: sharing, profiles, code, shops and page furniture.
var notWriters = []string{
	"facebook.com", "twitter.com", "x.com", "linkedin.com", "instagram.com", "threads.net", "bsky.app", "t.co", "t.me", "reddit.com",
	"youtube.com", "youtu.be", "pinterest.com", "goodreads.com", "github.com", "gitlab.com", "wikipedia.org", "wikimedia.org",
	"wordpress.org", "gravatar.com", "creativecommons.org", "archive.org", "web.archive.org", "amazon.com", "paypal.com", "patreon.com",
	"mastodon.social", "brid.gy", "ko-fi.com", "google.com", "apple.com", "doubleclick.net", "feedburner.com",
}

// blogrollPage is what one page says about the sites its writer reads.
type blogrollPage struct {
	// lists are OPML files; pages are same-site pages likely to be a list,
	// likeliest first.
	lists []string
	pages []blogrollCandidate
	links []blogrollLink
}

type blogrollCandidate struct {
	address string
	score   int
}

// listScore grades how much a link's words and address read like a list of
// sites: 3 for a blogroll, 2 for "sites I read", 1 for a plain links page.
func listScore(label, path string) int {
	label = strings.ToLower(strings.Join(strings.Fields(label), " "))
	name := strings.ToLower(strings.Trim(path, "/"))
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSuffix(strings.TrimSuffix(name, ".html"), ".htm")
	name = strings.NewReplacer("-", " ", "_", " ").Replace(name)
	best := 0
	for _, text := range []string{label, name} {
		switch {
		case strings.Contains(text, "blogroll") || strings.Contains(text, "blog roll"):
			best = max(best, 3)
		case len(text) <= 40 && (strings.HasSuffix(text, " i read") || strings.HasSuffix(text, " i follow") || strings.HasSuffix(text, " i like") || text == "what i read"):
			best = max(best, 2)
		case slices.Contains([]string{"links", "following", "friends", "reading list", "webring", "other blogs", "favorite blogs", "recommended blogs", "recommendations"}, text):
			best = max(best, 1)
		}
	}
	return best
}

// readBlogrollPage collects the lists, candidate pages and outside links of
// one page. Navigation, headers and footers name candidates but their
// outside links are page furniture, not reading.
func readBlogrollPage(body []byte, address *url.URL) (blogrollPage, error) {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return blogrollPage{}, err
	}
	var page blogrollPage
	var candidates []blogrollCandidate
	home, base := siteHost(address.String()), address
	seen, hosts := map[string]bool{}, map[string]bool{}
	resolve := func(href string) *url.URL {
		ref, err := url.Parse(strings.TrimSpace(href))
		if err != nil {
			return nil
		}
		clean, err := WebURL(base.ResolveReference(ref).String())
		if err != nil {
			return nil
		}
		u, err := url.Parse(clean)
		if err != nil {
			return nil
		}
		u.Fragment = ""
		return u
	}
	own := publisherDomain(home)
	addList := func(u *url.URL) {
		if u != nil && !slices.Contains(page.lists, u.String()) && len(page.lists) < blogrollRequests {
			page.lists = append(page.lists, u.String())
		}
	}
	anchor := func(n *html.Node, furniture bool) {
		u := resolve(nodeAttr(n, "href"))
		if u == nil {
			return
		}
		label := plainText(linkText(n), 120)
		if strings.HasSuffix(strings.ToLower(u.Path), ".opml") {
			addList(u)
			return
		}
		host := siteHost(u.String())
		if host == home {
			if score := listScore(label, u.Path); score > 0 && !seen[u.String()] && u.String() != address.String() {
				seen[u.String()] = true
				candidates = append(candidates, blogrollCandidate{u.String(), score})
			}
			return
		}
		link := blogrollLink{URL: u.String(), Title: siteTitle(label, host), Host: host}
		if furniture || publisherDomain(host) == own || slices.Contains(strings.Fields(strings.ToLower(nodeAttr(n, "rel"))), "me") || len(label) < 2 || len(page.links) >= blogrollKept || hosts[link.key()] ||
			slices.Contains(notWriters, publisherDomain(host)) && !slices.Contains(sharedHosts, host) {
			return
		}
		hosts[link.key()] = true
		page.links = append(page.links, link)
	}
	hasBase := false
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, furniture bool) {
		if n.Type == html.ElementNode {
			switch n.DataAtom {
			case atom.Script, atom.Style, atom.Noscript, atom.Template:
				return
			case atom.Nav, atom.Header, atom.Footer:
				furniture = true
			case atom.Base:
				if u := resolve(nodeAttr(n, "href")); u != nil && !hasBase {
					hasBase, base = true, u
				}
			case atom.Link:
				if slices.Contains(strings.Fields(strings.ToLower(nodeAttr(n, "rel"))), "blogroll") {
					addList(resolve(nodeAttr(n, "href")))
				}
			case atom.A:
				anchor(n, furniture)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, furniture)
		}
	}
	walk(doc, false)
	slices.SortStableFunc(candidates, func(a, b blogrollCandidate) int { return cmp.Compare(b.score, a.score) })
	page.pages = candidates
	return page, nil
}

// linkText is a link's own words, bounded.
func linkText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if b.Len() > 512 {
			return
		}
		if n.Type == html.TextNode {
			b.WriteString(html.EscapeString(n.Data))
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// opmlLinks reads the feeds of a published list. Unlike an import, entries
// Tidings cannot use are left out rather than refusing the whole file.
func opmlLinks(data []byte) []blogrollLink {
	doc, err := decodeOPML(data)
	if err != nil {
		return nil
	}
	var links []blogrollLink
	seen := map[string]bool{}
	var walk func([]outline)
	walk = func(items []outline) {
		for _, o := range items {
			if len(links) >= blogrollKept {
				return
			}
			if address, err := WebURL(o.URL); err == nil {
				link := blogrollLink{URL: address, Title: cleanTitle(cmp.Or(o.Title, o.Text), 120), Host: siteHost(address), Feed: true}
				link.Title = cmp.Or(link.Title, link.Host)
				if !seen[link.key()] {
					seen[link.key()] = true
					links = append(links, link)
				}
			}
			walk(o.Children)
		}
	}
	walk(doc.Outlines)
	return links
}

// siteTitle drops a site's own address from the end of its name, which
// lists often print beside it; the card shows the host already.
func siteTitle(label, host string) string {
	words := strings.Fields(label)
	if n := len(words); n > 1 {
		last := strings.ToLower(strings.Trim(words[n-1], "()"))
		if _, after, ok := strings.Cut(last, "://"); ok {
			last = after
		}
		if last = strings.TrimPrefix(last, "www."); last == host || strings.HasPrefix(last, host+"/") {
			return strings.Join(words[:n-1], " ")
		}
	}
	return label
}

// listsSites reports whether a page's links are mostly to whole sites. A
// page called "Links" or "Things I like" may as easily be a link blog,
// whose links go to articles; only a blogroll is taken at its word.
func listsSites(links []blogrollLink, score int) bool {
	if len(links) < blogrollLeast {
		return false
	}
	if score > 2 {
		return true
	}
	sites := 0
	for _, l := range links {
		u, err := url.Parse(l.URL)
		if err != nil {
			continue
		}
		path := strings.Trim(u.Path, "/")
		if path == "" || path == "blog" || strings.HasPrefix(path, "@") || strings.HasPrefix(path, "~") {
			sites++
		}
	}
	return sites*2 > len(links)
}

func looksLikeOPML(body []byte) bool {
	return bytes.Contains(bytes.ToLower(body[:min(len(body), 1024)]), []byte("<opml"))
}

// Blogroll looks on one site for the list of sites its writer reads. It
// returns where the list was found and its entries, or neither when the site
// answered but publishes none. It makes at most blogrollRequests requests.
func (f *Fetcher) Blogroll(ctx context.Context, address string) (string, []blogrollLink, error) {
	address, err := WebURL(address)
	if err != nil {
		return "", nil, err
	}
	asked := map[string]bool{}
	read := func(address string) ([]byte, *url.URL, error) {
		if asked[address] || len(asked) >= blogrollRequests {
			return nil, nil, errors.New("already asked enough")
		}
		asked[address] = true
		return f.readPage(ctx, address, "text/html, text/x-opml, application/xml;q=0.9, text/xml;q=0.9")
	}
	// fromLists tries the OPML files a page announces.
	fromLists := func(lists []string) (string, []blogrollLink) {
		for _, list := range lists {
			if body, at, err := read(list); err == nil && looksLikeOPML(body) {
				if links := opmlLinks(body); len(links) > 0 {
					return at.String(), links
				}
			}
		}
		return "", nil
	}
	u, _ := url.Parse(address)
	home := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}).String()
	var failure error
	answered := false
	for _, start := range slices.Compact([]string{address, home}) {
		body, at, err := read(start)
		if err != nil {
			failure = cmp.Or(failure, err)
			continue
		}
		answered = true
		if looksLikeOPML(body) {
			if links := opmlLinks(body); len(links) > 0 {
				return at.String(), links, nil
			}
			continue
		}
		page, err := readBlogrollPage(body, at)
		if err != nil {
			continue
		}
		if found, links := fromLists(page.lists); found != "" {
			return found, links, nil
		}
		if score := listScore("", at.Path); start != home && score > 0 && listsSites(page.links, score) {
			return at.String(), page.links, nil
		}
		candidates := page.pages
		if start == home {
			// Some sites publish a list at a customary address without
			// linking to it. These stay last, and must look like a list: a
			// site may answer an unknown address with its front page.
			for _, usual := range []string{"blogroll", ".well-known/recommendations.opml"} {
				candidates = append(candidates, blogrollCandidate{home + usual, 1})
			}
		}
		for _, candidate := range candidates {
			body, at, err := read(candidate.address)
			if err != nil {
				continue
			}
			if looksLikeOPML(body) {
				if links := opmlLinks(body); len(links) > 0 {
					return at.String(), links, nil
				}
				continue
			}
			list, err := readBlogrollPage(body, at)
			if err != nil {
				continue
			}
			if found, links := fromLists(list.lists); found != "" {
				return found, links, nil
			}
			if listsSites(list.links, candidate.score) {
				return at.String(), list.links, nil
			}
		}
	}
	if !answered {
		return "", nil, failure
	}
	return "", nil, nil
}

// unfollowedLinks drops the sites a member already follows and the asked
// site itself, and reports how many followed ones it dropped.
func unfollowedLinks(links []blogrollLink, feeds []Feed, asked string) ([]blogrollLink, int) {
	hosts, exact := map[string]bool{}, map[string]bool{}
	for _, f := range feeds {
		host := siteHost(f.URL)
		exact[blogrollLink{URL: f.URL, Host: host, Feed: true}.key()] = true
		if !slices.Contains(sharedHosts, host) {
			hosts[host] = true
		}
	}
	var out []blogrollLink
	known := 0
	for _, link := range links {
		switch {
		case link.Host == asked && !slices.Contains(sharedHosts, asked):
		case hosts[link.Host] || exact[link.key()]:
			known++
		default:
			out = append(out, link)
		}
	}
	return out, known
}

// sitesTheyRead shows the sites one site's writer says they read.
func (a *App) sitesTheyRead(w http.ResponseWriter, r *http.Request) {
	form := r.PostForm
	raw := strings.TrimSpace(form.Get("site"))
	if len(form["site"]) != 1 || raw == "" || form.Has("scope") {
		a.bad(w, r, "Enter one website address.")
		return
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	address, err := WebURL(raw)
	if err != nil {
		a.bad(w, r, "Enter a public website address, such as example.org.")
		return
	}
	feeds, err := a.Store.Feeds(r.Context(), current(r).User.ID, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), blogrollLimit)
	defer cancel()
	v := blogrollView{Site: address, Host: siteHost(address)}
	select {
	case a.previewSlots <- struct{}{}:
		var links []blogrollLink
		v.Page, links, err = a.Fetcher.Blogroll(ctx, address)
		<-a.previewSlots
		v.Failed = err != nil
		v.Links, v.Known = unfollowedLinks(links, feeds, v.Host)
	case <-ctx.Done():
		v.Failed = true
	}
	v.Total = len(v.Links)
	v.Links = v.Links[:min(blogrollShown, v.Total)]
	a.render(w, r, page{Kind: "blogroll", Title: "Sites " + v.Host + " reads", Blogroll: v}, http.StatusOK)
}

// favoriteSite is a source a member reads a lot, with the site to ask.
type favoriteSite struct{ Title, Site string }

// favoriteSites are the member's own most read and saved sources of the last
// month, for asking who their writers read.
func (s *Store) favoriteSites(ctx context.Context, uid int64, now time.Time, limit int) ([]favoriteSite, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT f.title,f.url,(SELECT e.url FROM entries e WHERE e.feed_id=f.id AND e.import_owner IS NULL ORDER BY e.published DESC,e.id DESC LIMIT 1)
 FROM subscriptions s JOIN feeds f ON f.id=s.feed_id JOIN entries n ON n.feed_id=f.id JOIN states st ON st.entry_id=n.id AND st.user_id=s.user_id
 WHERE s.user_id=? AND n.published>=? AND (st.read=1 OR st.saved=1) AND st.skipped=0
 GROUP BY f.id ORDER BY sum(st.read+3*st.saved) DESC,f.title,f.id LIMIT ?`, uid, now.Add(-30*24*time.Hour).Unix(), limit*3)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []favoriteSite
	seen := map[string]bool{}
	for rows.Next() {
		var title, feed, story string
		if err := rows.Scan(&title, &feed, &story); err != nil {
			return nil, err
		}
		site := sourceSite(feed, story)
		if site == "" || seen[site] || len(out) >= limit {
			continue
		}
		seen[site] = true
		out = append(out, favoriteSite{title, site})
	}
	return out, rows.Err()
}

// sourceSite is the home page behind a feed: its stories' host when they
// share the feed's domain, otherwise the feed's own host. A feed kept at a
// feed service has only its stories to go by.
func sourceSite(feed, story string) string {
	host := siteHost(feed)
	u, err := url.Parse(feed)
	if err != nil || host == "" {
		return ""
	}
	if s, err := url.Parse(story); err == nil && s.Host != "" &&
		(publisherDomain(siteHost(story)) == publisherDomain(host) || publisherDomain(host) == "feedburner.com") {
		u = s
	}
	if slices.Contains(sharedHosts, siteHost(u.String())) {
		return ""
	}
	site, err := WebURL((&url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}).String())
	if err != nil {
		return ""
	}
	return site
}

// siteOf is sourceSite for a stored source, from its newest story.
func (s *Store) siteOf(ctx context.Context, f Feed) (string, error) {
	var story string
	err := s.DB.QueryRowContext(ctx, `SELECT coalesce((SELECT url FROM entries WHERE feed_id=? AND import_owner IS NULL ORDER BY published DESC,id DESC LIMIT 1),'')`, f.ID).Scan(&story)
	return sourceSite(f.URL, story), err
}
