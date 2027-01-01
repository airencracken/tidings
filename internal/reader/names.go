// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/airencracken/tidings/internal/names"
)

const (
	// nameDays is how far back names are counted, to see which are new.
	nameDays       = 30
	maxNameStories = 3000
	maxNamesShown  = 12
	// nameBars is how many days the bars beside a name cover.
	nameBars       = 14
	maxStoryNames  = 14
	maxNamesReview = 20
	maxNameFixes   = 2000
	maxMissedNames = 200
	maxNameLength  = 100
	nameSentence   = 400
)

var (
	errNameFix      = errors.New("choose one name and what it is")
	errNameLength   = errors.New("enter a name of up to 100 characters on one line")
	errNameMissing  = errors.New("those words are not in this story, so copy them exactly as written")
	errNameSame     = errors.New("enter a different name for “Same as”")
	errNameFixLimit = errors.New("you have made as many corrections as Tidings keeps, so undo some first")
)

// nameKinds are the kinds in forms, addresses and downloads, by names.Kind.
var nameKinds = []string{"none", "person", "organization", "place", "thing"}

type namesView struct {
	Days, Order string
	Scanned     int
	// Short is set when there is too little history to see what is new.
	Short bool
	// People, Organizations and What, which is everything else, are columns.
	People, Organizations, What []newsName
	Unsure                      []newsName
	Fixes                       []nameFix
	TopicFixes                  []topicFix
	Splits                      []storySplit
	Known                       []string
}

// Results are all the names on the page.
func (v namesView) Results() []newsName { return slices.Concat(v.People, v.Organizations, v.What) }

// Who says whether the name is a person or an organization.
func (n newsName) Who() bool {
	return n.Kind == nameKinds[names.Person] || n.Kind == nameKinds[names.Organization]
}

type newsName struct {
	Name, Kind          string
	Publishers, Stories int
	// Usual is how many stories a period of this length usually has.
	Usual    int
	Interest bool
	Hidden   bool
	Sources  []mention
	// Why is the headline of the story most about the name, and About how
	// many stories are about it rather than only mention it.
	Why      string
	About    int
	strength int
	// Bars are the stories on each of the last days, today last.
	Bars []nameBar
	// With are the other names on the page it shares most stories with.
	With []string
	// stories are those with the name, and about those about it.
	stories, about map[int64]bool
	// also are the keys of other names counted with this one.
	also []string
	// Small are pages of small sites that name it.
	Small []smallPage
	// Follow is the member's follow of the name, or 0.
	Follow     int64
	perDay     [nameBars]int
	Entry      int64
	Sentence   string
	key        string
	score      float64
	chances    names.Chances
	uses       []names.Chances
	publishers map[string]bool
	older      int
	text       string
	start, end int
}

type nameFix struct {
	ID                     int64
	Name, Kind, SameAs     string
	Before, Marked, After  string
	key, sameKey, sentence string
	kind                   names.Kind
	missed                 bool
	start, stop            int
}

// nameCache keeps what the net found in each story, before any member's
// corrections, so that a page is only slow to make once.
type nameCache struct {
	mu      sync.Mutex
	running sync.Mutex
	seed    maphash.Seed
	found   map[int64]cachedNames
	// uses is what each member's recent stories together say about a name.
	uses map[int64]recentUses
}

// recentUses may only be read once stored.
type recentUses struct {
	made time.Time
	uses map[string][]names.Chances
}

// usesAge is how old recentUses may grow before a story page asks for new.
const usesAge = 30 * time.Minute

func (c *nameCache) keepUses(uid int64, all map[string]*newsName, now time.Time) {
	kept := recentUses{now, make(map[string][]names.Chances, len(all))}
	for key, n := range all {
		kept.uses[key] = n.uses[:len(n.uses):len(n.uses)]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.uses == nil || len(c.uses) > 1000 {
		c.uses = map[int64]recentUses{}
	}
	c.uses[uid] = kept
}

// recentNames is what the member's other stories say about names. When that
// is missing or old, it is worked out in the background for the next story.
func (a *App) recentNames(uid int64, now time.Time) map[string][]names.Chances {
	c := &a.nameCache
	c.mu.Lock()
	kept, ok := c.uses[uid]
	c.mu.Unlock()
	if (!ok || now.Sub(kept.made) > usesAge) && a.ctx.Err() == nil && c.running.TryLock() {
		a.wg.Go(func() {
			defer c.running.Unlock()
			if err := a.readRecentNames(a.ctx, uid, now); err != nil && a.ctx.Err() == nil {
				slog.Warn("could not read recent names", "error", err)
			}
		})
	}
	return kept.uses
}

func (a *App) readRecentNames(ctx context.Context, uid int64, now time.Time) error {
	fixes, err := a.Store.nameFixes(ctx, uid)
	if err != nil {
		return err
	}
	stories, err := a.Store.namedStories(ctx, uid, now)
	if err != nil {
		return err
	}
	all, err := a.gatherNames(stories, now, 0, fixesByKey(fixes))
	if err != nil {
		return err
	}
	a.nameCache.keepUses(uid, all, now)
	return nil
}

type cachedNames struct {
	sum   uint64
	found []names.Found
}

func (c *nameCache) read(net *names.Net, id int64, text string) []names.Found {
	c.mu.Lock()
	if c.found == nil || len(c.found) > 4*maxNameStories {
		c.seed, c.found = maphash.MakeSeed(), map[int64]cachedNames{}
	}
	sum := maphash.String(c.seed, text)
	kept, ok := c.found[id]
	c.mu.Unlock()
	if ok && kept.sum == sum {
		return kept.found
	}
	found := net.InStory(text)
	c.mu.Lock()
	c.found[id] = cachedNames{sum, found}
	c.mu.Unlock()
	return found
}

func (s *Store) nameFixes(ctx context.Context, uid int64) ([]nameFix, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,key,name,kind,same_key,same_as,missed,sentence,start,stop FROM name_fixes WHERE user_id=? ORDER BY id DESC`, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []nameFix
	for rows.Next() {
		var f nameFix
		if err := rows.Scan(&f.ID, &f.key, &f.Name, &f.kind, &f.sameKey, &f.SameAs, &f.missed, &f.sentence, &f.start, &f.stop); err != nil {
			return nil, err
		}
		f.Kind = nameKinds[f.kind]
		if f.stop > f.start && f.stop <= len(f.sentence) {
			f.Before, f.Marked, f.After = f.sentence[:f.start], f.sentence[f.start:f.stop], f.sentence[f.stop:]
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func fixesByKey(all []nameFix) map[string]names.Fix {
	out := make(map[string]names.Fix, len(all))
	for _, f := range all {
		out[f.key] = names.Fix{Name: f.Name, Kind: f.kind, SameAs: f.SameAs, Missed: f.missed}
	}
	return out
}

type namedStory struct {
	mention
	text, domain string
	read         bool
}

// namedStories are the member's recent stories, under the same visibility,
// skip, source and mute rules as All stories. The one database connection is
// free again before any story is read for names.
func (s *Store) namedStories(ctx context.Context, uid int64, now time.Time) ([]namedStory, error) {
	where, args := entryWhere(uid, Filter{View: "all", Since: now.AddDate(0, 0, -nameDays).Unix(), Until: now.Unix() + 1})
	rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.title,e.published,substr(e.body,1,12000),f.title,f.url,coalesce(st.read,0)
 FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE `+where+` ORDER BY e.published DESC,e.id DESC LIMIT ?`, append(append([]any{uid}, args...), maxNameStories)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []namedStory
	for rows.Next() {
		var n namedStory
		var body, feed string
		if err := rows.Scan(&n.ID, &n.Story, &n.Published, &body, &n.Publisher, &feed, &n.read); err != nil {
			return nil, err
		}
		n.text, n.domain = names.StoryText(n.Story, body), hostDomain(feed)
		out = append(out, n)
	}
	return out, rows.Err()
}

// gatherNames counts every name in the stories, newest first. Stories from
// before since only say how common a name usually is.
func (a *App) gatherNames(stories []namedStory, now time.Time, since int64, fixes map[string]names.Fix) (map[string]*newsName, error) {
	net, err := names.Default()
	if err != nil {
		return nil, err
	}
	all := map[string]*newsName{}
	for _, story := range stories {
		for _, f := range names.Settle(a.nameCache.read(net, story.ID, story.text), story.text, fixes) {
			n := all[f.Key]
			if n == nil {
				n = &newsName{Name: names.Untitled(f.Name), key: f.Key, publishers: map[string]bool{}, stories: map[int64]bool{}, about: map[int64]bool{}}
				all[f.Key] = n
			}
			n.uses = append(n.uses, f.Uses...)
			if ago := (now.Unix() - story.Published) / 86400; ago >= 0 && ago < nameBars {
				n.perDay[nameBars-1-ago]++
			}
			if story.Published < since {
				n.older++
				continue
			}
			n.Stories++
			n.stories[story.ID] = true
			strength := f.Mentions()
			if inHeadline(story.Story, f.Key) {
				strength += headlineCounts
			}
			if strength >= aboutName {
				n.About++
				n.about[story.ID] = true
			}
			if strength > n.strength {
				n.strength, n.Why = strength, story.Story
			}
			if n.Entry == 0 {
				n.Entry, n.text, n.start, n.end = story.ID, story.text, f.Start, f.End
			}
			if !n.publishers[story.domain] {
				n.publishers[story.domain] = true
				n.Publishers++
				if len(n.Sources) < 3 {
					n.Sources = append(n.Sources, story.mention)
				}
			}
		}
	}
	joinReversed(all, fixes)
	joinSurnames(all, fixes)
	return all, nil
}

const (
	// headlineCounts is how many mentions being in the headline is worth.
	headlineCounts = 5
	// aboutName is how many mentions make a story about a name.
	aboutName = 3
)

// inHeadline says whether a headline has the name, or for a name of several
// words its last one, in any case.
func inHeadline(title, key string) bool {
	title = strings.ToLower(strings.ReplaceAll(title, "’", "'"))
	words := strings.Fields(key)
	return names.Locate(title, key) >= 0 || len(words) > 1 && len(words[len(words)-1]) > 3 && names.Locate(title, words[len(words)-1]) >= 0
}

// joinReversed counts Takaichi Sanae with Sanae Takaichi, under whichever
// more stories use.
func joinReversed(all map[string]*newsName, fixes map[string]names.Fix) {
	for key, n := range all {
		first, last, ok := strings.Cut(key, " ")
		other := all[last+" "+first]
		if !ok || strings.Contains(last, " ") || other == nil || other == n {
			continue
		}
		_, fixed := fixes[key]
		if fixed || cmp.Or(cmp.Compare(n.Stories, other.Stories), cmp.Compare(n.older, other.older), cmp.Compare(other.key, key)) > 0 {
			continue
		}
		other.join(n)
		delete(all, key)
	}
}

// surnameTimes is how many times as many stories as the next person with a
// surname someone needs before the surname alone means them.
const surnameTimes = 3

// joinSurnames counts Trump with Donald Trump, when that is clearly who the
// stories that give only a surname mean.
func joinSurnames(all map[string]*newsName, fixes map[string]names.Fix) {
	size := func(n *newsName) int { return n.Stories + n.older }
	person := func(n *newsName) bool {
		kind, show := names.Decide(n.key, n.uses, fixes)
		return show && kind == names.Person
	}
	best, next := map[string]*newsName{}, map[string]int{}
	for key, n := range all {
		words := strings.Fields(key)
		last := words[len(words)-1]
		if len(words) < 2 || all[last] == nil || !person(n) {
			continue
		}
		switch top := best[last]; {
		case top == nil:
			best[last] = n
		case cmp.Or(cmp.Compare(size(n), size(top)), cmp.Compare(top.key, n.key)) > 0:
			best[last], next[last] = n, size(top)
		default:
			next[last] = max(next[last], size(n))
		}
	}
	for last, whole := range best {
		short := all[last]
		if _, fixed := fixes[last]; fixed || !person(short) || size(whole) < 2 || size(whole) < surnameTimes*next[last] {
			continue
		}
		whole.join(short)
		delete(all, last)
	}
}

// join adds what stories say under another name for the same one.
func (n *newsName) join(o *newsName) {
	n.uses = append(n.uses, o.uses...)
	n.Stories += o.Stories
	n.older += o.older
	n.About += o.About
	if o.strength > n.strength {
		n.strength, n.Why = o.strength, o.Why
	}
	for i, count := range o.perDay {
		n.perDay[i] += count
	}
	maps.Copy(n.stories, o.stories)
	maps.Copy(n.about, o.about)
	n.also = append(append(n.also, o.key), o.also...)
	if n.Entry == 0 {
		n.Entry, n.text, n.start, n.end = o.Entry, o.text, o.start, o.end
	}
	for domain := range o.publishers {
		n.publishers[domain] = true
	}
	for _, m := range o.Sources {
		if len(n.Sources) < 3 && !slices.ContainsFunc(n.Sources, func(o mention) bool { return o.Publisher == m.Publisher }) {
			n.Sources = append(n.Sources, m)
		}
	}
	n.Publishers = len(n.publishers)
}

// movedToNews keeps links to the page's old address, with its filters.
func movedToNews(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, (&url.URL{Path: "/news", RawQuery: r.URL.RawQuery}).String(), http.StatusPermanentRedirect)
}

func (a *App) newsNames(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	for k, v := range q {
		if len(v) != 1 || !slices.Contains([]string{"days", "order", "notice"}, k) {
			a.bad(w, r, "Choose each filter once.")
			return
		}
	}
	v := namesView{Days: cmp.Or(q.Get("days"), "7"), Order: cmp.Or(q.Get("order"), "new")}
	days := map[string]int{"1": 1, "7": 7}[v.Days]
	if err != nil || days == 0 || v.Order != "new" && v.Order != "most" {
		a.bad(w, r, "Choose a valid name filter.")
		return
	}
	uid, now := current(r).User.ID, time.Now()
	fixes, err := a.Store.nameFixes(r.Context(), uid)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	stories, err := a.Store.namedStories(r.Context(), uid, now)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	interests, err := a.Store.savedInterests(r.Context(), uid)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	follows, err := a.Store.followKeys(r.Context(), uid)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	since, before := now.AddDate(0, 0, -days).Unix(), 0.0
	for _, story := range stories {
		if story.Published >= since {
			v.Scanned++
		}
	}
	if len(stories) > 0 {
		before = float64(since-stories[len(stories)-1].Published) / 86400
	}
	v.Short = before < float64(days)
	byKey := fixesByKey(fixes)
	all, err := a.gatherNames(stories, now, since, byKey)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.nameCache.keepUses(uid, all, now)
	var found []newsName
	for _, n := range all {
		kind, show := names.Decide(n.key, n.uses, byKey)
		_, fixed := byKey[n.key]
		if !show || n.Publishers < 2 || n.About == 0 && !fixed {
			continue
		}
		if kind != names.None {
			n.Kind = nameKinds[kind]
		}
		if !v.Short {
			usual := float64(n.older) * float64(days) / before
			n.Usual = int(math.Round(usual))
			n.score = (float64(n.Stories) - usual) / math.Sqrt(usual+1) * math.Log1p(float64(n.Publishers)) * math.Max(.2, float64(n.About)/float64(n.Stories))
		}
		if v.Order == "most" {
			n.score = 0
		}
		n.Follow = followOf(follows, n)
		n.Interest = slices.ContainsFunc(interests, func(phrase string) bool { return strings.EqualFold(phrase, n.Name) })
		found = append(found, *n)
	}
	slices.SortFunc(found, func(a, b newsName) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.Publishers, a.Publishers), cmp.Compare(b.Stories, a.Stories), cmp.Compare(a.key, b.key))
	})
	for _, n := range found {
		list := &v.What
		switch n.Kind {
		case nameKinds[names.Person]:
			list = &v.People
		case nameKinds[names.Organization]:
			list = &v.Organizations
		}
		if len(*list) < maxNamesShown {
			*list = append(*list, n)
		}
	}
	small, err := a.memberSmallPages(r.Context(), uid, now)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	for _, list := range [][]newsName{v.People, v.Organizations, v.What} {
		for i := range list {
			list[i].Small = pagesNaming(small, list[i].Name)
		}
	}
	v.meet()
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Kind: "names", Title: "In the news", Names: v, Notice: nameNotice(r)}, http.StatusOK)
}

// nameForm is what the correction form needs beside the page's own data.
type nameForm struct {
	newsName
	CSRF, ReturnTo string
}

func newNameForm(csrf, returnTo string, n newsName) nameForm { return nameForm{n, csrf, returnTo} }

type nameBar struct{ Day, Stories, Height int }

// meet works out, for each name on the page, its bars and which other names
// share at least two of its stories.
func (v *namesView) meet() {
	all := v.Results()
	for _, list := range [][]newsName{v.People, v.Organizations, v.What} {
		for i := range list {
			n := &list[i]
			// Few stories stay low, so that one does not look like many.
			top := max(3, slices.Max(n.perDay[:]))
			for day, count := range n.perDay {
				n.Bars = append(n.Bars, nameBar{day, count, (count*20 + top - 1) / top})
			}
			shared := map[string]int{}
			for _, other := range all {
				if other.key == n.key {
					continue
				}
				for id := range n.stories {
					if other.stories[id] {
						shared[other.Name]++
					}
				}
			}
			for name, count := range shared {
				if count > 1 {
					n.With = append(n.With, name)
				}
			}
			slices.SortFunc(n.With, func(a, b string) int { return cmp.Or(cmp.Compare(shared[b], shared[a]), cmp.Compare(a, b)) })
			n.With = n.With[:min(4, len(n.With))]
		}
	}
}

// Trend says in words what the bars show.
func (n newsName) Trend() string {
	total, best, day := 0, 0, 0
	for i, count := range n.perDay {
		total += count
		if count > 0 && count >= best {
			best, day = count, i
		}
	}
	when := fmt.Sprintf("%d days ago", nameBars-1-day)
	switch nameBars - 1 - day {
	case 0:
		when = "in the last day"
	case 1:
		when = "yesterday"
	}
	return fmt.Sprintf("%s in two weeks, most %s", countStories(total), when)
}

func countStories(n int) string {
	if n == 1 {
		return "1 story"
	}
	return fmt.Sprintf("%d stories", n)
}

type namesColumn struct {
	Page  any
	Title string
	Names []newsName
}

func newNamesColumn(page any, title string, list []newsName) namesColumn {
	return namesColumn{page, title, list}
}

func barLeft(day int) int   { return day * 6 }
func barTop(height int) int { return 21 - height }

// lastWho says whether the name before all[i] is the last person or
// organization.
func lastWho(all []newsName, i int) bool { return i > 0 && all[i-1].Who() && !all[i].Who() }

func nameNotice(r *http.Request) string {
	switch r.URL.Query().Get("notice") {
	case "fixed":
		return "Saved. Your correction applies to every story."
	case "undone":
		return "Correction undone."
	}
	return ""
}

// reviewNames shows the names Tidings is least sure of, and every correction
// the member has made.
func (a *App) reviewNames(w http.ResponseWriter, r *http.Request) {
	uid, now := current(r).User.ID, time.Now()
	fixes, err := a.Store.nameFixes(r.Context(), uid)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	stories, err := a.Store.namedStories(r.Context(), uid, now)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	byKey := fixesByKey(fixes)
	all, err := a.gatherNames(stories, now, now.AddDate(0, 0, -7).Unix(), byKey)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v := namesView{Fixes: fixes}
	if v.TopicFixes, err = a.Store.topicFixes(r.Context(), uid); err != nil {
		a.fail(w, r, err)
		return
	}
	if v.Splits, err = a.Store.storySplits(r.Context(), uid); err != nil {
		a.fail(w, r, err)
		return
	}
	for _, n := range all {
		if _, fixed := byKey[n.key]; fixed || n.Stories < 2 || len(n.uses) == 0 {
			continue
		}
		n.chances = names.Together(n.uses)
		kind, show := names.Decide(n.key, n.uses, nil)
		if show && kind != names.None && n.chances[names.None] < .35 || !show && n.chances[names.None] > .75 || !show && n.chances[names.None] < .35 {
			continue
		}
		n.Hidden = !show
		if kind != names.None {
			n.Kind = nameKinds[kind]
		}
		n.Sentence, _, _ = names.Around(n.text, n.start, n.end, nameSentence)
		v.Unsure = append(v.Unsure, *n)
	}
	slices.SortFunc(v.Unsure, func(a, b newsName) int {
		return cmp.Or(cmp.Compare(b.Stories, a.Stories), cmp.Compare(a.key, b.key))
	})
	v.Unsure = v.Unsure[:min(maxNamesReview, len(v.Unsure))]
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Kind: "names-review", Title: "Review names and topics", Names: v, Notice: nameNotice(r)}, http.StatusOK)
}

// storyNames are the names in one story, those it uses most first.
func (a *App) storyNames(r *http.Request, e Entry) ([]newsName, error) {
	net, err := names.Default()
	if err != nil {
		return nil, err
	}
	fixes, err := a.Store.nameFixes(r.Context(), current(r).User.ID)
	if err != nil {
		return nil, err
	}
	byKey, text := fixesByKey(fixes), names.StoryText(e.Title, e.Body)
	follows, err := a.Store.followKeys(r.Context(), current(r).User.ID)
	if err != nil {
		return nil, err
	}
	recent := a.recentNames(current(r).User.ID, time.Now())
	var out []newsName
	for _, f := range names.Settle(net.InStory(text), text, byKey) {
		uses := f.Uses
		if more := recent[f.Key]; len(more) > len(uses) {
			uses = more
		}
		kind, show := names.Decide(f.Key, uses, byKey)
		if !show {
			continue
		}
		n := newsName{Name: f.Name, Entry: e.ID, Stories: len(f.Uses), start: f.Start, Follow: follows[f.Key]}
		if kind != names.None {
			n.Kind = nameKinds[kind]
		}
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b newsName) int {
		return cmp.Or(cmp.Compare(b.Stories, a.Stories), cmp.Compare(a.start, b.start))
	})
	out = out[:min(maxStoryNames, len(out))]
	// People and organizations first, each part still in order.
	slices.SortStableFunc(out, func(a, b newsName) int {
		switch {
		case a.Who() == b.Who():
			return 0
		case a.Who():
			return -1
		}
		return 1
	})
	return out, nil
}

func cleanName(raw string) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(raw, unicode.IsControl) ||
		!strings.ContainsFunc(name, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
		return "", errNameLength
	}
	return name, nil
}

// saveNameFix keeps what a member says about a name in a story they can read.
func (s *Store) saveNameFix(ctx context.Context, uid, entry int64, rawName, kind, rawSame string, now time.Time) error {
	name, err := cleanName(rawName)
	if err != nil {
		return err
	}
	f := nameFix{Name: name, key: names.Key(name)}
	if kind == "same" {
		if f.SameAs, err = cleanName(rawSame); err != nil {
			return err
		}
	} else if i := slices.Index(nameKinds, kind); i >= 0 && rawSame == "" {
		f.kind = names.Kind(i)
	} else {
		return errNameFix
	}
	e, err := s.Entry(ctx, uid, entry)
	if err != nil {
		return err
	}
	net, err := names.Default()
	if err != nil {
		return err
	}
	fixes, err := s.nameFixes(ctx, uid)
	if err != nil {
		return err
	}
	text := names.StoryText(e.Title, e.Body)
	found := net.InStory(text)
	is := func(n names.Found) bool { return n.Key == f.key }
	f.missed = !slices.ContainsFunc(found, is)
	whole, at := e.Title+"\n"+e.Body, 0
	if at = names.Locate(whole, name); at >= 0 {
		f.sentence, f.start, f.stop = names.Around(whole, at, at+len(name), nameSentence)
	} else if !slices.ContainsFunc(names.Settle(found, text, fixesByKey(fixes)), is) {
		return errNameMissing
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if f.SameAs != "" {
		if f.sameKey = names.Key(f.SameAs); f.sameKey == f.key {
			return errNameSame
		}
		// Follow a name that already stands for another one, so that a
		// correction never points at a second correction.
		var key, as string
		err := tx.QueryRowContext(ctx, `SELECT same_key,same_as FROM name_fixes WHERE user_id=? AND key=? AND same_key<>''`, uid, f.sameKey).Scan(&key, &as)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			f.sameKey, f.SameAs = key, as
		}
		if f.sameKey == f.key {
			return errNameSame
		}
		if _, err := tx.ExecContext(ctx, `UPDATE name_fixes SET same_key=?,same_as=? WHERE user_id=? AND same_key=? AND key<>?`, f.sameKey, f.SameAs, uid, f.key, f.sameKey); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO name_fixes(user_id,key,name,kind,same_key,same_as,missed,sentence,start,stop,created) VALUES(?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(user_id,key) DO UPDATE SET name=excluded.name,kind=excluded.kind,same_key=excluded.same_key,same_as=excluded.same_as,missed=excluded.missed,sentence=excluded.sentence,start=excluded.start,stop=excluded.stop,created=excluded.created`,
		uid, f.key, f.Name, f.kind, f.sameKey, f.SameAs, f.missed, f.sentence, f.start, f.stop, now.Unix()); err != nil {
		return err
	}
	var total, missed int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(missed),0) FROM name_fixes WHERE user_id=?`, uid).Scan(&total, &missed); err != nil {
		return err
	}
	if total > maxNameFixes || f.missed && missed > maxMissedNames {
		return errNameFixLimit
	}
	return tx.Commit()
}

func (a *App) fixName(w http.ResponseWriter, r *http.Request) {
	for _, field := range []string{"entry", "name", "kind"} {
		if len(r.PostForm[field]) != 1 {
			a.bad(w, r, errNameFix.Error())
			return
		}
	}
	entry, err := strconv.ParseInt(r.PostForm.Get("entry"), 10, 64)
	if err != nil || entry < 1 || len(r.PostForm["same_as"]) > 1 {
		a.bad(w, r, errNameFix.Error())
		return
	}
	kind, same := r.PostForm.Get("kind"), strings.TrimSpace(r.PostForm.Get("same_as"))
	if same != "" {
		// Someone who fills in the other name means it.
		kind = "same"
	}
	err = a.Store.saveNameFix(r.Context(), current(r).User.ID, entry, r.PostForm.Get("name"), kind, same, time.Now())
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
	case slices.Contains([]error{errNameFix, errNameLength, errNameMissing, errNameSame, errNameFixLimit}, err):
		a.bad(w, r, err.Error())
	case err != nil:
		a.fail(w, r, err)
	default:
		target, _ := url.Parse(back(r))
		if target == nil || target.Path != "/news" && !strings.HasPrefix(target.Path, "/names") && !strings.HasPrefix(target.Path, "/story/") {
			target = &url.URL{Path: "/news"}
		}
		if !strings.HasPrefix(target.Path, "/story/") {
			q := target.Query()
			q.Set("notice", "fixed")
			target.RawQuery, target.Fragment = q.Encode(), ""
		} else {
			target.Fragment = "names"
		}
		http.Redirect(w, r, target.String(), http.StatusSeeOther)
	}
}

func (a *App) removeNameFix(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	result, err := a.Store.DB.ExecContext(r.Context(), `DELETE FROM name_fixes WHERE id=? AND user_id=?`, id, current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	http.Redirect(w, r, "/names/review?notice=undone", http.StatusSeeOther)
}

// downloadNameFixes writes one correction a line, as scripts/names reads
// them. The member decides whether anyone else sees the file.
func (a *App) downloadNameFixes(w http.ResponseWriter, r *http.Request) {
	fixes, err := a.Store.nameFixes(r.Context(), current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tidings-names.jsonl"`)
	w.Header().Set("Cache-Control", "private, no-store")
	out := json.NewEncoder(w)
	out.SetEscapeHTML(false)
	for _, f := range slices.Backward(fixes) {
		row := struct {
			Name     string `json:"name"`
			Kind     string `json:"kind"`
			SameAs   string `json:"same_as,omitempty"`
			Missed   bool   `json:"missed,omitempty"`
			Sentence string `json:"sentence"`
			Start    int    `json:"start"`
			End      int    `json:"end"`
		}{f.Name, f.Kind, f.SameAs, f.missed, f.sentence, f.start, f.stop}
		if f.SameAs != "" {
			row.Kind = "same"
		}
		if err := out.Encode(row); err != nil {
			return
		}
	}
}
