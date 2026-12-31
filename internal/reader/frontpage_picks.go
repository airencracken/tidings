// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The Front pages shelf offers a few of each day's stories: the ones closest
// to the member's reading, and the most upvoted whatever they are about.
// While a day is open, room for the first kind opens little by little, so the
// morning does not use it all. When the day has settled, a last look fills
// the rest and adds the most upvoted, and the day is final. A story once
// shown stays, so the shelf only ever grows, newest first, and one the member
// already has from a source is left out.

const (
	picksForYou = 8
	picksTop    = 2
	// picksAlike is how many stories a day may share one reason, so a busy
	// subject does not fill the shelf.
	picksAlike = 3
	picksDays  = 7
	// pickFit is how close a headline must be to the member's reading, out
	// of 60. A headline has few words, so one shared by chance scores high;
	// a story must share two, or fit much better than that.
	pickFit      = 3.5
	pickFitAlone = 5.0
	// pickFitChosen is enough for a front page whose editors choose a few
	// stories a day, where one shared word is seldom chance.
	pickFitChosen = 1.5
	// picksOpen is how often a day gets room for one more story for them. One
	// that fits at least pickFitEarly and gains pickPaceEarly points an hour
	// may take the next place early. A saved interest in the headline is 8.
	picksOpen     = 3 * time.Hour
	pickFitEarly  = 8
	pickPaceEarly = 30
	// picksLook is how long a choice stands before an open day is looked at
	// again. What there is to choose from changes about once an hour.
	picksLook = 10 * time.Minute
	// picksNew is how long an added story is marked new.
	picksNew = 30 * time.Minute
)

// frontPick is one story chosen for a member, as stored.
type frontPick struct {
	Source string `json:"source"`
	Key    string `json:"key"`
	// Reason says what in the member's reading it is close to; a story
	// chosen for its points alone has none.
	Reason string `json:"reason,omitempty"`
	// Added is when it joined the shelf, or 0 for what was there on the
	// member's first visit.
	Added int64 `json:"added,omitempty"`
}

// dayPicks is a member's choice for one day, as stored. Tidings 0.32 stored
// the picks alone, always of a finished day.
type dayPicks struct {
	Final  bool        `json:"final"`
	Looked int64       `json:"looked"`
	Picks  []frontPick `json:"picks"`
	// stored is the row this was read from, or "" when there is none.
	stored string
}

func readDayPicks(stored string) (dayPicks, error) {
	d := dayPicks{stored: stored}
	if strings.HasPrefix(strings.TrimSpace(stored), "[") {
		d.Final = true
		return d, json.Unmarshal([]byte(stored), &d.Picks)
	}
	return d, json.Unmarshal([]byte(stored), &d)
}

type pickedStory struct {
	frontStory
	Reason string
	Added  int64
	// Also is the same story on another front page with comments.
	Also *frontStory
}

type frontDay struct {
	Day string
	// Open says stories may still be added, and Today that it is the newest.
	Open, Today bool
	ForYou, Top []pickedStory
}

// Label is the day in words.
func (d frontDay) Label() string {
	if d.Today {
		return "Today so far"
	}
	day, err := time.Parse(dayLayout, d.Day)
	if err != nil {
		return d.Day
	}
	return day.Format("Monday, January 2")
}

// frontNew says whether a story was added on this visit or just before it.
func frontNew(added int64) bool {
	return added > 0 && time.Since(time.Unix(added, 0)) < picksNew
}

// frontAdded says how long ago a story was added.
func frontAdded(added int64) string {
	switch hours := int(time.Since(time.Unix(added, 0)).Hours()); {
	case added <= 0:
		return ""
	case hours < 1:
		return "Added within the hour"
	case hours == 1:
		return "Added an hour ago"
	default:
		return fmt.Sprintf("Added %d hours ago", hours)
	}
}

type frontPagesView struct {
	Days   []frontDay
	Status frontStatus
}

// pickReader is what choosing needs to know about a member.
type pickReader struct {
	topics      []readingInterest
	taste       termVector
	avoid       termVector
	fromReading bool
	space       profileSpace
	// has are the addresses of stories they can already read, and follows
	// the sites of their sources.
	has, follows map[string]bool
	// whole are the front pages they follow and can read in full.
	whole map[string]bool
	muted func(frontStory) bool
	// shown are the stories the shelf shows on other days.
	shown map[string]bool
}

// fitNeeded is how close a story sharing some words must be to count.
func fitNeeded(source string, shared int) float64 {
	switch {
	case slices.ContainsFunc(frontFeeds, func(feed frontFeed) bool { return feed.Few && feed.Source == source }):
		return pickFitChosen
	case shared > 1:
		return pickFit
	}
	return pickFitAlone
}

// pickRoom is how many stories a day may hold.
type pickRoom struct {
	forYou, top int
	// early lets one outstanding story take a place before it opens.
	early bool
}

// roomAt is the room a day has at a time.
func roomAt(day, now time.Time, settled bool) pickRoom {
	if settled {
		return pickRoom{forYou: picksForYou, top: picksTop}
	}
	open := 1 + int(now.Sub(day)/picksOpen)
	return pickRoom{forYou: max(0, min(picksForYou, open)), early: open < picksForYou}
}

// choosePicks picks the stories a day has room for beside those it had, for
// the member first.
func choosePicks(stories []frontStory, reader pickReader, had []frontPick, room pickRoom, now time.Time) []frontPick {
	type rated struct {
		frontStory
		score  float64
		pace   float64
		reason string
	}
	var close, rest []rated
	seen, sites := map[string]bool{}, map[string]bool{}
	forYou, top := 0, 0
	alike := map[string]int{}
	for _, pick := range had {
		if pick.Reason == "" {
			top++
		} else {
			forYou++
			alike[pick.Reason]++
		}
		for _, f := range stories {
			if f.Source == pick.Source && f.Key == pick.Key {
				seen[f.URL] = true
				sites[f.Site] = sites[f.Site] || pick.Reason != ""
			}
		}
	}
	for _, f := range stories {
		if reader.shown[f.URL] || seen[f.URL] || reader.whole[f.Source] || reader.has[f.URL] || reader.follows[f.Site] && !sharedSites[f.Site] || reader.muted(f) {
			continue
		}
		seen[f.URL] = true
		r := rated{frontStory: f, pace: f.pace(now)}
		if total, matched := interestsScore(reader.topics, storyFields(f.Title, nil, "", "")); total > 0 {
			r.score, r.reason = float64(total), interestsReason(matched)
		}
		words := reader.space.weigh(storiesVector([]string{f.Title}))
		fit := tasteScore(reader.taste, reader.avoid, words)
		// Name shared words as the headline spells them.
		named := reader.space
		named.words = topicTerms(f.Title)
		if shared := named.sharedWords(reader.taste, words, 3); len(shared) > 0 && fit >= fitNeeded(f.Source, len(shared)) {
			if fit > r.score {
				r.reason = "Close to what you follow: " + listWords(shared)
				if reader.fromReading {
					r.reason = "Close to your reading: " + listWords(shared)
				}
			}
			r.score += fit
		}
		if r.score > 0 {
			close = append(close, r)
		} else {
			rest = append(rest, r)
		}
	}
	// Points only settle near ties: ten times the points is worth one. A
	// young story counts for what half a day at its pace would bring.
	weight := func(r rated) float64 { return r.score + math.Log10(max(float64(r.Points), 12*r.pace)+1) }
	slices.SortStableFunc(close, func(a, b rated) int { return cmp.Compare(weight(b), weight(a)) })
	picks := []frontPick{}
	for _, r := range close {
		early := room.early && forYou == room.forYou && r.score >= pickFitEarly && r.pace >= pickPaceEarly
		if forYou >= room.forYou && !early || alike[r.reason] == picksAlike || sites[r.Site] && !sharedSites[r.Site] {
			rest = append(rest, r)
			continue
		}
		sites[r.Site] = true
		picks = append(picks, frontPick{Source: r.Source, Key: r.Key, Reason: r.reason})
		alike[r.reason]++
		forYou++
	}
	slices.SortStableFunc(rest, func(a, b rated) int { return cmp.Compare(b.Points, a.Points) })
	for _, r := range rest {
		if top >= room.top || r.Points == 0 {
			break
		}
		picks = append(picks, frontPick{Source: r.Source, Key: r.Key})
		top++
	}
	return picks
}

// frontDaysReady are the newest finished days whose Hacker News stories
// have been read, newest first.
func (s *Store) frontDaysReady(ctx context.Context, now time.Time, limit int) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT day FROM frontpage_days WHERE source='hn' AND day<? AND day>=? ORDER BY day DESC LIMIT ?",
		now.UTC().Format(dayLayout), now.UTC().AddDate(0, 0, -picksDays-1).Format(dayLayout), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var days []string
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			return nil, err
		}
		days = append(days, day)
	}
	return days, rows.Err()
}

func (s *Store) frontStories(ctx context.Context, day string) ([]frontStory, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT source,key,day,title,url,site,points FROM frontpage_stories WHERE day=? ORDER BY points DESC,source,key", day)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var stories []frontStory
	for rows.Next() {
		var f frontStory
		if err := rows.Scan(&f.Source, &f.Key, &f.Day, &f.Title, &f.URL, &f.Site, &f.Points); err != nil {
			return nil, err
		}
		stories = append(stories, f)
	}
	return stories, rows.Err()
}

// pickReader gathers what choosing a member's stories needs.
func (a *App) pickReader(ctx context.Context, uid int64, now time.Time) (pickReader, error) {
	var p pickReader
	phrases, err := a.Store.savedInterests(ctx, uid)
	if err != nil {
		return p, err
	}
	if p.topics, err = a.Store.interestProfile(ctx, uid, now, phrases); err != nil {
		return p, err
	}
	taste, err := a.Store.readingTaste(ctx, uid, now)
	if err != nil {
		return p, err
	}
	set, err := a.profiles(ctx)
	if err != nil {
		return p, err
	}
	p.space, p.fromReading = set.space, taste.fromReading
	p.taste, p.avoid = set.space.weigh(taste.like), set.space.weigh(taste.avoid)
	feeds, err := a.Store.Feeds(ctx, uid, false)
	if err != nil {
		return p, err
	}
	var addresses []string
	p.whole = map[string]bool{}
	for _, f := range feeds {
		site := siteOf(f.URL)
		if source := fewFrom(site); source != "" {
			p.whole[source] = true
		}
		// Following a busy front page's own feed must not empty the shelf.
		if !busyFrontPage(site) {
			addresses = append(addresses, f.URL)
		}
	}
	p.follows = directorySites(addresses)
	if p.has, err = a.Store.storyAddresses(ctx, uid, now); err != nil {
		return p, err
	}
	p.muted, err = a.Store.frontMutes(ctx, uid)
	return p, err
}

// storyAddresses are the links of recent stories from the member's sources,
// other than the busy front pages' own feeds, and of pages they saved.
func (s *Store) storyAddresses(ctx context.Context, uid int64, now time.Time) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT e.url,f.url FROM entries e JOIN feeds f ON f.id=e.feed_id
 WHERE e.published>=? AND e.url<>'' AND (e.import_owner=? OR e.import_owner IS NULL AND EXISTS(SELECT 1 FROM subscriptions s WHERE s.feed_id=e.feed_id AND s.user_id=?))`,
		now.AddDate(0, 0, -30).Unix(), uid, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	has := map[string]bool{}
	for rows.Next() {
		var address, feed string
		if err := rows.Scan(&address, &feed); err != nil {
			return nil, err
		}
		if !busyFrontPage(siteOf(feed)) {
			has[CleanArticleURL(address)] = true
		}
	}
	return has, rows.Err()
}

// frontMutes says whether a member muted a story: by a topic, by what gives one away,
// or by a word they muted everywhere.
func (s *Store) frontMutes(ctx context.Context, uid int64) (func(frontStory) bool, error) {
	mutes, err := s.topicMutes(ctx, uid)
	if err != nil {
		return nil, err
	}
	var rules string
	if err := s.DB.QueryRowContext(ctx, "SELECT json_group_array(json_array(words,in_summary)) FROM muted_keywords WHERE user_id=? AND everywhere=1", uid).Scan(&rules); err != nil {
		return nil, err
	}
	return func(f frontStory) bool {
		return keywordsMute(f.Title, "", rules) || mutes.hide(f.Title, "", f.URL)
	}, nil
}

// storedPicks returns a member's choices by day.
func (s *Store) storedPicks(ctx context.Context, uid int64) (map[string]dayPicks, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT day,picks FROM frontpage_picks WHERE user_id=?", uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	stored := map[string]dayPicks{}
	for rows.Next() {
		var day, data string
		if err := rows.Scan(&day, &data); err != nil {
			return nil, err
		}
		if stored[day], err = readDayPicks(data); err != nil {
			return nil, err
		}
	}
	return stored, rows.Err()
}

// keepPicks replaces the choice before was read from with next, unless
// another page did so meanwhile, and returns the one that stands.
func (s *Store) keepPicks(ctx context.Context, uid int64, day string, before, next dayPicks) (dayPicks, error) {
	if next.Picks == nil {
		next.Picks = []frontPick{}
	}
	data, err := json.Marshal(next)
	if err != nil {
		return dayPicks{}, err
	}
	var kept string
	err = s.DB.QueryRowContext(ctx, `INSERT INTO frontpage_picks(user_id,day,picks) VALUES(?,?,?)
 ON CONFLICT(user_id,day) DO UPDATE SET picks=excluded.picks WHERE picks=? RETURNING picks`, uid, day, string(data), before.stored).Scan(&kept)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.DB.QueryRowContext(ctx, "SELECT picks FROM frontpage_picks WHERE user_id=? AND day=?", uid, day).Scan(&kept)
	}
	if err != nil {
		return dayPicks{}, err
	}
	return readDayPicks(kept)
}

// frontPagesFor is a member's shelf: the last week, newest day first.
func (a *App) frontPagesFor(ctx context.Context, uid int64, now time.Time) ([]frontDay, error) {
	ready, err := a.Store.frontDaysReady(ctx, now, picksDays)
	if err != nil {
		return nil, err
	}
	stored, err := a.Store.storedPicks(ctx, uid)
	if err != nil {
		return nil, err
	}
	muted, err := a.Store.frontMutes(ctx, uid)
	if err != nil {
		return nil, err
	}
	type shelfDay struct {
		start         time.Time
		stories       []frontStory
		settled, open bool
	}
	var days []shelfDay
	shown := map[string]bool{}
	today, since := now.UTC().Truncate(24*time.Hour), openSince(now)
	for back := 0; back <= picksDays && len(days) < picksDays; back++ {
		d := shelfDay{start: today.AddDate(0, 0, -back)}
		name := d.start.Format(dayLayout)
		d.settled = slices.Contains(ready, name)
		d.open = !d.settled && !d.start.Before(since)
		choice, chosen := stored[name]
		// A day whose last reading is late still shows what it had.
		if !d.settled && !d.open && !chosen {
			continue
		}
		if d.stories, err = a.Store.frontStories(ctx, name); err != nil {
			return nil, err
		}
		if d.open && len(d.stories) == 0 {
			continue
		}
		for _, pick := range choice.Picks {
			if i := slices.IndexFunc(d.stories, func(f frontStory) bool { return f.Source == pick.Source && f.Key == pick.Key }); i >= 0 {
				shown[d.stories[i].URL] = true
			}
		}
		days = append(days, d)
	}
	posted := a.frontPosted.Load()
	var reader *pickReader
	var out []frontDay
	for _, d := range days {
		name := d.start.Format(dayLayout)
		choice := stored[name]
		room := roomAt(d.start, now, d.settled)
		due := d.settled && !choice.Final || d.open && now.Sub(time.Unix(choice.Looked, 0)) >= picksLook
		if due {
			if reader == nil {
				gathered, err := a.pickReader(ctx, uid, now)
				if err != nil {
					return nil, err
				}
				gathered.shown = shown
				reader = &gathered
			}
			if d.open && posted != nil {
				for i := range d.stories {
					if d.stories[i].Source == frontHN {
						d.stories[i].Posted = (*posted)[d.stories[i].Key]
					}
				}
			}
			added := choosePicks(d.stories, *reader, choice.Picks, room, now)
			// On a first visit everything is new, which says nothing.
			if len(stored) > 0 {
				for i := range added {
					added[i].Added = now.Unix()
				}
			}
			next := dayPicks{Final: d.settled, Looked: now.Unix(), Picks: append(added, choice.Picks...)}
			if choice, err = a.Store.keepPicks(ctx, uid, name, choice, next); err != nil {
				return nil, err
			}
			for _, f := range d.stories {
				if slices.ContainsFunc(choice.Picks, func(p frontPick) bool { return p.Source == f.Source && p.Key == f.Key }) {
					shown[f.URL] = true
				}
			}
		}
		day := layOutDay(name, d.stories, choice.Picks, muted)
		day.Open, day.Today = d.open, d.open && d.start.Equal(today)
		out = append(out, day)
	}
	return out, nil
}

// layOutDay pairs a day's picks with their stories. A word muted since they
// were chosen still hides them.
func layOutDay(day string, stories []frontStory, picks []frontPick, muted func(frontStory) bool) frontDay {
	d := frontDay{Day: day}
	for _, pick := range picks {
		i := slices.IndexFunc(stories, func(f frontStory) bool { return f.Source == pick.Source && f.Key == pick.Key })
		if i < 0 || muted(stories[i]) {
			continue
		}
		story := pickedStory{frontStory: stories[i], Reason: pick.Reason, Added: pick.Added}
		if j := slices.IndexFunc(stories, func(f frontStory) bool { return f.URL == story.URL && f.Source != story.Source && f.Discussion() != "" }); j >= 0 {
			story.Also = &stories[j]
		}
		if strings.TrimSpace(pick.Reason) == "" {
			d.Top = append(d.Top, story)
		} else {
			d.ForYou = append(d.ForYou, story)
		}
	}
	return d
}

// frontPagesPage serves GET /front-pages.
func (a *App) frontPagesPage(w http.ResponseWriter, r *http.Request) {
	var v frontPagesView
	var err error
	if v.Status, err = a.Store.frontStatus(r.Context()); err == nil && v.Status.Enabled {
		v.Days, err = a.frontPagesFor(r.Context(), current(r).User.ID, time.Now())
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.render(w, r, page{Title: "Front pages", Kind: "front-pages", FrontPages: v, Notice: notice(r)}, http.StatusOK)
}
