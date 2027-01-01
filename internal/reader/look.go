// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/airencracken/tidings/internal/meaning"
)

// Worth a look is one short list of stories: ones about a member's interests
// from sources they follow, and ones from places they don't. It is made from
// stories this server already has, and asks nobody for more.

const (
	lookPath = "/worth-a-look"
	// lookLimit is how many stories the page has at most, and lookNew how many
	// of them can be from places the member doesn't follow. Followed sources
	// get no more than lookKnown while there are others to show.
	lookLimit = 12
	lookNew   = 6
	lookKnown = 8
	// lookPerSource and lookPerInterest keep the page varied.
	lookPerSource   = 2
	lookPerInterest = 3
	// lookMeant is how many places are kept for stories that are about a saved
	// interest without using its words. Word matches score higher and would
	// take them all.
	lookMeant = 3
	// lookAside is how many stories can be there for another reason than an
	// interest.
	lookAside = 3
	// lookLearned is how many can be there for topics Tidings learned, for a
	// member who saved interests of their own.
	lookLearned = 3
	// lookNewDays is how old a story from elsewhere can be, and lookFrontDays
	// how many days of front pages are looked at.
	lookNewDays   = 14
	lookFrontDays = 4
	// lookSources is how many close sources are looked at.
	lookSources = 8
	maxAbout    = 60
)

// How the net and the word rules are mixed. These come from 42 phrases and
// 7,609 stories from public feeds, answered for training the net and not by
// any member. There, a phrase and a story are close by 0.05 on average, give or
// take 0.106. Showing stories that the rules match or that are close by 0.575
// found 13% more stories than the rules alone, and 88% of what it showed
// first was on the subject instead of 76%.
const (
	nearMean   = 0.05
	nearSpread = 0.106
	nearEnough = 0.575
	// rulesWorth is what the best rule match counts, next to closeness.
	rulesWorth = 2.0
	bestRule   = 9
	// aboutLeast is how close a story has to be to the words a member added to
	// an interest to say which meaning they want. Among public stories that
	// mention "architecture", "Rust" or "Mercury", most above this had the
	// meaning that was asked for, and few below did.
	aboutLeast = 0.25
	// aboutBoth is how close it has to be to the interest and those words
	// together.
	aboutBoth = 0.4
	// lookFade is how much a story loses each day. A day costs what one step
	// of a rule match is worth.
	lookFade = rulesWorth / bestRule
	// sameNews is how close two stories are when one is enough.
	sameNews = 0.85
)

func lookScore(rule int, near float64) float64 {
	return rulesWorth*float64(rule)/bestRule + (near-nearMean)/nearSpread
}

// lookInterest is an interest and where the net places it.
type lookInterest struct {
	readingInterest
	// About is a word or two the member added to say which meaning they want.
	About        string
	sense, about meaning.Sense
}

func (i lookInterest) name() string {
	if i.About != "" {
		return "“" + i.Phrase + "” (" + i.About + ")"
	}
	return "“" + i.Phrase + "”"
}

// savedInterest is an interest as the page lists it.
type savedInterest struct{ Phrase, About string }

// lookStory is a story that could be on the page. Its Entry has no ID when it
// is from a place the member doesn't follow.
type lookStory struct {
	Entry
	// From says where a front page story did well.
	From string
	// Key and SourceKey are the addresses of the story and of its source.
	// Follow is what to follow, and Site says it is a website whose feed still
	// has to be found.
	Key, SourceKey, Follow string
	Site                   bool
	rank                   float64
	sense                  meaning.Sense
	// subject is the interest it is there for, or "" for another reason.
	subject string
	// learned says the interest came from reading, next to saved ones, and
	// meant that only the net found the story.
	learned, meant bool
}

// lookView is what the pages show.
type lookView struct {
	Stories   []lookStory
	Interests []savedInterest
	// Did is the choice just made.
	Did *lookChoice
	// LeftOut says the member's choices leave stories out.
	LeftOut bool
	// Habits says what the member opens, saves and skips changed the order.
	Habits  bool
	Choices []lookChoice
	// Learned are topics from the member's reading that they could save.
	Learned []string
}

// lookOpening is the start of a story, cut between words.
func lookOpening(body string) string {
	start := truncateRunes(body, 240)
	if start == body {
		return body
	}
	if space := strings.LastIndexAny(start, " \n\t"); space > len(start)/2 {
		start = start[:space]
	}
	return strings.TrimRight(start, " \n\t,;:") + "…"
}

func lookKey(id int64, address string) string {
	if address == "" {
		return "story:" + strconv.FormatInt(id, 10)
	}
	return truncateRunes(CleanArticleURL(address), 2000)
}

// lookMatch is the interest a story suits best.
type lookMatch struct {
	interest lookInterest
	rule     interestMatch
	score    float64
}

func (m lookMatch) reason() string {
	phrase := m.interest.name()
	switch {
	case m.rule.Score == 0:
		return "Looks like it’s about " + phrase
	case m.rule.Via != "" && m.interest.Learned:
		return "Mentions " + m.rule.via(phrase) + " like stories you opened or saved"
	case m.rule.Via != "" && m.rule.Field == "publisher topics":
		return "Its topics include " + strings.TrimSuffix(m.rule.via(phrase), ",")
	case m.rule.Via != "":
		return "Mentions " + m.rule.via(phrase) + " in " + lookField(m.rule.Field)
	case m.interest.Learned:
		return "Mentions " + phrase + ", like stories you opened or saved"
	case m.rule.Field == "publisher topics":
		return "Its topics include " + phrase
	case m.rule.Near:
		return "Mentions " + phrase + " in other words in " + lookField(m.rule.Field)
	}
	return "Mentions " + phrase + " in " + lookField(m.rule.Field)
}

func lookField(field string) string {
	if field == "headline" {
		return "the headline"
	}
	return "the text"
}

// suits finds the interest a story suits best, if it suits any. An interest
// Tidings learned from reading is a word and not something the member asked for,
// so it needs that very word, in a source they follow.
func suits(interests []lookInterest, fields []topicField, sense meaning.Sense, followed bool) (lookMatch, bool) {
	var best lookMatch
	found := false
	for _, i := range interests {
		if i.Learned && !followed {
			continue
		}
		near := i.sense.Near(sense)
		rule := bestTopicMatch([]readingInterest{i.readingInterest}, fields)
		if i.About != "" {
			if i.about.Near(sense) < aboutLeast || near < aboutBoth {
				continue
			}
			// A word in passing says nothing about which meaning it has.
			if field := rule.Field; near < nearEnough && field != "headline" && field != "publisher topics" {
				continue
			}
		}
		if rule.Score == 0 && (i.Learned || near < nearEnough) {
			continue
		}
		if score := lookScore(rule.Score, near); !found || score > best.score {
			best, found = lookMatch{i, rule, score}, true
		}
	}
	return best, found
}

// interestMeanings are the words members added to say what an interest means.
func (s *Store) interestMeanings(ctx context.Context, uid int64) ([]savedInterest, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT phrase,about FROM saved_interests WHERE user_id=? ORDER BY phrase COLLATE NOCASE, phrase", uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []savedInterest
	for rows.Next() {
		var i savedInterest
		if err := rows.Scan(&i.Phrase, &i.About); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// lookReader is what the page needs to know about a member.
type lookReader struct {
	saved     []savedInterest
	interests []lookInterest
	net       *meaning.Net
}

func (a *App) lookReader(ctx context.Context, uid int64, now time.Time) (lookReader, error) {
	var r lookReader
	var err error
	if r.net, err = meaning.Default(); err != nil {
		return r, err
	}
	if r.saved, err = a.Store.interestMeanings(ctx, uid); err != nil {
		return r, err
	}
	phrases := make([]string, len(r.saved))
	about := map[string]string{}
	for i, saved := range r.saved {
		phrases[i], about[saved.Phrase] = saved.Phrase, saved.About
	}
	topics, err := a.Store.interestProfile(ctx, uid, now, phrases)
	if err != nil {
		return r, err
	}
	for _, topic := range topics {
		i := lookInterest{readingInterest: topic}
		if !topic.Learned {
			i.About = about[topic.Phrase]
		}
		i.sense = r.net.Sense(strings.TrimSpace(i.Phrase+" "+i.About), "")
		i.about = r.net.Sense(i.About, "")
		r.interests = append(r.interests, i)
	}
	return r, nil
}

// lookFollowed finds unread stories from followed sources that suit the
// member's interests. Mutes, skips and other copies of a story work as on the
// other shelves.
func (a *App) lookFollowed(ctx context.Context, uid int64, r lookReader, now time.Time) ([]lookStory, error) {
	if len(r.interests) == 0 {
		return nil, nil
	}
	where, filterArgs := entryWhere(uid, Filter{View: interestView})
	group := storyGroupFor(strconv.FormatInt(uid, 10))
	text := strconv.Itoa(storyTextLimit)
	args := append([]any{uid, uid, uid, now.Add(-24 * time.Hour).Unix(), uid, uid, uid, now.AddDate(0, 0, -recommendationDays).Unix(), now.Unix()}, filterArgs...)
	rows, err := a.Store.DB.QueryContext(ctx, `WITH excluded AS (
  SELECT e.url, `+group+` AS anchor_id FROM states st JOIN entries e ON e.id=st.entry_id
  LEFT JOIN story_variants v ON v.entry_id=e.id WHERE st.user_id=? AND st.skipped=1 AND `+visible+`
)
SELECT e.id,e.feed_id,e.published,e.url,e.title,e.image_url,f.title,f.url,`+group+`,`+topicsFor(uid)+`,
       substr(e.body,1,`+text+`),coalesce(substr(c.body,1,`+text+`),''),coalesce(visit.opened>=?,0)
FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
LEFT JOIN story_variants v ON v.entry_id=e.id
LEFT JOIN article_copies c ON c.entry_id=e.id AND c.user_id=?
LEFT JOIN story_visits visit ON visit.entry_id=e.id AND visit.user_id=?
WHERE e.published BETWEEN ? AND ? AND coalesce(st.saved,0)=0 AND `+where+`
  AND e.url NOT IN (SELECT url FROM excluded) AND `+group+` NOT IN (SELECT anchor_id FROM excluded)
ORDER BY e.published DESC,e.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	best := map[int64]int{}
	var out []lookStory
	for rows.Next() {
		var s lookStory
		var anchor int64
		var topics, article string
		var opened bool
		if err := rows.Scan(&s.ID, &s.FeedID, &s.Published, &s.URL, &s.Title, &s.ImageURL, &s.Source, &s.SourceKey, &anchor, &topics, &s.Body, &article, &opened); err != nil {
			return nil, err
		}
		s.sense = a.senses.of(r.net, s.Title, s.Body)
		match, ok := suits(r.interests, storyFields(s.Title, decodeTopics(topics), s.Body, article), s.sense, true)
		if !ok {
			continue
		}
		s.found(match, now)
		if opened {
			s.rank -= 2 * lookFade
		}
		s.Key, s.Body = lookKey(s.ID, s.URL), lookOpening(s.Body)
		at, seen := best[anchor]
		if !seen {
			best[anchor] = len(out)
			out = append(out, s)
			continue
		}
		// Copies of one story stay together under the one that suits best.
		if s.rank > out[at].rank {
			s, out[at] = out[at], s
			out[at].OtherVersions, s.OtherVersions = s.OtherVersions, nil
		}
		out[at].OtherVersions = append(out[at].OtherVersions, StoryVersion{ID: s.ID, Title: s.Title, Source: s.Source})
	}
	return out, rows.Err()
}

func (s *lookStory) found(m lookMatch, now time.Time) {
	s.subject, s.learned, s.meant, s.RecommendationReason = m.interest.Words, m.interest.Learned, m.rule.Score == 0, m.reason()
	s.rank = m.score - lookFade*now.Sub(time.Unix(s.Published, 0)).Hours()/24
}

// lookElsewhere finds stories from places a member doesn't follow: directory
// sources, what several of their sources link to, and front pages if the owner
// turned those on. All of them are on this server already.
func (a *App) lookElsewhere(ctx context.Context, uid int64, r lookReader, now time.Time) ([]lookStory, error) {
	feeds, err := a.Store.followedAddresses(ctx, uid)
	if err != nil {
		return nil, err
	}
	followed, sites := map[string]bool{}, map[string]bool{}
	for _, address := range feeds {
		followed[address], sites[citedSite(address)] = true, true
	}
	has, err := a.Store.storyAddresses(ctx, uid, now)
	if err != nil {
		return nil, err
	}
	muted, err := a.Store.lookMutes(ctx, uid)
	if err != nil {
		return nil, err
	}
	listed, err := a.lookDirectory(ctx, uid, r, followed, now)
	if err != nil {
		return nil, err
	}
	cited, err := a.lookCited(ctx, uid, r, now)
	if err != nil {
		return nil, err
	}
	front, err := a.lookFront(ctx, r, now)
	if err != nil {
		return nil, err
	}
	at := map[string]int{}
	var out []lookStory
	for _, s := range slices.Concat(cited, listed, front) {
		if has[CleanArticleURL(s.URL)] || s.Site && sites[citedSite(s.URL)] || muted(s) {
			continue
		}
		s.Key = lookKey(0, s.URL)
		i, seen := at[s.Key]
		switch {
		case !seen:
			at[s.Key] = len(out)
			out = append(out, s)
		case s.rank > out[i].rank:
			out[i] = s
		}
	}
	return out, nil
}

// followedAddresses are the feeds whose stories a member gets.
func (s *Store) followedAddresses(ctx context.Context, uid int64) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT url FROM feeds WHERE id IN ("+followedFeeds+")", uid, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var address string
		if err := rows.Scan(&address); err != nil {
			return nil, err
		}
		out = append(out, address)
	}
	return out, rows.Err()
}

// lookMutes says whether a member muted a story from elsewhere: by a topic, by
// what gives one away, or by a word they muted everywhere.
func (s *Store) lookMutes(ctx context.Context, uid int64) (func(lookStory) bool, error) {
	mutes, err := s.topicMutes(ctx, uid)
	if err != nil {
		return nil, err
	}
	var rules string
	if err := s.DB.QueryRowContext(ctx, "SELECT json_group_array(json_array(words,in_summary)) FROM muted_keywords WHERE user_id=? AND everywhere=1", uid).Scan(&rules); err != nil {
		return nil, err
	}
	return func(s lookStory) bool {
		return keywordsMute(s.Title, s.Body, rules) || mutes.hide(s.Title, s.Body, s.URL)
	}, nil
}

// lookDirectory finds recent stories from directory sources, by interest or
// because the source is close to what the member reads.
func (a *App) lookDirectory(ctx context.Context, uid int64, r lookReader, followed map[string]bool, now time.Time) ([]lookStory, error) {
	enabled, err := a.Store.CatalogCategories(ctx)
	if err != nil {
		return nil, err
	}
	set, err := a.profiles(ctx)
	if err != nil {
		return nil, err
	}
	elsewhere, err := a.Store.followedElsewhere(ctx, uid, set.profiles, now)
	if err != nil {
		return nil, err
	}
	taste, err := a.Store.readingTaste(ctx, uid, now)
	if err != nil {
		return nil, err
	}
	mine, err := a.readerSources(ctx, uid, set.places, now)
	if err != nil {
		return nil, err
	}
	fits := set.places.fits(mine, taste)
	languages := map[string]bool{"English": true}
	for _, item := range a.Catalog {
		if followed[item.URL] {
			languages[item.Language] = true
		}
	}
	sources := map[string]Suggestion{}
	var close []string
	for _, item := range a.Catalog {
		if !enabled[item.Category] || followed[item.URL] || elsewhere[item.URL] || !languages[item.Language] {
			continue
		}
		if _, seen := sources[item.URL]; seen {
			continue
		}
		sources[item.URL] = item
		// A source has to stand out from the rest by one usual difference.
		if fit := fits[item.URL]; fit.score >= 1 && len(fit.names) > 0 && item.Category != localNewsCategory {
			close = append(close, item.URL)
		}
	}
	slices.SortFunc(close, func(x, y string) int { return cmp.Or(cmp.Compare(fits[y].score, fits[x].score), strings.Compare(x, y)) })
	close = close[:min(lookSources, len(close))]
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT url,link,title,body,published FROM catalog_profile_stories
 WHERE link<>'' AND published BETWEEN ? AND ? ORDER BY published DESC,url,key`, now.AddDate(0, 0, -lookNewDays).Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []lookStory
	for rows.Next() {
		var s lookStory
		if err := rows.Scan(&s.SourceKey, &s.URL, &s.Title, &s.Body, &s.Published); err != nil {
			return nil, err
		}
		item, ok := sources[s.SourceKey]
		if !ok {
			continue
		}
		s.Source, s.Category, s.Follow = item.Title, item.Category, s.SourceKey
		s.sense = a.senses.of(r.net, s.Title, s.Body)
		if match, ok := suits(r.interests, storyFields(s.Title, nil, s.Body, ""), s.sense, false); ok {
			s.found(match, now)
		} else if i := slices.Index(close, s.SourceKey); i >= 0 {
			// Only its newest story, which comes first.
			close[i] = ""
			fit := fits[s.SourceKey]
			s.RecommendationReason = "From a source close to " + listWords(fit.names)
			s.rank = 1 + min(3, fit.score) - lookFade*now.Sub(time.Unix(s.Published, 0)).Hours()/24
		} else {
			continue
		}
		s.Body = lookOpening(s.Body)
		out = append(out, s)
	}
	return out, rows.Err()
}

// lookCited finds stories that two or more of the member's sources linked to in
// the last week.
func (a *App) lookCited(ctx context.Context, uid int64, r lookReader, now time.Time) ([]lookStory, error) {
	v := radarView{}
	if err := a.Store.linkRadar(ctx, uid, now, 7, &v); err != nil {
		return nil, err
	}
	var out []lookStory
	for _, c := range v.Results {
		site := citedSite(c.URL)
		u, err := url.Parse(c.URL)
		// Some links are to a front page, or say only "this post".
		if c.Publishers < 2 || err != nil || strings.Trim(u.Path, "/") == "" || !worthFollowing(site) || len(strings.Fields(c.Title)) < 3 {
			continue
		}
		s := siteStory(c.URL, site, c.Title)
		s.Published = c.Sources[0].Published
		names := make([]string, 0, 3)
		for _, m := range c.Sources[:min(3, len(c.Sources))] {
			names = append(names, m.Publisher)
		}
		s.sense = a.senses.of(r.net, s.Title, "")
		s.RecommendationReason = strconv.Itoa(c.Publishers) + " of your sources link to it: " + listWords(names)
		if c.Publishers > len(names) {
			s.RecommendationReason = strconv.Itoa(c.Publishers) + " of your sources link to it, such as " + listWords(names)
		}
		s.rank = 3 + min(2, float64(c.Publishers-2)/2) - lookFade*now.Sub(time.Unix(s.Published, 0)).Hours()/24
		if match, ok := suits(r.interests, storyFields(s.Title, nil, "", ""), s.sense, false); ok {
			s.subject, s.rank = match.interest.Words, s.rank+match.score
			s.RecommendationReason += ". " + match.reason()
		}
		out = append(out, s)
	}
	return out, nil
}

func siteStory(address, site, title string) lookStory {
	s := lookStory{SourceKey: "https://" + site, Follow: "https://" + site, Site: true}
	s.URL, s.Title, s.Source = address, title, site
	return s
}

// lookFront finds front page stories about the member's interests, if the
// owner turned front pages on.
func (a *App) lookFront(ctx context.Context, r lookReader, now time.Time) ([]lookStory, error) {
	on, err := a.Store.FrontPagesEnabled(ctx)
	if err != nil || !on || len(r.interests) == 0 {
		return nil, err
	}
	var out []lookStory
	for back := range lookFrontDays {
		day := now.UTC().AddDate(0, 0, -back)
		stories, err := a.Store.frontStories(ctx, day.Format("2006-01-02"))
		if err != nil {
			return nil, err
		}
		for _, f := range stories {
			site := citedSite(f.URL)
			if !worthFollowing(site) {
				continue
			}
			s := siteStory(f.URL, site, f.Title)
			s.sense = a.senses.of(r.net, s.Title, "")
			match, ok := suits(r.interests, storyFields(s.Title, nil, "", ""), s.sense, false)
			if !ok {
				continue
			}
			s.Published, s.From = min(now.Unix(), day.Truncate(24*time.Hour).Unix()), f.SourceName()
			s.found(match, now)
			out = append(out, s)
		}
	}
	return out, nil
}

// chooseStories picks a short, varied list. It can be shorter than its limit,
// or empty.
func chooseStories(stories []lookStory) []lookStory {
	stories = slices.Clone(stories)
	slices.SortStableFunc(stories, func(a, b lookStory) int {
		return cmp.Or(cmp.Compare(b.rank, a.rank), cmp.Compare(b.Published, a.Published), strings.Compare(a.Key, b.Key))
	})
	subjects, saved := map[string]bool{}, false
	for _, s := range stories {
		subjects[s.subject] = true
		saved = saved || s.subject != "" && !s.learned
	}
	delete(subjects, "")
	var out []lookStory
	taken := make([]bool, len(stories))
	count := map[string]int{}
	// pick adds the best stories left, until each interest has turns of them.
	pick := func(known, turns int, meant bool) {
		for i, s := range stories {
			if len(out) == lookLimit || meant && count["meant"] >= lookMeant {
				return
			}
			where, limit := "known", known
			if s.ID == 0 {
				where, limit = "new", lookNew
			}
			why, most := "about "+s.subject, turns
			if s.subject == "" {
				why, most = "aside", min(turns, lookAside)
			}
			if meant && !s.meant || s.learned && saved && count["learned"] >= lookLearned {
				continue
			}
			if taken[i] || count[where] >= limit || count[why] >= most || count["from "+s.SourceKey] >= lookPerSource ||
				slices.ContainsFunc(out, func(o lookStory) bool { return o.Key == s.Key || o.sense.Near(s.sense) >= sameNews }) {
				continue
			}
			taken[i] = true
			count[where]++
			count[why]++
			count["from "+s.SourceKey]++
			if s.learned {
				count["learned"]++
			}
			if s.meant {
				count["meant"]++
			}
			out = append(out, s)
		}
	}
	pick(lookKnown, 1, true)
	// Each interest gets one story before any gets a second.
	for turn := range lookPerInterest {
		pick(lookKnown, turn+1, false)
	}
	pick(lookLimit, lookPerInterest, false)
	if len(subjects) < lookLimit/lookPerInterest {
		pick(lookKnown, lookLimit, false)
		pick(lookLimit, lookLimit, false)
	}
	slices.SortStableFunc(out, func(a, b lookStory) int { return cmp.Compare(b.rank, a.rank) })
	return out
}

// lookStories makes a member's page. did is a choice they just made, or 0.
func (a *App) lookStories(ctx context.Context, uid int64, now time.Time, did int64) (lookView, error) {
	return a.lookWithout(ctx, uid, now, did, nil)
}

// lookWithout is lookStories without the stories whose key leave names.
func (a *App) lookWithout(ctx context.Context, uid int64, now time.Time, did int64, leave func(string) bool) (lookView, error) {
	var v lookView
	r, err := a.lookReader(ctx, uid, now)
	if err != nil {
		return v, err
	}
	v.Interests = r.saved
	for _, i := range r.interests {
		if i.Learned && i.Penalty == 0 && len(v.Learned) < 6 {
			v.Learned = append(v.Learned, i.Phrase)
		}
	}
	choices, err := a.Store.lookChoices(ctx, uid)
	if err != nil {
		return v, err
	}
	for i, c := range choices {
		if c.Kind == lessLike {
			choices[i].sense = a.senses.of(r.net, c.Title, c.Opening)
		}
	}
	var other []lookStory
	var otherErr error
	var wait sync.WaitGroup
	wait.Go(func() { other, otherErr = a.lookElsewhere(ctx, uid, r, now) })
	known, err := a.lookFollowed(ctx, uid, r, now)
	wait.Wait()
	if err := errors.Join(err, otherErr); err != nil {
		return v, err
	}
	all := applyLookChoices(append(known, other...), choices)
	v.LeftOut = len(choices) > 0
	habits, err := a.Store.lookHabits(ctx, uid, now)
	if err != nil {
		return v, err
	}
	for i := range all {
		all[i].rank += habits[all[i].SourceKey]
	}
	v.Habits = len(habits) > 0
	for i := range choices {
		if choices[i].ID == did && did != 0 {
			v.Did = &choices[i]
		}
	}
	v.Stories = chooseStories(slices.DeleteFunc(all, func(s lookStory) bool { return leave != nil && leave(s.Key) }))
	return v, nil
}

// lookPage serves GET /worth-a-look.
func (a *App) lookPage(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	var did int64
	if err == nil && q.Has("did") {
		did, err = strconv.ParseInt(q.Get("did"), 10, 64)
	}
	if err != nil || len(q["did"]) > 1 {
		a.bad(w, r, "That address is not right.")
		return
	}
	ctx, u := r.Context(), current(r).User
	p := page{Title: "Worth a look", Kind: "look", Notice: notice(r)}
	if p.Look, err = a.lookStories(ctx, u.ID, time.Now(), did); err != nil {
		a.fail(w, r, err)
		return
	}
	p.LearnedTopics = p.Look.Learned
	if p.MutedTopics, err = a.Store.mutedTopicList(ctx, u.ID); err == nil {
		p.Groups, err = a.Store.Groups(ctx, u)
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.InterestSearchEnabled = a.interestSearch.Load() != nil
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, p, http.StatusOK)
}

// setInterestMeaning serves POST /interests/about. It says which meaning of an
// interest the member wants, or takes that back.
func (a *App) setInterestMeaning(w http.ResponseWriter, r *http.Request) {
	phrase, err := readInterest(r.PostForm["interest"])
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	about := ""
	if values := r.PostForm["about"]; len(values) != 1 {
		a.bad(w, r, "Say what you mean by it once.")
		return
	} else if strings.TrimSpace(values[0]) != "" {
		if about, err = readInterest(values); err != nil || len([]rune(about)) > maxAbout || interestWords(about) == "" {
			a.bad(w, r, "Use a few words of up to 60 characters, such as “buildings”.")
			return
		}
	}
	result, err := a.Store.DB.ExecContext(r.Context(), "UPDATE saved_interests SET about=? WHERE user_id=? AND phrase=?", about, current(r).User.ID, phrase)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		a.problem(w, r, http.StatusNotFound, "", err)
		return
	}
	http.Redirect(w, r, lookPath+"?notice=interest-meaning#saved-interests", http.StatusSeeOther)
}
