// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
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
	Site    string     `json:"site"`
	Title   string     `json:"title"`
	URL     string     `json:"url"`
	Feed    string     `json:"feed"`
	About   string     `json:"about,omitempty"`
	Stories []webStory `json:"stories,omitempty"`
	// Small is a site by one or a few people. Only these come up in Wander;
	// the others are on trails because they lead to small ones.
	Small bool `json:"small,omitempty"`
	// Recommends are sites it lists as reading, chosen on purpose. Mentions
	// are sites its stories link to, which says they are near each other but
	// not that it likes them.
	Recommends []string `json:"recommends,omitempty"`
	Mentions   []string `json:"mentions,omitempty"`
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
}

func (a *App) webReader(ctx context.Context, uid int64, now time.Time) (webReader, error) {
	r := webReader{follows: map[string]bool{}, comesUp: map[string]string{}, cited: map[string]int{}}
	feeds, err := a.Store.Feeds(ctx, uid, false)
	if err != nil {
		return r, err
	}
	for _, f := range feeds {
		r.follows[f.URL] = true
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
	if r.muted, err = a.Store.lookMutes(ctx, uid); err != nil {
		return r, err
	}
	recurring, err := a.siteSuggestions(ctx, uid, now)
	if err != nil {
		return r, err
	}
	for _, s := range recurring {
		r.comesUp[strings.TrimPrefix(s.Site, "www.")] = s.Evidence
	}
	if r.hidden, err = a.Store.hiddenSites(ctx, uid); err != nil {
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
	Following       bool
	Story           webStory
}

// stop describes a site to one member. Stories they muted are left out, and
// ok is false when that leaves none.
func (w *smallWeb) stop(s *webSite, r webReader, pick uint64) (stop wanderStop, ok bool) {
	stop = wanderStop{webSite: s, ComesUp: r.comesUp[s.Site], Following: r.follows[s.Feed]}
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
		if !s.Small || r.follows[s.Feed] || slices.Contains(r.hidden, s.Site) {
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
}

type wanderView struct {
	Stop *wanderStop
	// Another is the next step of the walk, empty at its end.
	Another string
	// Trail is set on a site's own page.
	Trail                                            bool
	RecommendedBy, Recommends, Mentions, MentionedBy []neighbor
	// Vouchers is how many sites recommend this one, on Wander's own page.
	Vouchers int
}

func (w *smallWeb) neighbors(list []*webSite, r webReader) []neighbor {
	var out []neighbor
	for _, s := range list {
		out = append(out, neighbor{s, r.follows[s.Feed], len(s.Recommends) + len(w.recommendedBy[s.Site])})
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
	web, err := a.smallWeb()
	if err != nil || web.bySite[strings.TrimPrefix(domain, "www.")] == nil {
		return ""
	}
	return wanderPath + "/" + strings.TrimPrefix(domain, "www.")
}

type neighborList struct {
	ID, Name, Help string
	Sites          []neighbor
}

func neighborListView(id, name, help string, sites []neighbor) neighborList {
	return neighborList{id, name, help, sites}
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
		if key != "day" && key != "step" || len(values) != 1 {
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
	var v wanderView
	if walk := web.path(uid, day, reader); step < len(walk) {
		v.Stop = &walk[step]
		v.Vouchers = len(web.recommendedBy[v.Stop.Site])
		if step+1 < len(walk) {
			v.Another = wanderPath + "?" + url.Values{"day": {day}, "step": {strconv.Itoa(step + 1)}}.Encode()
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Title: "Wander", Kind: "wander", Wander: v}, http.StatusOK)
}

// trail serves GET /wander/{site}: who recommends a site and where it leads.
func (a *App) trail(w http.ResponseWriter, r *http.Request) {
	web, reader, ok := a.openWeb(w, r, current(r).User.ID, time.Now())
	if !ok {
		return
	}
	s := web.bySite[r.PathValue("site")]
	if s == nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	stop, _ := web.stop(s, reader, 0)
	v := wanderView{
		Stop: &stop, Trail: true,
		RecommendedBy: web.neighbors(web.recommendedBy[s.Site], reader),
		Recommends:    web.neighbors(web.named(s.Recommends), reader),
		Mentions:      web.neighbors(web.named(s.Mentions), reader),
		MentionedBy:   web.neighbors(web.mentionedBy[s.Site], reader),
	}
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Title: s.Title, Kind: "wander", Wander: v}, http.StatusOK)
}

func (a *App) openWeb(w http.ResponseWriter, r *http.Request, uid int64, now time.Time) (*smallWeb, webReader, bool) {
	web, err := a.smallWeb()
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
