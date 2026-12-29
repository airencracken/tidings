// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The Front pages shelf offers a few of each finished day's stories: the
// ones closest to the member's reading, and the most upvoted whatever they
// are about. A day's stories are chosen once and stay, so the shelf never
// reshuffles, and a story the member already has from a source is left out.

const (
	picksForYou = 5
	picksTop    = 2
	picksDays   = 7
	// pickFit is how close a headline must be to the member's reading, out
	// of 60. A headline has few words, so one shared by chance scores high;
	// a story must share two, or fit much better than that.
	pickFit      = 3.5
	pickFitAlone = 5.0
	// pickFitChosen is enough for a front page whose editors choose a few
	// stories a day, where one shared word is seldom chance.
	pickFitChosen = 1.5
)

// frontPick is one story chosen for a member, as stored.
type frontPick struct {
	Source string `json:"source"`
	Key    string `json:"key"`
	// Reason says what in the member's reading it is close to; a story
	// chosen for its points alone has none.
	Reason string `json:"reason,omitempty"`
}

type pickedStory struct {
	frontStory
	Reason string
	// Also is the same story on another front page with comments.
	Also *frontStory
}

type frontDay struct {
	Day         string
	ForYou, Top []pickedStory
}

// Label is the day in words.
func (d frontDay) Label() string {
	day, err := time.Parse(dayLayout, d.Day)
	if err != nil {
		return d.Day
	}
	return day.Format("Monday, January 2")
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

// choosePicks picks a day's stories for a member, for them first.
func choosePicks(stories []frontStory, reader pickReader) []frontPick {
	type rated struct {
		frontStory
		score  float64
		reason string
	}
	var close, rest []rated
	seen := map[string]bool{}
	for _, f := range stories {
		if seen[f.URL] || reader.whole[f.Source] || reader.has[f.URL] || reader.follows[f.Site] && !sharedSites[f.Site] || reader.muted(f) {
			continue
		}
		seen[f.URL] = true
		r := rated{frontStory: f}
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
	// Points only settle near ties: ten times the points is worth one.
	weight := func(r rated) float64 { return r.score + math.Log10(float64(r.Points+1)) }
	slices.SortStableFunc(close, func(a, b rated) int { return cmp.Compare(weight(b), weight(a)) })
	picks := []frontPick{}
	sites := map[string]bool{}
	for _, r := range close {
		if len(picks) == picksForYou || sites[r.Site] && !sharedSites[r.Site] {
			rest = append(rest, r)
			continue
		}
		sites[r.Site] = true
		picks = append(picks, frontPick{Source: r.Source, Key: r.Key, Reason: r.reason})
	}
	slices.SortStableFunc(rest, func(a, b rated) int { return cmp.Compare(b.Points, a.Points) })
	top := 0
	for _, r := range rest {
		if top == picksTop || r.Points == 0 {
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

// frontMutes says whether a member muted a story: by a topic, or by a word
// they muted everywhere.
func (s *Store) frontMutes(ctx context.Context, uid int64) (func(frontStory) bool, error) {
	topics, err := s.mutedTopics(ctx, uid)
	if err != nil {
		return nil, err
	}
	var rules string
	if err := s.DB.QueryRowContext(ctx, "SELECT json_group_array(json_array(words,in_summary)) FROM muted_keywords WHERE user_id=? AND everywhere=1", uid).Scan(&rules); err != nil {
		return nil, err
	}
	return func(f frontStory) bool {
		return keywordsMute(f.Title, "", rules) || topicMuted(f.Title, nil, f.URL, topics)
	}, nil
}

// storedPicks returns a member's stories for a day, or found false when
// they have not been chosen.
func (s *Store) storedPicks(ctx context.Context, uid int64) (map[string][]frontPick, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT day,picks FROM frontpage_picks WHERE user_id=?", uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	stored := map[string][]frontPick{}
	for rows.Next() {
		var day, data string
		if err := rows.Scan(&day, &data); err != nil {
			return nil, err
		}
		picks := []frontPick{}
		if err := json.Unmarshal([]byte(data), &picks); err != nil {
			return nil, err
		}
		stored[day] = picks
	}
	return stored, rows.Err()
}

// keepPicks stores a day's choice unless one was made meanwhile, and
// returns the one that stands.
func (s *Store) keepPicks(ctx context.Context, uid int64, day string, picks []frontPick) ([]frontPick, error) {
	data, err := json.Marshal(picks)
	if err != nil {
		return nil, err
	}
	var kept string
	if err := s.DB.QueryRowContext(ctx, `INSERT INTO frontpage_picks(user_id,day,picks) VALUES(?,?,?)
 ON CONFLICT(user_id,day) DO UPDATE SET picks=picks RETURNING picks`, uid, day, string(data)).Scan(&kept); err != nil {
		return nil, err
	}
	var standing []frontPick
	return standing, json.Unmarshal([]byte(kept), &standing)
}

// frontPagesFor is a member's shelf: the last week, newest day first.
func (a *App) frontPagesFor(ctx context.Context, uid int64, now time.Time) ([]frontDay, error) {
	days, err := a.Store.frontDaysReady(ctx, now, picksDays)
	if err != nil || len(days) == 0 {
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
	var reader *pickReader
	var out []frontDay
	for _, day := range days {
		stories, err := a.Store.frontStories(ctx, day)
		if err != nil {
			return nil, err
		}
		picks, chosen := stored[day]
		if !chosen {
			if reader == nil {
				gathered, err := a.pickReader(ctx, uid, now)
				if err != nil {
					return nil, err
				}
				reader = &gathered
			}
			if picks, err = a.Store.keepPicks(ctx, uid, day, choosePicks(stories, *reader)); err != nil {
				return nil, err
			}
		}
		out = append(out, layOutDay(day, stories, picks, muted))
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
		story := pickedStory{frontStory: stories[i], Reason: pick.Reason}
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
