// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/airencracken/tidings/internal/topics"
)

// Two sources are alike when the topics net places their stories close
// together, and when they share words few other sources use. The net knows
// that a story about exploits is near one about malware; the words keep apart
// what it blurs, such as places.
//
// Some sources are a little like everything, general news above all. So a
// likeness counts by how far it stands out from how alike each of the two is
// to the rest of the directory.

const (
	// sharedWordShare is how much shared words count beside the net. Between
	// 0.25 and 0.5 did equally well for readers made up from the directory.
	sharedWordShare = 0.4
	// closestSources is how many of a reader's sources a new one is compared
	// with. The average of everything they follow is like none of it.
	closestSources = 2
	// senseStories is how many recent stories place a source.
	senseStories = 40
	// standsOut is how far above ordinary a likeness must be to name it as
	// the reason for a suggestion.
	standsOut = 2.0
)

// sourceSense is what one source writes about.
type sourceSense struct {
	sense topics.Sense
	words termVector
	// usual and spread are how alike it is to the directory's sources, for
	// the net and for words.
	usual, spread [2]float64
}

// sourceMap places the directory's sources.
type sourceMap struct {
	space  profileSpace
	middle topics.Sense
	at     map[string]*sourceSense
	// all is the same sources in a fixed order.
	all []*sourceSense
	// using lists the sources that use each word, to compare words quickly.
	using map[string][]wordUse
}

type wordUse struct {
	source int
	weight float64
}

// storiesSense places a source by its recent stories.
func storiesSense(stories []Entry) topics.Sense {
	net, err := topics.Default()
	if err != nil || len(stories) == 0 {
		return topics.Sense{}
	}
	var all []topics.Sense
	for _, e := range stories[:min(senseStories, len(stories))] {
		all = append(all, net.Sense(plainText(e.Title, 500), plainText(e.Body, profileText)))
	}
	return topics.Middle(all)
}

func unitWords(v termVector) termVector {
	total := 0.0
	for _, w := range v {
		total += w * w
	}
	out := make(termVector, len(v))
	for stem, w := range v {
		out[stem] = w / math.Sqrt(total)
	}
	return out
}

func newSourceMap(profiles map[string]TopicProfile, space profileSpace) *sourceMap {
	m := &sourceMap{space: space, at: map[string]*sourceSense{}, using: map[string][]wordUse{}}
	urls := make([]string, 0, len(profiles))
	for url := range profiles {
		urls = append(urls, url)
	}
	slices.Sort(urls)
	var senses []topics.Sense
	for _, url := range urls {
		p := profiles[url]
		sense, ok := topics.ParseSense(p.Sense)
		if !ok || p.Stories < likeLeast {
			continue
		}
		s := &sourceSense{sense: sense, words: unitWords(space.weigh(p.vector()))}
		for stem, w := range s.words {
			m.using[stem] = append(m.using[stem], wordUse{len(m.all), w})
		}
		m.at[url], m.all, senses = s, append(m.all, s), append(senses, sense)
	}
	m.middle = topics.Middle(senses)
	for _, s := range m.all {
		m.settle(s)
	}
	return m
}

// settle works out how alike a source is to the directory's.
func (m *sourceMap) settle(s *sourceSense) {
	words := make([]float64, len(m.all))
	for stem, w := range s.words {
		for _, use := range m.using[stem] {
			words[use.source] += w * use.weight
		}
	}
	net := make([]float64, len(m.all))
	for i, other := range m.all {
		net[i] = s.sense.Toward(other.sense, m.middle)
	}
	for i, values := range [][]float64{net, words} {
		s.usual[i], s.spread[i] = spreadOf(values)
	}
}

func spreadOf(values []float64) (mean, spread float64) {
	if len(values) == 0 {
		return 0, 1
	}
	for _, v := range values {
		mean += v / float64(len(values))
	}
	for _, v := range values {
		spread += (v - mean) * (v - mean) / float64(len(values))
	}
	// Without a floor, a source like no other would find anything unusual.
	return mean, max(math.Sqrt(spread), 0.01)
}

// place puts a source that is not in the directory on the map. It returns nil
// for one with too few stories.
func (m *sourceMap) place(stories []Entry) *sourceSense {
	if len(stories) < likeLeast || len(m.all) < 2 {
		return nil
	}
	sense := storiesSense(stories)
	if sense == (topics.Sense{}) {
		return nil
	}
	s := &sourceSense{sense: sense, words: unitWords(m.space.weigh(ProfileStories(stories, time.Now()).vector()))}
	m.settle(s)
	return s
}

// alike is how far two sources' likeness stands out: about 0 for any two
// sources, and 3 or more for close ones.
func (m *sourceMap) alike(a, b *sourceSense) float64 {
	words := 0.0
	for stem, w := range a.words {
		words += w * b.words[stem]
	}
	out := 0.0
	for i, v := range []float64{a.sense.Toward(b.sense, m.middle), words} {
		out += []float64{1, sharedWordShare}[i] * ((v-a.usual[i])/a.spread[i] + (v-b.usual[i])/b.spread[i]) / 2
	}
	return out
}

// readerSource is a source the reader follows, on the map.
type readerSource struct {
	Title string
	*sourceSense
}

type closeSource struct {
	title string
	alike float64
}

// closest is how alike a directory source is to the reader's closest sources,
// and which of those stand out, closest first.
func (m *sourceMap) closest(url string, mine []readerSource) (float64, []string) {
	if m == nil || m.at[url] == nil || len(mine) == 0 {
		return 0, nil
	}
	near := make([]closeSource, 0, len(mine))
	for _, r := range mine {
		near = append(near, closeSource{r.Title, m.alike(m.at[url], r.sourceSense)})
	}
	slices.SortStableFunc(near, func(a, b closeSource) int {
		switch {
		case a.alike > b.alike:
			return -1
		case a.alike < b.alike:
			return 1
		}
		return 0
	})
	near = near[:min(closestSources, len(near))]
	total := 0.0
	var names []string
	for _, c := range near {
		total += c.alike / float64(len(near))
		if c.alike >= standsOut {
			names = append(names, c.title)
		}
	}
	return total, names
}

// placedSources remembers where followed sources outside the directory are.
// It is worked out from their public stories, so it is the same for every
// member and holds nothing about any of them.
type placedSources struct {
	mu sync.Mutex
	on *sourceMap
	at map[int64]placedSource
}

type placedSource struct {
	newest int64
	*sourceSense
}

// readerSources are the sources a member follows, on the map. One whose
// stories they mostly skip is left out.
func (a *App) readerSources(ctx context.Context, uid int64, m *sourceMap, now time.Time) ([]readerSource, error) {
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT f.id,f.url,f.title,
 coalesce((SELECT max(e.id) FROM entries e WHERE e.feed_id=f.id AND e.import_owner IS NULL),0),
 coalesce(taste.liked,0),coalesce(taste.skipped,0)
 FROM subscriptions s JOIN feeds f ON f.id=s.feed_id
 LEFT JOIN (SELECT e.feed_id,sum(st.skipped=0 AND (st.read=1 OR st.saved=1)) AS liked,sum(st.skipped) AS skipped
  FROM states st JOIN entries e ON e.id=st.entry_id WHERE st.user_id=? AND e.published>=? GROUP BY e.feed_id) taste ON taste.feed_id=f.id
 WHERE s.user_id=? ORDER BY f.title COLLATE NOCASE,f.id`, uid, now.AddDate(0, 0, -recommendationDays).Unix(), uid)
	if err != nil {
		return nil, err
	}
	type followed struct {
		id, newest int64
		url, title string
	}
	var feeds []followed
	for rows.Next() {
		var f followed
		var liked, skipped int
		if err := rows.Scan(&f.id, &f.url, &f.title, &f.newest, &liked, &skipped); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if skipped >= likeLeast && skipped > liked {
			continue
		}
		feeds = append(feeds, f)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []readerSource
	for _, f := range feeds {
		at := m.at[f.url]
		if at == nil {
			if at, err = a.placeFollowed(ctx, m, f.id, f.newest); err != nil {
				return nil, err
			}
		}
		if at != nil {
			out = append(out, readerSource{f.title, at})
		}
	}
	return out, nil
}

// sameHeadlines is how many recent headlines two feeds share when they are the
// same source at two addresses. One could be chance.
const sameHeadlines = 2

// followedElsewhere are the directory sources a member already follows at
// another address, told by their headlines.
func (s *Store) followedElsewhere(ctx context.Context, uid int64, profiles map[string]TopicProfile, now time.Time) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT e.feed_id,e.title FROM entries e JOIN subscriptions s ON s.feed_id=e.feed_id
 WHERE s.user_id=? AND e.import_owner IS NULL AND e.published>=?`, uid, now.Add(-profileKeptFor).Unix())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	carrying := map[string][]int64{}
	for rows.Next() {
		var feed int64
		var title string
		if err := rows.Scan(&feed, &title); err != nil {
			return nil, err
		}
		title = plainText(title, 140)
		if !slices.Contains(carrying[title], feed) {
			carrying[title] = append(carrying[title], feed)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for url, p := range profiles {
		shared := map[int64]int{}
		for i, headline := range p.Headlines {
			if slices.Contains(p.Headlines[:i], headline) {
				continue
			}
			for _, feed := range carrying[headline] {
				if shared[feed]++; shared[feed] >= sameHeadlines {
					out[url] = true
				}
			}
		}
	}
	return out, nil
}

func (a *App) placeFollowed(ctx context.Context, m *sourceMap, feed, newest int64) (*sourceSense, error) {
	a.placed.mu.Lock()
	defer a.placed.mu.Unlock()
	if a.placed.on != m {
		a.placed.on, a.placed.at = m, map[int64]placedSource{}
	}
	if known, ok := a.placed.at[feed]; ok && known.newest == newest {
		return known.sourceSense, nil
	}
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT title,substr(body,1,?),published FROM entries
 WHERE feed_id=? AND import_owner IS NULL ORDER BY published DESC,id DESC LIMIT ?`, profileText*4, feed, senseStories)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var stories []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Title, &e.Body, &e.Published); err != nil {
			return nil, err
		}
		stories = append(stories, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	at := m.place(stories)
	a.placed.at[feed] = placedSource{newest, at}
	return at, nil
}
