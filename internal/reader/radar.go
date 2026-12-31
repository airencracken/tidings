// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
)

type radarView struct {
	Days, Query  string
	Sites, Saved bool
	Scanned      int
	Results      []*citation
}

type mention struct {
	ID, Published    int64
	Publisher, Story string
	Saved            bool
}

type citation struct {
	URL, Title, Domain, Topic  string
	Sources                    []mention
	Publishers, Stories, Saves int
	domains                    map[string]bool
	last                       int64
	score                      int
}

func (a *App) radar(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	for k, v := range q {
		if len(v) != 1 || !slices.Contains([]string{"days", "q", "view", "saved", "notice"}, k) {
			a.bad(w, r, "Choose each filter once.")
			return
		}
	}
	days := q.Get("days")
	if days == "" {
		days = "7"
	}
	period := map[string]int{"1": 1, "7": 7, "30": 30}[days]
	if err != nil || period == 0 || !slices.Contains([]string{"", "sites", "links"}, q.Get("view")) || (q.Has("saved") && q.Get("saved") != "1") {
		a.bad(w, r, "Choose a valid link filter.")
		return
	}
	v := radarView{Days: days, Sites: q.Get("view") == "sites", Saved: q.Has("saved")}
	if strings.TrimSpace(q.Get("q")) != "" {
		v.Query, err = readInterest(q["q"])
		if err != nil {
			a.bad(w, r, err.Error())
			return
		}
	}
	if err := a.Store.linkRadar(r.Context(), current(r).User.ID, time.Now(), period, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Kind: "radar", Title: "Link radar", Radar: v}, http.StatusOK)
}

func hostDomain(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return publisherDomain(strings.ToLower(u.Hostname()))
}

// writerHosts give each writer a name of their own under one domain.
var writerHosts = []string{"substack.com", "medium.com", "wordpress.com", "tumblr.com", "beehiiv.com", "ghost.io"}

// citedSite is the site an address belongs to: its domain, or the writer's own
// name on a host many writers share.
func citedSite(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	host := strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
	domain := publisherDomain(host)
	if host != domain && slices.Contains(writerHosts, domain) {
		return host
	}
	return domain
}

// worthFollowing says whether a cited site could be one to follow, not a
// place that holds everyone's videos, code or posts, a shop, or a large
// outlet the reader already knows.
func worthFollowing(site string) bool {
	return site != "" && !notReading(site) && !slices.Contains(notWriters, site) && !slices.Contains(writerHosts, site)
}

// Use the same story visibility, skip, source and mute rules as All stories.
// Scan stored feed excerpts only. A publisher cannot cause an outbound request.
func (s *Store) linkRadar(ctx context.Context, uid int64, now time.Time, days int, v *radarView) error {
	phrases, err := s.savedInterests(ctx, uid)
	if err != nil {
		return err
	}
	topics, err := s.interestProfile(ctx, uid, now, phrases)
	if err != nil {
		return err
	}
	followed := map[string]bool{}
	if v.Sites {
		feeds, err := s.Feeds(ctx, uid, false)
		if err != nil {
			return err
		}
		for _, f := range feeds {
			followed[citedSite(f.URL)] = true
		}
	}
	where, args := entryWhere(uid, Filter{View: "all", Since: now.Add(-time.Duration(days) * 24 * time.Hour).Unix(), Until: now.Unix() + 1})
	if v.Saved {
		where += " AND st.saved=1"
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.title,e.published,e.url,substr(e.body_html,1,16384),f.title,f.url,coalesce(st.saved,0)
 FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE `+where+` ORDER BY e.published DESC,e.id DESC LIMIT 500`, append([]any{uid}, args...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	found := map[string]*citation{}
	terms := strings.Fields(catalogSearchText(v.Query))
	for rows.Next() {
		var m mention
		var address, body, feed string
		if err := rows.Scan(&m.ID, &m.Story, &m.Published, &address, &body, &m.Publisher, &feed, &m.Saved); err != nil {
			return err
		}
		v.Scanned++
		source := hostDomain(feed)
		if source == "" {
			continue
		}
		for _, link := range outboundLinks(address, m.Story, body, source) {
			site := citedSite(link.URL)
			if v.Sites {
				// Everyone links to YouTube and GitHub, which says nothing
				// about what to follow.
				if !worthFollowing(site) {
					continue
				}
				link.Domain = site
			} else if u, err := url.Parse(link.URL); err == nil && strings.Trim(u.Path, "/") == "" && u.RawQuery == "" && !worthFollowing(site) {
				continue
			}
			if followed[site] || len(terms) > 0 && !matchesCatalogTerms(catalogSearchText(link.Title+" "+link.Domain+" "+m.Story+" "+m.Publisher), terms) {
				continue
			}
			key := link.URL
			if v.Sites {
				key = site
			}
			c := found[key]
			if c == nil {
				c = &citation{URL: link.URL, Title: link.Title, Domain: link.Domain, domains: map[string]bool{}}
				found[key] = c
			}
			if c.last == m.ID {
				continue
			}
			c.last = m.ID
			c.Stories++
			if m.Saved {
				c.Saves++
			}
			if !c.domains[source] {
				c.domains[source] = true
				c.Publishers++
				if len(c.Sources) < 4 {
					c.Sources = append(c.Sources, m)
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range found {
		if len(topics) > 0 {
			interest, score := bestInterest(topics, c.Title, c.Sources[0].Story)
			if score > 0 && interest.Penalty == 0 {
				c.Topic = interest.Phrase
				c.score = score
			}
		}
		v.Results = append(v.Results, c)
	}
	// Independent publishers come first. A repeated footer from a single
	// newsletter cannot outweigh even two different referring publishers.
	slices.SortFunc(v.Results, func(a, b *citation) int {
		return cmp.Or(cmp.Compare(b.Publishers, a.Publishers), cmp.Compare(min(2, b.Saves), min(2, a.Saves)), cmp.Compare(b.score, a.score), cmp.Compare(b.Sources[0].Published, a.Sources[0].Published), cmp.Compare(a.URL, b.URL))
	})
	if !v.Sites {
		// Show different sites before a second link from the same roundup.
		seen := map[string]bool{}
		var more, first []*citation
		for _, c := range v.Results {
			if seen[c.Domain] && c.Publishers == 1 {
				more = append(more, c)
			} else {
				first = append(first, c)
				seen[c.Domain] = true
			}
		}
		v.Results = append(first, more...)
	}
	v.Results = v.Results[:min(30, len(v.Results))]
	return nil
}

// An aggregator's main link counts, as do named anchors inside the feed.
// Ignore fragment variants, sharing controls, and common subscription boilerplate.
func outboundLinks(address, title, body, source string) []citation {
	var links []citation
	add := func(raw, label string) {
		label = strings.Join(strings.Fields(label), " ")
		if len(label) < 3 || strings.ContainsAny(label, "\x00") {
			return
		}
		address, err := WebURL(raw)
		if err != nil {
			return
		}
		u, _ := url.Parse(CleanArticleURL(address))
		u.Fragment = ""
		u.Host = strings.ToLower(u.Host)
		domain := publisherDomain(u.Hostname())
		if domain == source || domain == "" || slices.Contains([]string{"facebook.com", "twitter.com", "x.com", "linkedin.com", "instagram.com", "t.co", "feedburner.com", "doubleclick.net"}, domain) {
			return
		}
		path := strings.ToLower(u.Path)
		for _, bad := range []string{"unsubscribe", "/share/", "/intent/", "/privacy", "/preferences", "/optout", "/login", "/track/"} {
			if strings.Contains(path, bad) {
				return
			}
		}
		switch strings.ToLower(label) {
		case "unsubscribe", "view in browser", "click here", "read more", "privacy policy", "subscribe", "share", "comments", "advertise":
			return
		}
		links = append(links, citation{URL: u.String(), Title: plainText(label, 150), Domain: domain})
	}
	add(address, title)
	z := html.NewTokenizer(strings.NewReader(body))
	var href string
	var text strings.Builder
	for tries := 0; tries < 64 && len(links) < 16; {
		switch z.Next() {
		case html.ErrorToken:
			return links
		case html.StartTagToken:
			name, attr := z.TagName()
			if string(name) != "a" {
				continue
			}
			tries++
			text.Reset()
			href = ""
			for attr {
				key, val, more := z.TagAttr()
				attr = more
				if string(key) == "href" {
					href = string(val)
				}
			}
		case html.TextToken:
			if href != "" && text.Len() < 512 {
				text.Write(z.Text())
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			if string(name) == "a" && href != "" {
				add(href, text.String())
				href = ""
			}
		}
	}
	return links
}
