// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/airencracken/tidings/internal/topics"
)

// The sites in Wander come with the release, and sites go away, get sold and
// get taken over. If the owner turns it on, Tidings looks at each about once a
// week, one at a time. A site that stops answering, or no longer seems to be
// itself, is left out until it is well again. The same visits bring in its
// newest pages.
//
// The limits were measured on 381 of the shipped sites: comparing the older
// half of each feed with the newer half says how far an honest site drifts,
// and with another site's how a takeover looks.

const (
	// webDownAfter is how many checks in a row may fail before a site is left
	// out, which is about a month.
	webDownAfter = 4
	// webDoubtAfter is how many checks in a row have to find a site changed.
	// The second comes a day after the first.
	webDoubtAfter = 2
	// webFlipped is how unlike its former self a site's subject may become:
	// 1 in 369 honest sites went below it, and half of the strangers.
	webFlipped = 0.0
	// webRenamed applies when the name changed as well. Only 3 honest sites
	// had a name that was not recognized, and none went below it.
	webRenamed = 0.4
	// webEnglish is the least share of common English words. The lowest
	// honest site had 0.10.
	webEnglish = 0.06
	// webSpam is the share of stories with words from the usual spam. Honest
	// sites had up to 0.10, and a casino in a stolen name has them in most.
	webSpam = 0.3
	// webLeastWords and webLeastStories are how much there has to be to judge.
	webLeastWords   = 100
	webLeastStories = 6
	webStories      = 5
	// webStoriesSize is what the database takes for a site's pages.
	webStoriesSize = 20480
	// webStoriesFor is how long the pages found by a check are shown when no
	// later one follows it.
	webStoriesFor = 60 * 24 * time.Hour
)

// webCheck is what the checks found out about one site.
type webCheck struct {
	checked, failures, doubts int64
	why, etag, modified       string
	stories                   []webStory
	sense                     string
}

// out says why a site is left out, or "" when it is not.
func (c webCheck) out() string {
	switch {
	case c.doubts >= webDoubtAfter:
		return map[string]string{"moved": "its address now leads to another site", "language": "it is no longer in English", "spam": "it is full of gambling or other spam now", "subject": "it is about something else now"}[c.why]
	case c.failures >= webDownAfter:
		return "it has not answered for about a month"
	}
	return ""
}

func (c webCheck) due(feed string, now time.Time) bool {
	if c.doubts > 0 && c.doubts < webDoubtAfter {
		return now.Sub(time.Unix(c.checked, 0)) >= 24*time.Hour
	}
	return profileDue(feed, c.checked, now)
}

// webCache is the sites with what the checks found, for one shipped list.
type webCache struct {
	mu       sync.Mutex
	from, to *smallWeb
	running  sync.Mutex
}

// WanderRefreshEnabled is the owner's switch for checking the small sites.
func (s *Store) WanderRefreshEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	err := s.DB.QueryRowContext(ctx, "SELECT wander_refresh FROM instance_options WHERE id=1").Scan(&enabled)
	return enabled, err
}

// SetWanderRefresh stores the owner's switch.
func (s *Store) SetWanderRefresh(ctx context.Context, actor int64, enabled bool) error {
	result, err := s.DB.ExecContext(ctx, `UPDATE instance_options SET wander_refresh=? WHERE id=1
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)`, enabled, actor)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, sql.ErrNoRows)
	}
	return nil
}

func (s *Store) webChecks(ctx context.Context) (map[string]webCheck, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT feed,checked,failures,doubts,why,etag,modified,stories,sense FROM small_web_checks")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	checks := map[string]webCheck{}
	for rows.Next() {
		var feed, stories string
		var c webCheck
		if err := rows.Scan(&feed, &c.checked, &c.failures, &c.doubts, &c.why, &c.etag, &c.modified, &stories, &c.sense); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(stories), &c.stories); err != nil {
			c.stories = nil // The shipped ones do.
		}
		checks[feed] = c
	}
	return checks, rows.Err()
}

// liveWeb is the shipped sites with what this server's checks found: without
// the ones that are gone, and with newer pages.
func (a *App) liveWeb(ctx context.Context) (*smallWeb, error) {
	shipped, err := a.smallWeb()
	if err != nil {
		return nil, err
	}
	a.webCache.mu.Lock()
	defer a.webCache.mu.Unlock()
	if a.webCache.from == shipped {
		return a.webCache.to, nil
	}
	checks, err := a.Store.webChecks(ctx)
	if err != nil {
		return nil, err
	}
	since := time.Now().Add(-webStoriesFor).Unix()
	sites := make([]*webSite, 0, len(shipped.sites))
	for _, s := range shipped.sites {
		c := checks[s.Feed]
		if c.out() != "" {
			continue
		}
		if len(c.stories) > 0 && c.checked > since {
			fresh := *s
			fresh.Stories = c.stories
			s = &fresh
		}
		sites = append(sites, s)
	}
	a.webCache.from, a.webCache.to = shipped, newSmallWeb(sites)
	return a.webCache.to, nil
}

func (a *App) forgetWeb() {
	a.webCache.mu.Lock()
	a.webCache.from = nil
	a.webCache.mu.Unlock()
}

// StartWanderRefresh does the next bit of work on the small sites in the
// background, unless some is already running.
func (a *App) StartWanderRefresh(now time.Time) {
	if a.ctx.Err() != nil || !a.webCache.running.TryLock() {
		return
	}
	a.wg.Go(func() {
		defer a.webCache.running.Unlock()
		if err := a.tendWeb(a.ctx, now); err != nil && a.ctx.Err() == nil {
			slog.Warn("small site check failed", "error", err)
		}
	})
}

// recheckWeb looks at the site that has waited longest, if one is due.
func (a *App) recheckWeb(ctx context.Context, now time.Time) error {
	on, err := a.Store.WanderRefreshEnabled(ctx)
	if err != nil || !on {
		return err
	}
	web, err := a.smallWeb()
	if err != nil {
		return err
	}
	checks, err := a.Store.webChecks(ctx)
	if err != nil {
		return err
	}
	found, err := a.Store.foundSites(ctx)
	if err != nil {
		return err
	}
	var next *webSite
	for _, s := range slices.AppendSeq(slices.Clone(web.sites), maps.Values(found)) {
		if checks[s.Feed].due(s.Feed, now) && (next == nil || checks[s.Feed].checked < checks[next.Feed].checked) {
			next = s
		}
	}
	if next == nil {
		return nil
	}
	c := checks[next.Feed]
	err = a.recheckSite(ctx, next, c, web.middle(), now)
	if err != nil && ctx.Err() == nil {
		// The site that waited longest goes first, so one whose result cannot
		// be stored would hold up all the others. Count it as no answer.
		c.checked, c.failures = now.Unix(), c.failures+1
		err = errors.Join(err, a.Store.saveWebCheck(ctx, next.Feed, c))
	}
	a.forgetWeb()
	return err
}

// recheckSite looks at one site and stores what it found, in one statement.
func (a *App) recheckSite(ctx context.Context, s *webSite, c webCheck, middle topics.Sense, now time.Time) error {
	// Someone here follows it: its stories are already on this server.
	entries, err := a.Store.followedStories(ctx, s.Feed)
	if err != nil {
		return err
	}
	c.checked = now.Unix()
	address, renamed := s.Feed, false
	if len(entries) == 0 {
		fetchCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		result, err := a.Fetcher.Fetch(fetchCtx, s.Feed, c.etag, c.modified)
		cancel()
		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case err == nil && (result.Unchanged || result.Status == http.StatusNotModified):
			c.failures = 0
			return a.Store.saveWebCheck(ctx, s.Feed, c)
		case err != nil || len(result.Feed.Entries) == 0:
			c.failures++
			return a.Store.saveWebCheck(ctx, s.Feed, c)
		}
		entries, address = result.Feed.Entries, result.Address
		c.etag, c.modified = truncateRunes(result.ETag, 1024), truncateRunes(result.Modified, 128)
		renamed = s.renamed(result.Feed.Title)
	}
	c.failures = 0
	entries = slices.Clone(entries)
	slices.SortStableFunc(entries, func(a, b Entry) int { return cmp.Compare(b.Published, a.Published) })
	known, had := topics.ParseSense(c.sense)
	if !had { // Never checked, or placed by an older net.
		known, had = topics.ParseSense(s.Sense)
	}
	sense := storiesSense(entries)
	why := ""
	switch {
	case !s.leadsHome(address) && !s.storiesLeadHome(entries):
		why = "moved"
	case s.Language == "" && !inEnglish(entries):
		why = "language"
	case spammy(entries):
		why = "spam"
	case had && len(entries) >= webLeastStories:
		if like := known.Toward(sense, middle); like < webFlipped || renamed && like < webRenamed {
			why = "subject"
		}
	}
	if c.why = why; why != "" {
		// Ask for the whole feed again next time, even if it has not changed.
		c.doubts, c.etag, c.modified = c.doubts+1, "", ""
		return a.Store.saveWebCheck(ctx, s.Feed, c)
	}
	c.doubts = 0
	if stories := webStoriesOf(entries, now); len(stories) > 0 {
		c.stories = stories
	}
	// People do move on to other subjects, a little at a time.
	if had {
		sense = topics.Middle([]topics.Sense{known, sense})
	}
	if len(entries) >= webLeastStories {
		c.sense = sense.String()
	}
	return a.Store.saveWebCheck(ctx, s.Feed, c)
}

func (s *Store) saveWebCheck(ctx context.Context, feed string, c webCheck) error {
	kept := append([]webStory{}, c.stories...)
	stories, err := json.Marshal(kept)
	for err == nil && len(stories) > webStoriesSize {
		// Very long addresses. The newest pages are first.
		kept = kept[:len(kept)-1]
		stories, err = json.Marshal(kept)
	}
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO small_web_checks(feed,checked,failures,doubts,why,etag,modified,stories,sense) VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(feed) DO UPDATE SET checked=excluded.checked,failures=excluded.failures,doubts=excluded.doubts,why=excluded.why,
 etag=excluded.etag,modified=excluded.modified,stories=excluded.stories,sense=excluded.sense`,
		feed, c.checked, c.failures, c.doubts, c.why, c.etag, c.modified, string(stories), c.sense)
	return err
}

// webStoriesOf picks a site's newest pages with a title that can be opened.
func webStoriesOf(entries []Entry, now time.Time) []webStory {
	var out []webStory
	for _, e := range entries {
		title, link := truncateRunes(plainText(e.Title, 300), 300), storyLink(e.URL)
		if title == "" || link == "" || e.Published > now.Add(24*time.Hour).Unix() {
			continue
		}
		if out = append(out, webStory{Title: title, URL: link}); len(out) == webStories {
			break
		}
	}
	return out
}

// leadsHome says whether a feed's address is still at the site's own domain,
// or, for a shipped site, at the one its feed always had.
func (s *webSite) leadsHome(address string) bool {
	to, err := url.Parse(address)
	if err != nil {
		return false
	}
	domain := publisherDomain(to.Hostname())
	own := []string{s.URL}
	if !s.Found {
		own = append(own, s.Feed)
	}
	for _, own := range own {
		if u, err := url.Parse(own); err == nil && publisherDomain(u.Hostname()) == domain {
			return true
		}
	}
	return domain == publisherDomain(s.Site)
}

// storiesLeadHome says whether most of a feed's stories are at the site. Feeds
// kept by a service such as FeedBurner are at another address but do that.
func (s *webSite) storiesLeadHome(entries []Entry) bool {
	n := 0
	for _, e := range entries {
		if s.leadsHome(e.URL) {
			n++
		}
	}
	return 2*n > len(entries)
}

var commonEnglish = map[string]bool{"the": true, "and": true, "of": true, "to": true, "a": true, "in": true, "is": true, "for": true, "that": true, "it": true,
	"on": true, "with": true, "this": true, "i": true, "you": true, "are": true, "was": true, "as": true, "be": true, "at": true}

// inEnglish says whether stories are in English, or too short to tell.
func inEnglish(entries []Entry) bool {
	words, common := 0, 0
	for _, e := range entries[:min(profileKept, len(entries))] {
		for word := range strings.FieldsSeq(strings.ToLower(e.Title + " " + plainText(e.Body, 1000))) {
			words++
			if commonEnglish[strings.Trim(word, ".,;:!?\"'()")] {
				common++
			}
		}
	}
	return words < webLeastWords || float64(common) >= webEnglish*float64(words)
}

// spamWords are what taken over sites are mostly filled with.
var spamWords = regexp.MustCompile(`(?i)\b(?:casinos?|betting|bookmakers?|roulette|jackpots?|sportsbooks?|togel|online slots?|slot (?:games?|machines?|online|gacor)|free spins|viagra|cialis|payday loans?|escorts?|forex|essay writing)\b`)

// spammy says whether many of a site's stories have such words. A story or two
// about gambling is still a story.
func spammy(entries []Entry) bool {
	entries = entries[:min(profileKept, len(entries))]
	n := 0
	for _, e := range entries {
		if spamWords.MatchString(e.Title + " " + plainText(e.Body, 1000)) {
			n++
		}
	}
	return n >= 3 && float64(n) >= webSpam*float64(len(entries))
}

// tellingWords are the words of a name that tell it from others.
func tellingWords(name string) []string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	return slices.DeleteFunc(words, func(w string) bool { return len(w) < 3 || commonEnglish[w] })
}

// renamed says whether a feed's title has nothing in common with the site's
// name or its address.
func (s *webSite) renamed(title string) bool {
	words := tellingWords(title)
	if len(words) == 0 {
		return false
	}
	known := tellingWords(s.Title)
	label, _, _ := strings.Cut(strings.ReplaceAll(s.Site, "-", ""), ".")
	whole := strings.Join(words, "")
	return !strings.Contains(whole, label) && !strings.Contains(label, whole) && !slices.ContainsFunc(words, func(w string) bool {
		return slices.Contains(known, w) || len(w) > 3 && strings.Contains(s.Site, w)
	})
}

// middle is the common middle of the sites' subjects.
func (w *smallWeb) middle() topics.Sense {
	var all []topics.Sense
	for _, s := range w.sites {
		if sense, ok := topics.ParseSense(s.Sense); ok {
			all = append(all, sense)
		}
	}
	return topics.Middle(all)
}

// webStatus is what the owner sees about the checks.
type webStatus struct {
	Enabled        bool
	Checked, Sites int
	// Found counts the sites that came from members' sources. Which ones they
	// are would tell the owner what members follow.
	Found int
	Out   []webOut
}

type webOut struct{ Title, Site, Why string }

func (a *App) webStatus(ctx context.Context) (webStatus, error) {
	var st webStatus
	web, err := a.smallWeb()
	if err != nil {
		return st, err
	}
	if st.Enabled, err = a.Store.WanderRefreshEnabled(ctx); err != nil {
		return st, err
	}
	checks, err := a.Store.webChecks(ctx)
	if err != nil {
		return st, err
	}
	found, err := a.Store.foundSites(ctx)
	if err != nil {
		return st, err
	}
	st.Sites, st.Found = len(web.sites), len(found)
	for _, s := range web.sites {
		c := checks[s.Feed]
		if c.checked > 0 {
			st.Checked++
		}
		if why := c.out(); why != "" {
			st.Out = append(st.Out, webOut{Title: s.Title, Site: s.Site, Why: why})
		}
	}
	return st, nil
}

// saveWanderRefresh serves POST /admin/wander, the owner's switch.
func (a *App) saveWanderRefresh(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	values := r.PostForm["enabled"]
	if len(values) > 1 || len(values) == 1 && values[0] != "true" {
		a.bad(w, r, "Choose whether Tidings checks the small sites")
		return
	}
	err := a.Store.SetWanderRefresh(r.Context(), current(r).User.ID, len(values) == 1)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin?notice=wander-refresh#wander", http.StatusSeeOther)
}
