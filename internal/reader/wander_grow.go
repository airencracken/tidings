// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Wander grows from what members read: the sites their sources link to. While
// the owner lets Tidings check the small sites, it also looks at one of these
// about once a minute. It asks only for a site's home page and its feed, never
// for the address in a story, which may be a link to unsubscribe or sign in.
//
// Nobody picks these by hand, so the rule for what is a small site is strict:
// someone who writes about what they do says "I". Of the sites looked over by
// hand for the shipped list it kept 256 of 359, and let in 27 of the 238
// turned down, most of them personal sites too.

const (
	// linksFor is how long a link counts, and linksKept how many sites one
	// source can bring in, so that a link roundup does not crowd out the rest.
	linksFor  = 180 * 24 * time.Hour
	linksKept = 60
	linkBatch = 500
	// lookAgain is when to look once more at a site that was not fit to show.
	lookAgain = 90 * 24 * time.Hour
	// foundQuiet is how long ago its newest story may be, and foundWeekly
	// how many it may post in a week: more is a newsroom.
	foundQuiet   = 120 * 24 * time.Hour
	foundWeekly  = 6.0
	foundStories = 5
	// foundPersonal is how many of 100 words have to be "I", "my" or "me".
	foundPersonal = 1.2
)

// tendWeb is one minute's work on the small sites.
func (a *App) tendWeb(ctx context.Context, now time.Time) error {
	on, err := a.Store.WanderRefreshEnabled(ctx)
	if err != nil || !on {
		return err
	}
	return errors.Join(a.recheckWeb(ctx, now), a.collectSiteLinks(ctx, now), a.lookForSite(ctx, now))
}

// collectSiteLinks notes the sites that stories link to, in the stories that
// came since it last did. Private imports and saved pages are left out.
func (a *App) collectSiteLinks(ctx context.Context, now time.Time) error {
	type link struct {
		feed, seen int64
		site       string
	}
	// Story numbers are used again once the newest stories are deleted.
	var newest int64
	if err := a.Store.DB.QueryRowContext(ctx, "SELECT coalesce(max(id),0) FROM entries").Scan(&newest); err != nil {
		return err
	}
	if newest < a.linksRead {
		a.linksRead = 0
	}
	since := now.Add(-linksFor).Unix()
	for ctx.Err() == nil {
		rows, err := a.Store.DB.QueryContext(ctx, `SELECT e.id,e.feed_id,e.published,e.title,e.url,substr(e.body_html,1,16384),f.url FROM entries e JOIN feeds f ON f.id=e.feed_id
 WHERE e.id>? AND e.import_owner IS NULL AND e.site='' AND e.published BETWEEN ? AND ? ORDER BY e.id LIMIT ?`, a.linksRead, since, now.Unix(), linkBatch)
		if err != nil {
			return err
		}
		last, count := a.linksRead, 0
		var found []link
		for rows.Next() {
			var l link
			var title, address, body, feed string
			if err := rows.Scan(&last, &l.feed, &l.seen, &title, &address, &body, &feed); err != nil {
				_ = rows.Close()
				return err
			}
			count++
			for _, out := range outboundLinks(address, title, body, hostDomain(feed)) {
				if l.site = citedSite(out.URL); worthFollowing(l.site) && len(l.site) <= 253 && l.site != citedSite(feed) {
					found = append(found, l)
				}
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if count > 0 {
			tx, err := a.Store.DB.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			for _, l := range found {
				if err == nil {
					_, err = tx.ExecContext(ctx, `INSERT INTO site_links(feed_id,site,seen) SELECT id,?,? FROM feeds WHERE id=?
 ON CONFLICT(feed_id,site) DO UPDATE SET seen=max(seen,excluded.seen)`, l.site, l.seen, l.feed)
				}
			}
			for _, tidy := range []struct {
				query string
				args  []any
			}{
				{"DELETE FROM site_links WHERE seen<?", []any{since}},
				{`DELETE FROM site_links WHERE (feed_id,site) IN (SELECT feed_id,site FROM
 (SELECT feed_id,site,row_number() OVER(PARTITION BY feed_id ORDER BY seen DESC,site) AS place FROM site_links) WHERE place>?)`, []any{linksKept}},
				{"DELETE FROM small_web_checks WHERE feed IN (SELECT feed FROM found_sites WHERE small=1 AND site NOT IN (SELECT site FROM site_links))", nil},
				{"DELETE FROM found_sites WHERE site NOT IN (SELECT site FROM site_links)", nil},
			} {
				if err == nil {
					_, err = tx.ExecContext(ctx, tidy.query, tidy.args...)
				}
			}
			if err != nil {
				_ = tx.Rollback()
				return err
			}
			if err := tx.Commit(); err != nil {
				return err
			}
		}
		a.linksRead = last
		if count < linkBatch {
			return nil
		}
	}
	return ctx.Err()
}

// lookForSite looks at the next linked site this server knows nothing about.
// Those that most sources link to go first.
func (a *App) lookForSite(ctx context.Context, now time.Time) error {
	web, err := a.smallWeb()
	if err != nil {
		return err
	}
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT l.site FROM site_links l LEFT JOIN found_sites f ON f.site=l.site
 WHERE (f.site IS NULL OR f.small=0 AND f.again<=?) AND l.feed_id IN (SELECT feed_id FROM subscriptions UNION SELECT feed_id FROM group_feeds)
 GROUP BY l.site ORDER BY count(*) DESC,max(l.seen) DESC,l.site`, now.Unix())
	if err != nil {
		return err
	}
	listed, site := a.catalogSites(), ""
	for site == "" && rows.Next() {
		var one string
		if err := rows.Scan(&one); err != nil {
			_ = rows.Close()
			return err
		}
		if !listed[one] && web.bySite[one] == nil {
			site = one
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || site == "" {
		return err
	}
	lookCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	found, check := a.lookAtSite(lookCtx, site, now)
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if found != nil {
		// It may be known by another name already, with the same feed.
		known, err := a.Store.foundSites(ctx)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(slices.AppendSeq(slices.Clone(web.sites), maps.Values(known)), func(s *webSite) bool { return s.Feed == found.Feed && s.Site != site }) {
			found = nil
		}
	}
	if found != nil {
		// Without its pages it would not be shown, so they go first.
		if err := a.Store.saveWebCheck(ctx, found.Feed, check); err != nil {
			found = nil
		}
	}
	if found == nil {
		found = &webSite{Site: site}
	}
	_, err = a.Store.DB.ExecContext(ctx, `INSERT INTO found_sites(site,again,small,title,feed,sense) VALUES(?,?,?,?,?,?)
 ON CONFLICT(site) DO UPDATE SET again=excluded.again,small=excluded.small,title=excluded.title,feed=excluded.feed,sense=excluded.sense`,
		site, now.Add(lookAgain).Unix(), found.Small, found.Title, found.Feed, found.Sense)
	return err
}

// lookAtSite says whether a site is a small one that is fit to show. It
// returns nil when it is not, or when it has no feed to tell by.
func (a *App) lookAtSite(ctx context.Context, site string, now time.Time) (*webSite, webCheck) {
	s := &webSite{Site: site, URL: "https://" + site + "/", Small: true, Found: true}
	feeds, err := a.Fetcher.Discover(ctx, s.URL)
	if err != nil {
		return nil, webCheck{}
	}
	feeds = slices.DeleteFunc(feeds, func(f DiscoveredFeed) bool {
		return commentFeedAddress(f.URL) || strings.Contains(strings.ToLower(f.Title), "comments")
	})
	if len(feeds) == 0 {
		return nil, webCheck{}
	}
	result, err := a.Fetcher.Fetch(ctx, feeds[0].URL, "", "")
	if err != nil || len(result.Address) > 2048 {
		return nil, webCheck{}
	}
	entries := slices.Clone(result.Feed.Entries)
	slices.SortStableFunc(entries, func(a, b Entry) int { return cmp.Compare(b.Published, a.Published) })
	s.Feed, s.Title = result.Address, truncateRunes(cmp.Or(plainText(result.Feed.Title, 200), site), 200)
	stories := webStoriesOf(entries, now)
	switch {
	case len(entries) < foundStories || len(stories) < 2,
		!postedSince(entries, now.Add(-foundQuiet)),
		postingRate(entries, now) > foundWeekly,
		// Any page can name someone else's feed as its own.
		!s.leadsHome(result.Address) && !s.storiesLeadHome(entries),
		!inEnglish(entries), spammy(entries), !personal(entries):
		return nil, webCheck{}
	}
	s.Sense = storiesSense(entries).String()
	return s, webCheck{checked: now.Unix(), stories: stories, sense: s.Sense, etag: truncateRunes(result.ETag, 1024), modified: truncateRunes(result.Modified, 128)}
}

var (
	sayI  = regexp.MustCompile(`\b(?:I|my|My|me)\b`)
	sayWe = regexp.MustCompile(`(?i)\b(?:we|our|us)\b`)
)

// personal says whether stories read as one person's: with "I" often, and
// more often than "we". Too few words to tell are not enough.
func personal(entries []Entry) bool {
	words, i, we := 0, 0, 0
	for _, e := range entries[:min(30, len(entries))] {
		text := e.Title + " " + plainText(e.Body, 3000)
		words += len(strings.Fields(text))
		i += len(sayI.FindAllString(text, -1))
		we += len(sayWe.FindAllString(text, -1))
	}
	return words >= webLeastWords && i > we && 100*float64(i) >= foundPersonal*float64(words)
}

// foundSites are the small sites found through members' sources, by name.
func (s *Store) foundSites(ctx context.Context) (map[string]*webSite, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT site,title,feed,sense FROM found_sites WHERE small=1 ORDER BY site")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	found := map[string]*webSite{}
	for rows.Next() {
		one := &webSite{Small: true, Found: true}
		if err := rows.Scan(&one.Site, &one.Title, &one.Feed, &one.Sense); err != nil {
			return nil, err
		}
		one.URL = "https://" + one.Site + "/"
		found[one.Site] = one
	}
	return found, rows.Err()
}

// memberWeb is the small sites as one member sees them: the shipped ones, and
// those found through the sources they follow, with the links from those.
func (a *App) memberWeb(ctx context.Context, uid int64, now time.Time) (*smallWeb, error) {
	live, err := a.liveWeb(ctx)
	if err != nil {
		return nil, err
	}
	on, err := a.Store.WanderRefreshEnabled(ctx)
	if err != nil || !on {
		return live, err
	}
	found, err := a.Store.foundSites(ctx)
	if err != nil {
		return nil, err
	}
	checks, err := a.Store.webChecks(ctx)
	if err != nil {
		return nil, err
	}
	feeds, err := a.Store.Feeds(ctx, uid, false)
	if err != nil {
		return nil, err
	}
	followed := map[string]bool{} // By site: its feed may have two addresses.
	for _, f := range feeds {
		followed[citedSite(f.URL)] = true
	}
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT l.site,f.title,f.url FROM site_links l JOIN feeds f ON f.id=l.feed_id
 WHERE l.feed_id IN (`+followedFeeds+`) ORDER BY l.seen DESC,l.site,f.id`, uid, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	sites, at := slices.Clone(live.sites), map[string]int{}
	for i, s := range sites {
		at[s.Site] = i
	}
	add := func(s *webSite) int {
		at[s.Site] = len(sites)
		sites = append(sites, s)
		return at[s.Site]
	}
	mine := map[string]bool{} // Copied for this member, so safe to change.
	for rows.Next() {
		var site, title, feed string
		if err := rows.Scan(&site, &title, &feed); err != nil {
			return nil, err
		}
		if _, ok := at[site]; !ok {
			s := found[site]
			if s == nil || followed[site] {
				continue
			}
			c := checks[s.Feed]
			if c.out() != "" || len(c.stories) == 0 || c.checked <= now.Add(-webStoriesFor).Unix() {
				continue
			}
			s.Stories = c.stories
			add(s)
		}
		source := citedSite(feed)
		if source == "" || source == site {
			continue
		}
		i, ok := at[source]
		if !ok {
			i = add(&webSite{Site: source, Title: cmp.Or(title, source), URL: "https://" + source + "/", Feed: feed})
			mine[source] = true
		}
		if from := sites[i]; !slices.Contains(from.Recommends, site) && !slices.Contains(from.Mentions, site) {
			if !mine[source] {
				copied := *from
				copied.Mentions = slices.Clone(from.Mentions)
				sites[i], mine[source] = &copied, true
			}
			sites[i].Mentions = append(sites[i].Mentions, site)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return newSmallWeb(sites), nil
}

// linkedBy says which of a member's sources link to a site, or "".
func (w *smallWeb) linkedBy(s *webSite, r webReader) string {
	first, more := "", 0
	for _, from := range w.mentionedBy[s.Site] {
		if r.follows[from.Feed] {
			if first == "" {
				first = from.Title
			} else {
				more++
			}
		}
	}
	switch {
	case first == "":
		return ""
	case more == 0:
		return "Linked from " + first + ", which you follow"
	}
	return fmt.Sprintf("Linked from %s and %d more of your sources", first, more)
}
