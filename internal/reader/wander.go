// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const wanderPath = "/wander"

// surpriseEvery is how often Wander leaves the reader's interests: every
// third site.
const surpriseEvery = 3

// trailShown is how many neighbors each part of a trail lists.
const trailShown = 12

// webSite is one site in small_web.json, which ships with a release.
type webSite struct {
	Site  string `json:"site"`
	Title string `json:"title"`
	URL   string `json:"url"`
	Feed  string `json:"feed"`
	About string `json:"about,omitempty"`
	// Language is what the site is in when that is not English.
	Language string     `json:"language,omitempty"`
	Stories  []webStory `json:"stories,omitempty"`
	// Small is a site by one or a few people. Only these come up in Wander;
	// the others are on trails because they lead to small ones.
	Small bool `json:"small,omitempty"`
	// Recommends are sites it lists as reading, chosen on purpose. Mentions
	// are sites its stories link to, which says they are near each other but
	// not that it likes them.
	Recommends []string `json:"recommends,omitempty"`
	Mentions   []string `json:"mentions,omitempty"`
	// Found is a site that came from a link, not with the release. Its feed
	// address is what the site said, so it does not prove whose feed it is.
	Found bool `json:"-"`
	// Sense is where the topics net placed the site when the list was made.
	Sense string `json:"sense,omitempty"`
}

type webStory struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// smallWeb is the sites with their links in both directions.
type smallWeb struct {
	sites                      []*webSite
	bySite                     map[string]*webSite
	recommendedBy, mentionedBy map[string][]*webSite
}

func newSmallWeb(sites []*webSite) *smallWeb {
	w := &smallWeb{sites: sites, bySite: map[string]*webSite{}, recommendedBy: map[string][]*webSite{}, mentionedBy: map[string][]*webSite{}}
	for _, s := range sites {
		w.bySite[s.Site] = s
	}
	for _, s := range sites {
		for _, to := range s.Recommends {
			w.recommendedBy[to] = append(w.recommendedBy[to], s)
		}
		for _, to := range s.Mentions {
			w.mentionedBy[to] = append(w.mentionedBy[to], s)
		}
	}
	return w
}

var loadSmallWeb = sync.OnceValues(func() (*smallWeb, error) {
	data, err := assets.ReadFile("small_web.json")
	if err != nil {
		return nil, err
	}
	var sites []*webSite
	if err := json.Unmarshal(data, &sites); err != nil {
		return nil, fmt.Errorf("small_web.json: %w", err)
	}
	return newSmallWeb(sites), nil
})

// webReader is what Wander knows about one member, for one request.
type webReader struct {
	topics  []readingInterest
	follows map[string]bool
	muted   func(lookStory) bool
	// comesUp is what the front pages say about a site, by host.
	comesUp map[string]string
	// cited counts the member's sources that linked to a site this month, as
	// the link radar shows.
	cited  map[string]int
	hidden []string
	fresh  bool
}

// webChoices is what a member follows, muted and turned down, and nothing
// about what they like.
func (s *Store) webChoices(ctx context.Context, uid int64) (r webReader, feeds []Feed, err error) {
	r = webReader{follows: map[string]bool{}, comesUp: map[string]string{}, cited: map[string]int{}}
	if feeds, err = s.Feeds(ctx, uid, false); err != nil {
		return r, nil, err
	}
	for _, f := range feeds {
		r.follows[f.URL] = true
	}
	if r.muted, err = s.lookMutes(ctx, uid); err != nil {
		return r, nil, err
	}
	r.hidden, err = s.hiddenSites(ctx, uid)
	return r, feeds, err
}

func (a *App) webReader(ctx context.Context, uid int64, now time.Time) (webReader, error) {
	r, feeds, err := a.Store.webChoices(ctx, uid)
	if err != nil {
		return r, err
	}
	phrases, err := a.Store.savedInterests(ctx, uid)
	if err != nil {
		return r, err
	}
	if r.topics, err = a.Store.interestProfile(ctx, uid, now, phrases); err != nil {
		return r, err
	}
	if len(r.topics) == 0 {
		tags := interestTags(feeds)
		r.topics = readingInterests(tags[:min(24, len(tags))])
	}
	recurring, err := a.siteSuggestions(ctx, uid, now)
	if err != nil {
		return r, err
	}
	for _, s := range recurring {
		r.comesUp[strings.TrimPrefix(s.Site, "www.")] = s.Evidence
	}
	if r.fresh, err = a.Store.WanderRefreshEnabled(ctx); err != nil {
		return r, err
	}
	radar := radarView{Sites: true}
	if err := a.Store.linkRadar(ctx, uid, now, 30, &radar); err != nil {
		return r, err
	}
	for _, c := range radar.Results {
		r.cited[strings.TrimPrefix(c.Domain, "www.")] = c.Publishers
	}
	return r, nil
}

// wanderStop is one site on a member's path, with why it is there.
type wanderStop struct {
	*webSite
	Reason, ComesUp string
	// LedFrom names sites that lead here.
	LedFrom   string
	Following bool
	Hidden    bool
	Story     webStory
}

func (r webReader) turnedDown(s *webSite) bool {
	return slices.Contains(r.hidden, s.Site)
}

// stop describes a site to one member. Stories they muted are left out, and
// ok is false when that leaves none.
func (w *smallWeb) stop(s *webSite, r webReader, pick uint64) (stop wanderStop, ok bool) {
	stop = wanderStop{webSite: s, ComesUp: r.comesUp[s.Site], LedFrom: w.ledFrom(s), Following: r.follows[s.Feed], Hidden: r.turnedDown(s)}
	var open []webStory
	for _, story := range s.Stories {
		if !r.muted(lookStory{Entry: Entry{Title: story.Title, URL: story.URL}}) {
			open = append(open, story)
		}
	}
	if len(open) == 0 {
		return stop, false
	}
	stop.Story = open[pick%uint64(len(open))]
	return stop, true
}

// near says why a site is close to a member, or "" when it is not. Someone
// they follow recommending it says more than a word they have in common, and
// that word must be about the site or the page shown, not another of its pages.
func (w *smallWeb) near(s wanderStop, r webReader) string {
	for _, from := range w.recommendedBy[s.Site] {
		if r.follows[from.Feed] {
			return "Recommended by " + from.Title + ", which you follow"
		}
	}
	if by := w.linkedBy(s.webSite, r); by != "" {
		return by
	}
	if n := r.cited[s.Site]; n > 0 {
		if n == 1 {
			return "Linked by one of your sources this month"
		}
		return fmt.Sprintf("Linked by %d of your sources this month", n)
	}
	if _, matched := interestsScore(r.topics, storyFields(s.Title, nil, s.About, s.Story.Title)); len(matched) > 0 {
		return interestsReason(matched[:1])
	}
	return ""
}

func wanderHash(uid int64, day, site string) uint64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%d\x00%s\x00%s", uid, day, site) // never fails
	return h.Sum64()
}

// path is a member's walk for one day. The day and the member shuffle it, so
// Another never repeats a site and nothing about the walk has to be stored.
// Every third site is one they have no known link to.
func (w *smallWeb) path(uid int64, day string, r webReader) []wanderStop {
	type placed struct {
		wanderStop
		order uint64
	}
	var near, far []placed
	for _, s := range w.sites {
		if !s.Small || r.follows[s.Feed] || r.turnedDown(s) {
			continue
		}
		order := wanderHash(uid, day, s.Site)
		// The low bits already say where the site comes in the walk.
		stop, ok := w.stop(s, r, order>>32)
		if !ok {
			continue
		}
		if stop.Reason = w.near(stop, r); stop.Reason != "" {
			near = append(near, placed{stop, order})
		} else {
			stop.Reason = "A surprise"
			far = append(far, placed{stop, order})
		}
	}
	for _, list := range [][]placed{near, far} {
		slices.SortFunc(list, func(a, b placed) int {
			if a.order != b.order {
				if a.order < b.order {
					return -1
				}
				return 1
			}
			return strings.Compare(a.Site, b.Site)
		})
	}
	// Reasons take turns, so one interest with many sites does not fill the walk.
	turn, turns := map[string]int{}, map[string]int{}
	for _, p := range near {
		turn[p.Site] = turns[p.Reason]
		turns[p.Reason]++
	}
	slices.SortStableFunc(near, func(a, b placed) int { return turn[a.Site] - turn[b.Site] })
	walk := make([]wanderStop, 0, len(near)+len(far))
	for len(near)+len(far) > 0 {
		from := &near
		if len(near) == 0 || len(far) > 0 && len(walk)%surpriseEvery == surpriseEvery-1 {
			from = &far
		}
		walk = append(walk, (*from)[0].wanderStop)
		*from = (*from)[1:]
	}
	return walk
}

// neighbor is a site at the other end of a link.
type neighbor struct {
	*webSite
	Following bool
	// Leads is how many further sites it recommends or is recommended by.
	Leads int
	// Href opens it below the site it was reached from.
	Href   string
	Chosen bool
}

// trailGroup is one way on from a site.
type trailGroup struct {
	ID, Name, Help string
	Sites          []neighbor
}

// trailLeg is one site on a trail, with the ways on from it. The last one is
// open; the others keep the ways not taken folded away.
type trailLeg struct {
	Stop   wanderStop
	Number int
	// How says how the site before it leads here, and Back returns here.
	How, Back string
	// Without is where hiding this site leads: the trail before it, or the walk.
	Without string
	Groups  []trailGroup
	Last    bool
}

// Before is the number of the leg before this one.
func (l trailLeg) Before() int { return l.Number - 1 }

type wanderView struct {
	// Another is the next step of the walk, empty at its end.
	Another string
	// Trail is where Follow the trail leads, empty once it is followed.
	Trail string
	// Site is set on a site's own page, which is not part of a walk.
	Site bool
	Legs []trailLeg
	// Hidden are the sites the member turned down, here or on the front pages.
	Hidden []string
	// Fresh says this server keeps the sites' pages up to date.
	Fresh bool
}

func (w *smallWeb) neighbors(list []*webSite, r webReader) []neighbor {
	var out []neighbor
	for _, s := range list {
		if r.turnedDown(s) {
			continue
		}
		out = append(out, neighbor{webSite: s, Following: r.follows[s.Feed], Leads: len(s.Recommends) + len(w.recommendedBy[s.Site])})
	}
	// Small sites that lead somewhere first.
	slices.SortStableFunc(out, func(a, b neighbor) int {
		if a.Small != b.Small {
			if a.Small {
				return -1
			}
			return 1
		}
		if a.Leads != b.Leads {
			return b.Leads - a.Leads
		}
		return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	})
	return out[:min(trailShown, len(out))]
}

// trailOf is the address of a site's trail, or "" for a site not on the map.
func (a *App) trailOf(domain string) string {
	web, err := a.liveWeb(a.ctx)
	if err != nil || web.bySite[strings.TrimPrefix(domain, "www.")] == nil {
		return ""
	}
	return wanderPath + "/" + strings.TrimPrefix(domain, "www.")
}

// ledFrom names the sites that lead to one, for its card.
func (w *smallWeb) ledFrom(s *webSite) string {
	for _, way := range []struct {
		verb string
		from []*webSite
	}{{"Recommended by ", w.recommendedBy[s.Site]}, {"Linked from ", w.mentionedBy[s.Site]}} {
		if len(way.from) == 0 {
			continue
		}
		var names []string
		for _, from := range way.from[:min(2, len(way.from))] {
			names = append(names, from.Title)
		}
		if more := len(way.from) - len(names); more > 0 {
			names = append(names, fmt.Sprintf("%d more", more))
		}
		return way.verb + listWords(names)
	}
	return ""
}

// trailLimit is how far one trail can go.
const trailLimit = 30

// readTrail finds the sites named in an address, in order and without repeats.
func (w *smallWeb) readTrail(q url.Values) ([]*webSite, error) {
	if !q.Has("trail") {
		return nil, nil
	}
	names := strings.Split(q.Get("trail"), ",")
	sites := w.named(names)
	if len(q["trail"]) != 1 || len(names) > trailLimit || len(sites) != len(names) {
		return nil, errWanderAddress
	}
	seen := map[string]bool{}
	for _, s := range sites {
		if seen[s.Site] {
			return nil, errWanderAddress
		}
		seen[s.Site] = true
	}
	return sites, nil
}

// legs lays out a trail. href makes the address of the first n sites of it
// and then one more, or none when more is empty.
func (w *smallWeb) legs(trail []*webSite, r webReader, href func(n int, more string) string) []trailLeg {
	var out []trailLeg
	for i, s := range trail {
		stop, _ := w.stop(s, r, 0)
		leg := trailLeg{Stop: stop, Number: i + 1, Last: i == len(trail)-1, Back: href(i+1, "")}
		if i > 0 {
			leg.Without = href(i, "")
			leg.How = w.how(trail[i-1], s)
		}
		for _, g := range []struct {
			id, name, help string
			sites          []*webSite
		}{
			{"recommended-by", "Recommended by", "They list it among the sites they read.", w.recommendedBy[s.Site]},
			{"recommends", "Recommends", "Sites it lists as reading.", w.named(s.Recommends)},
			{"mentions", "Links to", "From its recent stories. A link is not always praise.", w.named(s.Mentions)},
			{"mentioned-by", "Linked from", "Sites whose recent stories link here.", w.mentionedBy[s.Site]},
		} {
			group := trailGroup{ID: fmt.Sprintf("%s-%d", g.id, i+1), Name: g.name, Help: g.help, Sites: w.neighbors(g.sites, r)}
			for j := range group.Sites {
				n := &group.Sites[j]
				n.Chosen = !leg.Last && trail[i+1] == n.webSite
				if at := slices.Index(trail[:i+1], n.webSite); at >= 0 {
					n.Href = href(at+1, "") // Back to where the trail already was.
				} else if i+1 < trailLimit {
					n.Href = href(i+1, n.Site)
				} else {
					n.Href = wanderPath + "/" + n.Site
				}
			}
			if len(group.Sites) > 0 {
				leg.Groups = append(leg.Groups, group)
			}
		}
		out = append(out, leg)
	}
	return out
}

// how says what joins two sites on a trail.
func (w *smallWeb) how(from, to *webSite) string {
	switch {
	case slices.Contains(from.Recommends, to.Site):
		return "Recommended by " + from.Title
	case slices.Contains(to.Recommends, from.Site):
		return "Recommends " + from.Title
	case slices.Contains(from.Mentions, to.Site):
		return "Linked from " + from.Title
	case slices.Contains(to.Mentions, from.Site):
		return "Links to " + from.Title
	}
	return ""
}

func (w *smallWeb) named(names []string) []*webSite {
	var out []*webSite
	for _, name := range names {
		if s := w.bySite[name]; s != nil {
			out = append(out, s)
		}
	}
	return out
}

var errWanderAddress = errors.New("that address is not right")

// wanderStep reads which day's walk and how far along it. An address without
// either starts today's.
func wanderStep(q url.Values, today string) (day string, step int, err error) {
	for key, values := range q {
		if !slices.Contains([]string{"day", "step", "site", "trail", "notice"}, key) || len(values) != 1 {
			return "", 0, errWanderAddress
		}
	}
	day = today
	if q.Has("day") {
		day = q.Get("day")
		if t, err := time.Parse(time.DateOnly, day); err != nil || t.Format(time.DateOnly) != day {
			return "", 0, errWanderAddress
		}
	}
	if q.Has("step") {
		step, err = strconv.Atoi(q.Get("step"))
		if err != nil || step < 0 || step > 100_000 || strconv.Itoa(step) != q.Get("step") {
			return "", 0, errWanderAddress
		}
	}
	return day, step, nil
}

// wander serves GET /wander: one small site the member does not follow. It
// contacts nobody and stores nothing about where they went.
func (a *App) wander(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		a.bad(w, r, "That address is not right.")
		return
	}
	now, uid := time.Now(), current(r).User.ID
	day, step, err := wanderStep(q, now.UTC().Format(time.DateOnly))
	if err != nil {
		a.bad(w, r, "That address is not right.")
		return
	}
	web, reader, ok := a.openWeb(w, r, uid, now)
	if !ok {
		return
	}
	trail, err := web.readTrail(q)
	if err != nil {
		a.bad(w, r, "That address is not right.")
		return
	}
	href := func(step int, sites ...string) string {
		q := url.Values{"day": {day}, "step": {strconv.Itoa(step)}}
		if len(sites) == 0 {
			return wanderPath + "?" + q.Encode()
		}
		q.Set("trail", strings.Join(sites, ","))
		return wanderPath + "?" + q.Encode() + "#leg-" + strconv.Itoa(len(sites))
	}
	v := wanderView{Hidden: reader.hidden, Fresh: reader.fresh}
	walk := web.path(uid, day, reader)
	// The site shown stays when the member has just followed it, though that
	// takes it off the walk and moves the next one up to its place.
	// Bringing a hidden site back moves the walk the other way.
	at := web.bySite[q.Get("site")]
	if q.Has("site") && at == nil {
		a.bad(w, r, "That address is not right.")
		return
	}
	if len(trail) > 0 {
		at = trail[0]
	}
	next := step + 1
	if at != nil {
		switch slices.IndexFunc(walk, func(s wanderStop) bool { return s.Site == at.Site }) {
		case -1:
			next = step
		case step + 1:
			next = step + 2
		}
	}
	if next < len(walk) {
		v.Another = href(next)
	}
	from := ""
	if len(trail) > 0 {
		// Following a site takes it off the walk, but not off this trail.
		v.Legs = web.legs(trail, reader, func(n int, more string) string { return href(step, trailNames(trail[:n], more)...) })
		v.Legs[0].Stop.Reason, v.Legs[0].Without = web.near(v.Legs[0].Stop, reader), href(step)
	} else if at != nil || step < len(walk) {
		var stop wanderStop
		if at == nil {
			stop = walk[step]
		} else {
			stop, _ = web.stop(at, reader, wanderHash(uid, day, at.Site)>>32)
			stop.Reason = web.near(stop, reader)
		}
		from = wanderPath + "?" + url.Values{"day": {day}, "step": {strconv.Itoa(step)}, "site": {stop.Site}}.Encode()
		v.Legs = []trailLeg{{Stop: stop, Number: 1, Without: href(step)}}
		if stop.LedFrom != "" || len(stop.Recommends)+len(stop.Mentions) > 0 {
			v.Trail = href(step, stop.Site)
		}
		if strings.HasPrefix(stop.Reason, stop.LedFrom) {
			v.Legs[0].Stop.LedFrom = "" // The reason already says so.
		}
	}
	people, err := a.Store.shareRecipients(r.Context(), current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Title: "Wander", Kind: "wander", Wander: v, From: from, ShareRecipients: people}, http.StatusOK)
}

func trailNames(trail []*webSite, more string) []string {
	var names []string
	for _, s := range trail {
		names = append(names, s.Site)
	}
	if more != "" {
		names = append(names, more)
	}
	return names
}

// changeWanderSite serves POST /wander/hide and /show. A site hidden here is
// not suggested from the front pages either.
func (a *App) changeWanderSite(hide bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		web, err := a.memberWeb(r.Context(), current(r).User.ID, time.Now())
		if err != nil {
			a.fail(w, r, err)
			return
		}
		site := r.PostForm.Get("site")
		if len(r.PostForm["site"]) != 1 || hide && web.bySite[site] == nil {
			a.bad(w, r, "Choose a site from the list")
			return
		}
		did, uid := "wander-shown", current(r).User.ID
		if hide {
			did = "wander-hidden"
			_, err = a.Store.DB.ExecContext(r.Context(), "INSERT OR IGNORE INTO frontpage_hidden(user_id,site) VALUES(?,?)", uid, site)
		} else {
			err = a.Store.hideSite(r.Context(), uid, site, false)
		}
		if errors.Is(err, errNotRecurring) {
			a.bad(w, r, "Choose a site from the list")
			return
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if discoveryPage(r) == "" {
			http.Redirect(w, r, wanderPath+"?notice="+did, http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, afterFollowing(r, did), http.StatusSeeOther)
	}
}

// trail serves GET /wander/{site}: a trail that starts at one site, without a
// walk around it.
func (a *App) trail(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || slices.ContainsFunc(slices.Collect(maps.Keys(q)), func(key string) bool { return key != "trail" && key != "notice" }) {
		a.bad(w, r, "That address is not right.")
		return
	}
	web, reader, ok := a.openWeb(w, r, current(r).User.ID, time.Now())
	if !ok {
		return
	}
	s := web.bySite[r.PathValue("site")]
	if s == nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	trail := []*webSite{s}
	if q.Has("trail") {
		if trail, err = web.readTrail(q); err != nil || trail[0] != s {
			a.bad(w, r, "That address is not right.")
			return
		}
	}
	v := wanderView{Site: true, Hidden: reader.hidden, Fresh: reader.fresh, Legs: web.legs(trail, reader, func(n int, more string) string {
		names := trailNames(trail[:n], more)
		return wanderPath + "/" + s.Site + "?" + url.Values{"trail": {strings.Join(names, ",")}}.Encode() + "#leg-" + strconv.Itoa(len(names))
	})}
	people, err := a.Store.shareRecipients(r.Context(), current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Title: s.Title, Kind: "wander", Wander: v, ShareRecipients: people}, http.StatusOK)
}

func (a *App) openWeb(w http.ResponseWriter, r *http.Request, uid int64, now time.Time) (*smallWeb, webReader, bool) {
	web, err := a.memberWeb(r.Context(), uid, now)
	var reader webReader
	if err == nil {
		reader, err = a.webReader(r.Context(), uid, now)
	}
	if err != nil {
		a.fail(w, r, err)
		return nil, reader, false
	}
	return web, reader, true
}
