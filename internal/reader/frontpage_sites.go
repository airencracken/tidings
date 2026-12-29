// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// A site worth following is one that keeps coming back. Counting stories
// finds the largest newspapers and whichever company is in the news, so
// this counts months: a site must have reached a front page in at least
// siteMonths of the last twelve, with few enough stories that it is not
// simply everywhere.

const (
	siteMonths  = 4
	siteStories = 30
	// siteRecheck is how long what was learned about a site is used.
	siteRecheck = 45 * 24 * time.Hour
	// sitesOnLanding is how many Discover shows; its own page lists more.
	sitesOnLanding = 4
	sitesListed    = 48
)

// frontPageSites are the front pages themselves.
var frontPageSites = map[string]bool{"news.ycombinator.com": true, "ycombinator.com": true, "lobste.rs": true, "hnrss.org": true}

// sharedSites hold many people's work under one name, so coming back says
// nothing about any one of them.
var sharedSites = map[string]bool{
	"github.com": true, "gist.github.com": true, "gitlab.com": true, "codeberg.org": true, "sourceforge.net": true, "sr.ht": true,
	"youtube.com": true, "youtu.be": true, "vimeo.com": true, "twitch.tv": true, "twitter.com": true, "x.com": true, "xcancel.com": true,
	"nitter.net": true, "bsky.app": true, "threads.net": true, "mastodon.social": true, "facebook.com": true, "instagram.com": true,
	"linkedin.com": true, "reddit.com": true, "old.reddit.com": true, "medium.com": true, "substack.com": true, "dev.to": true,
	"arxiv.org": true, "biorxiv.org": true, "doi.org": true, "dl.acm.org": true, "wikipedia.org": true, "en.wikipedia.org": true,
	"archive.org": true, "web.archive.org": true, "archive.is": true, "archive.ph": true, "docs.google.com": true, "drive.google.com": true,
	"huggingface.co": true, "npmjs.com": true, "pypi.org": true, "crates.io": true, "kickstarter.com": true, "steampowered.com": true,
	"store.steampowered.com": true, "apps.apple.com": true, "play.google.com": true, "amazon.com": true,
	"devblogs.microsoft.com": true, "learn.microsoft.com": true, "support.apple.com": true, "developer.apple.com": true, "sites.google.com": true,
}

// largeOutlets are general news a reader already knows. Being linked often
// is not a reason to suggest them; the directory lists news on its own.
var largeOutlets = map[string]bool{
	"nytimes.com": true, "washingtonpost.com": true, "wsj.com": true, "ft.com": true, "bloomberg.com": true, "reuters.com": true,
	"apnews.com": true, "bbc.com": true, "bbc.co.uk": true, "theguardian.com": true, "economist.com": true, "cnn.com": true,
	"nbcnews.com": true, "cbsnews.com": true, "abcnews.go.com": true, "foxnews.com": true, "cnbc.com": true, "npr.org": true,
	"cbc.ca": true, "latimes.com": true, "politico.com": true, "politico.eu": true, "axios.com": true, "theatlantic.com": true,
	"newyorker.com": true, "time.com": true, "forbes.com": true, "fortune.com": true, "businessinsider.com": true, "usatoday.com": true,
	"independent.co.uk": true, "telegraph.co.uk": true, "aljazeera.com": true, "dw.com": true, "lemonde.fr": true, "spiegel.de": true,
	"finance.yahoo.com": true, "news.yahoo.com": true, "msn.com": true, "sfgate.com": true, "nypost.com": true, "theglobeandmail.com": true,
}

// notReading says whether a site is one people link to for something other
// than its writing: a shared host, a large outlet, or a page of outages.
func notReading(site string) bool {
	return sharedSites[site] || largeOutlets[site] || strings.HasPrefix(site, "status.") || strings.HasSuffix(publisherDomain(site), "status.com")
}

// recurringSite is a site that kept reaching a front page.
type recurringSite struct {
	Site, Story, Address string
	Months, Stories      int
	Sources              []string
	// Of is how many months the count is out of, fewer than twelve while
	// this server's history is short.
	Of int
	// Feed, Title and Profile are what the site's own check found.
	Feed, Title string
	Profile     TopicProfile
	Checked     int64
}

// Evidence says how often the site came back, in a sentence.
func (r recurringSite) Evidence() string {
	var names []string
	for _, source := range r.Sources {
		names = append(names, frontName(source))
	}
	return fmt.Sprintf("On %s in %d of the last %d months", strings.Join(names, " or "), r.Months, r.Of)
}

// recurringSites are the sites that came back in enough different months,
// most months first, with their most upvoted story.
func (s *Store) recurringSites(ctx context.Context, now time.Time) ([]recurringSite, error) {
	today := now.UTC().Format(dayLayout)
	since := now.UTC().AddDate(0, 0, -frontHistory).Format(dayLayout)
	rows, err := s.DB.QueryContext(ctx, `
WITH recent AS (
 SELECT site,source,title,url,points,CAST((julianday(?)-julianday(day))/30 AS INTEGER) AS month
 FROM frontpage_stories WHERE day>? AND day<=?
), counted AS (
 SELECT site,count(DISTINCT month) AS months,count(DISTINCT url) AS stories,max(source='hn') AS hn,max(source='lobsters') AS lobsters
 FROM recent GROUP BY site HAVING months>=? AND stories<=?
)
SELECT c.site,c.months,c.stories,c.hn,c.lobsters,
 (SELECT r.title FROM recent r WHERE r.site=c.site ORDER BY r.points DESC,r.url LIMIT 1),
 (SELECT r.url FROM recent r WHERE r.site=c.site ORDER BY r.points DESC,r.url LIMIT 1),
 (SELECT min(12,max(1,CAST((julianday(?)-julianday(min(day)))/30 AS INTEGER)+1)) FROM frontpage_stories WHERE day>?),
 coalesce(f.feed,''),coalesce(f.title,''),coalesce(f.profile,''),coalesce(f.checked,0)
FROM counted c LEFT JOIN frontpage_sites f ON f.site=c.site
ORDER BY c.months DESC,c.stories DESC,c.site`, today, since, today, siteMonths, siteStories, today, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var sites []recurringSite
	for rows.Next() {
		var r recurringSite
		var hn, lobsters bool
		var profile string
		if err := rows.Scan(&r.Site, &r.Months, &r.Stories, &hn, &lobsters, &r.Story, &r.Address, &r.Of, &r.Feed, &r.Title, &profile, &r.Checked); err != nil {
			return nil, err
		}
		if notReading(r.Site) {
			continue
		}
		if hn {
			r.Sources = append(r.Sources, frontHN)
		}
		if lobsters {
			r.Sources = append(r.Sources, frontLobsters)
		}
		if profile != "" && json.Unmarshal([]byte(profile), &r.Profile) == nil {
			for i := range r.Profile.Terms {
				r.Profile.Terms[i].Stem = wordStem(r.Profile.Terms[i].Word)
			}
		}
		sites = append(sites, r)
	}
	return sites, rows.Err()
}

// directorySites are the sites the directory already lists, by the host
// name of their feed and the name it is registered under, so a feed at
// feeds.example.org also covers example.org.
func directorySites(addresses []string) map[string]bool {
	sites := map[string]bool{}
	for _, address := range addresses {
		site := siteOf(address)
		sites[site] = true
		if domain := publisherDomain(site); strings.HasPrefix(site, "feeds.") || strings.HasPrefix(site, "rss.") {
			sites[domain] = true
		}
	}
	return sites
}

func (a *App) catalogSites() map[string]bool {
	addresses := make([]string, 0, len(a.Catalog))
	for _, item := range a.Catalog {
		addresses = append(addresses, item.URL)
	}
	return directorySites(addresses)
}

// checkFrontSite looks at the next recurring site this server knows nothing
// about, or has not looked at lately, for a feed and what it writes about.
func (a *App) checkFrontSite(ctx context.Context, now time.Time) error {
	sites, err := a.Store.recurringSites(ctx, now)
	if err != nil {
		return err
	}
	listed := a.catalogSites()
	for _, site := range sites {
		if listed[site.Site] || site.Checked > 0 && now.Sub(time.Unix(site.Checked, 0)) < siteRecheck {
			continue
		}
		fetchCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		found := a.siteFeed(fetchCtx, site, now)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A site that did not answer this time keeps the feed it had.
		_, err := a.Store.DB.ExecContext(ctx, `INSERT INTO frontpage_sites(site,checked,feed,title,profile) VALUES(?,?,?,?,?)
 ON CONFLICT(site) DO UPDATE SET checked=excluded.checked,
 feed=CASE WHEN excluded.feed='' THEN feed ELSE excluded.feed END,title=CASE WHEN excluded.feed='' THEN title ELSE excluded.title END,
 profile=CASE WHEN excluded.feed='' THEN profile ELSE excluded.profile END`, site.Site, now.Unix(), found.Feed, found.Title, found.profile)
		return err
	}
	return nil
}

type siteFinding struct{ Feed, Title, profile string }

// siteFeed finds the feed a site links to from its home page or, since some
// home pages do not, from the story that reached the front page.
func (a *App) siteFeed(ctx context.Context, site recurringSite, now time.Time) siteFinding {
	for _, address := range []string{"https://" + site.Site + "/", site.Address} {
		feeds, err := a.Fetcher.Discover(ctx, address)
		if err != nil {
			continue
		}
		for _, feed := range feeds[:min(3, len(feeds))] {
			if name := strings.ToLower(feed.URL + " " + feed.Title); strings.Contains(name, "comments") {
				continue
			}
			result, err := a.Fetcher.Fetch(ctx, feed.URL, "", "")
			if err != nil || !postedSince(result.Feed.Entries, now.AddDate(-1, 0, 0)) {
				continue
			}
			profile, err := json.Marshal(ProfileStories(result.Feed.Entries, now))
			if err != nil || len(feed.URL) > 2048 {
				continue
			}
			title := truncateRunes(plainText(cmp.Or(result.Feed.Title, site.Site), 300), 300)
			return siteFinding{Feed: feed.URL, Title: cmp.Or(title, site.Site), profile: string(profile)}
		}
	}
	return siteFinding{}
}

func postedSince(entries []Entry, since time.Time) bool {
	return slices.ContainsFunc(entries, func(e Entry) bool { return e.Published >= since.Unix() })
}

// siteSuggestion is a recurring site as Discover shows it.
type siteSuggestion struct {
	finding
	Site, Evidence, Story string
}

// siteSuggestions are the recurring sites with a feed that this member does
// not follow and has not turned down, closest to their reading first. With
// nothing to go on yet, the ones that came back most lead.
func (a *App) siteSuggestions(ctx context.Context, uid int64, now time.Time) ([]siteSuggestion, error) {
	on, err := a.Store.FrontPagesEnabled(ctx)
	if err != nil || !on {
		return nil, err
	}
	sites, err := a.Store.recurringSites(ctx, now)
	if err != nil || len(sites) == 0 {
		return nil, err
	}
	feeds, err := a.Store.Feeds(ctx, uid, false)
	if err != nil {
		return nil, err
	}
	var addresses []string
	for _, f := range feeds {
		addresses = append(addresses, f.URL)
	}
	hidden, err := a.Store.hiddenSites(ctx, uid)
	if err != nil {
		return nil, err
	}
	listed, followed := a.catalogSites(), directorySites(addresses)
	bySite := map[string]recurringSite{}
	profiles := map[string]TopicProfile{}
	var items []Suggestion
	for _, site := range sites {
		if site.Feed == "" || listed[site.Site] || followed[site.Site] || followed[siteOf(site.Feed)] || slices.Contains(hidden, site.Site) || bySite[site.Feed].Site != "" {
			continue
		}
		bySite[site.Feed], profiles[site.Feed] = site, site.Profile
		items = append(items, Suggestion{Title: site.Title, URL: site.Feed})
	}
	phrases, err := a.Store.savedInterests(ctx, uid)
	if err != nil {
		return nil, err
	}
	topics, err := a.Store.interestProfile(ctx, uid, now, phrases)
	if err != nil {
		return nil, err
	}
	taste, err := a.Store.readingTaste(ctx, uid, now)
	if err != nil {
		return nil, err
	}
	set, err := a.profiles(ctx)
	if err != nil {
		return nil, err
	}
	ranked := rankDirectory(items, map[string]bool{"": true}, nil, finderView{}, topics, directoryRanking{profiles: profiles, space: set.space, taste: taste})
	if len(topics) == 0 && len(taste.like) == 0 {
		for _, item := range items {
			ranked = append(ranked, finding{Suggestion: item, Host: siteOf(item.URL), Profile: profiles[item.URL]})
		}
	}
	var out []siteSuggestion
	for _, f := range ranked[:min(sitesListed, len(ranked))] {
		site := bySite[f.URL]
		out = append(out, siteSuggestion{finding: f, Site: site.Site, Evidence: site.Evidence(), Story: site.Story})
	}
	return out, nil
}

func (s *Store) hiddenSites(ctx context.Context, uid int64) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT site FROM frontpage_hidden WHERE user_id=? ORDER BY site", uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var sites []string
	for rows.Next() {
		var site string
		if err := rows.Scan(&site); err != nil {
			return nil, err
		}
		sites = append(sites, site)
	}
	return sites, rows.Err()
}

// recurringView is the page listing every recurring site.
type recurringView struct {
	Sites  []siteSuggestion
	Hidden []string
	Status frontStatus
}

// recurringPage serves GET /discover/recurring.
func (a *App) recurringPage(w http.ResponseWriter, r *http.Request) {
	ctx, uid := r.Context(), current(r).User.ID
	var v recurringView
	var err error
	if v.Status, err = a.Store.frontStatus(ctx); err == nil {
		v.Sites, err = a.siteSuggestions(ctx, uid, time.Now())
	}
	if err == nil {
		v.Hidden, err = a.Store.hiddenSites(ctx, uid)
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.render(w, r, page{Title: "Sites that keep coming up", Kind: "recurring", Recurring: v, Notice: notice(r)}, http.StatusOK)
}

var errNotRecurring = errors.New("choose a site from the list")

// hideSite turns a recurring site down for one member, or brings it back.
func (s *Store) hideSite(ctx context.Context, uid int64, site string, hide bool) error {
	query := "DELETE FROM frontpage_hidden WHERE user_id=? AND site=?"
	if hide {
		query = `INSERT INTO frontpage_hidden(user_id,site) SELECT ?,site FROM frontpage_sites WHERE site=? ON CONFLICT DO UPDATE SET site=site`
	}
	result, err := s.DB.ExecContext(ctx, query, uid, site)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, errNotRecurring)
	}
	return nil
}

// changeSite serves POST /discover/recurring/hide and /show.
func (a *App) changeSite(hide bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(r.PostForm["site"]) != 1 {
			a.bad(w, r, "Choose a site from the list")
			return
		}
		err := a.Store.hideSite(r.Context(), current(r).User.ID, r.PostForm.Get("site"), hide)
		if errors.Is(err, errNotRecurring) {
			a.bad(w, r, "Choose a site from the list")
			return
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
		notice := "site-shown"
		if hide {
			notice = "site-hidden"
		}
		http.Redirect(w, r, "/discover/recurring?notice="+notice, http.StatusSeeOther)
	}
}
