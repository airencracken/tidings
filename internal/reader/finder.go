// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const compareLimit = 6

type finderView struct {
	Previous, Next                 string
	Total                          int
	Query, Language, Similar       string
	Like                           int64
	Suggestions                    []finding
	Topics                         []string
	Comparing, Websites, CanFollow bool
	// Landing is the first page with no search: it also shows the sites
	// the reader's sources cite and the collections.
	Landing bool
	Cited   []*citation
	// Recurring are sites that keep reaching a front page; there may be
	// more on their own page.
	Recurring     []siteSuggestion
	MoreRecurring bool
	FrontPagesOn  bool
	Favorites     []favoriteSite
	Collections   []string
}

// citedOnLanding is how many cited sites the landing page shows; the Link
// radar lists the rest.
const citedOnLanding = 4

// favoritesOnLanding is how many of the reader's sources the landing page
// offers to ask for the sites they read.
const favoritesOnLanding = 4

type finding struct {
	Suggestion
	Reason, Host      string
	Headlines         []Entry
	Failed, Following bool
	// Rate is how often the source posts, from headlines fetched just now.
	Rate string
	// Profile is what the source's recent stories were about when the
	// catalog was last profiled; empty when it has not been.
	Profile TopicProfile
	score   int
	// subject is the main thing the source matched, so the landing page
	// can show different subjects before second choices.
	subject string
}

// directoryRanking is what ranks the directory for one request: the
// catalog's story profiles and, for "more like this", the source's own
// recent stories as subject words.
type directoryRanking struct {
	profiles map[string]TopicProfile
	space    profileSpace
	like     termVector
	taste    readingTaste
	// fits is how well each directory source suits the reader.
	fits map[string]sourceFit
}

// Search the built-in directory without sending the reader's words or
// reading history anywhere. Only an explicit preview contacts publishers.
func (a *App) findSources(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["q"]) > 1 || len(q["language"]) > 1 || len(q["like"]) > 1 || len(q["page"]) > 1 || q.Has("scope") {
		a.bad(w, r, "Choose a single topic, source or language.")
		return
	}
	v := finderView{Language: "English"}
	number := 1
	if q.Has("page") {
		number, err = strconv.Atoi(q.Get("page"))
		if err != nil || number < 1 || number > 100 || strconv.Itoa(number) != q.Get("page") {
			a.bad(w, r, "Choose a valid results page.")
			return
		}
	}
	if q.Has("language") {
		v.Language = q.Get("language")
	}
	if strings.TrimSpace(q.Get("q")) != "" {
		v.Query, err = readInterest(q["q"])
		if err != nil {
			a.bad(w, r, err.Error())
			return
		}
	}
	ctx, uid := r.Context(), current(r).User.ID
	enabled, err := a.Store.CatalogCategories(ctx)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	languages := catalogLanguages(a.Catalog, enabled)
	if v.Language != "" && v.Language != "English" && !slices.Contains(languages, v.Language) {
		a.bad(w, r, "Choose a language in the directory.")
		return
	}
	feeds, err := a.Store.Feeds(ctx, uid, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	followed := make(map[string]bool, len(feeds))
	for _, f := range feeds {
		followed[f.URL] = true
	}
	var topics []readingInterest
	switch {
	case q.Has("like"):
		id, err := strconv.ParseInt(q.Get("like"), 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != q.Get("like") || v.Query != "" {
			a.bad(w, r, "Choose one of your subscriptions.")
			return
		}
		idx := slices.IndexFunc(feeds, func(f Feed) bool { return f.ID == id })
		if idx < 0 {
			a.problem(w, r, http.StatusNotFound, "", nil)
			return
		}
		source := feeds[idx]
		v.Similar, v.Like = source.Title, id
		v.Topics, err = a.similarTopics(ctx, uid, source)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		topics = readingInterests(v.Topics)
	case v.Query != "":
		topics = readingInterests([]string{v.Query})
	default:
		phrases, err := a.Store.savedInterests(ctx, uid)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		topics, err = a.Store.interestProfile(ctx, uid, time.Now(), phrases)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		for _, topic := range topics {
			if topic.Penalty == 0 && len(v.Topics) < 6 {
				v.Topics = append(v.Topics, topic.Phrase)
			}
		}
		if len(topics) == 0 {
			tags := interestTags(feeds)
			topics = readingInterests(tags[:min(24, len(tags))])
		}
	}
	set, err := a.profiles(ctx)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	elsewhere, err := a.Store.followedElsewhere(ctx, uid, set.profiles, time.Now())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	maps.Copy(followed, elsewhere)
	ranking := directoryRanking{profiles: set.profiles, space: set.space}
	switch {
	case v.Like != 0:
		if ranking.like, err = a.Store.sourceVector(ctx, uid, v.Like); err != nil {
			a.fail(w, r, err)
			return
		}
	case v.Query == "":
		if ranking.taste, err = a.Store.readingTaste(ctx, uid, time.Now()); err != nil {
			a.fail(w, r, err)
			return
		}
		mine, err := a.readerSources(ctx, uid, set.places, time.Now())
		if err != nil {
			a.fail(w, r, err)
			return
		}
		ranking.fits = set.places.fits(mine, ranking.taste)
	}
	results := rankDirectory(a.Catalog, enabled, followed, v, topics, ranking)
	if v.Landing = v.Query == "" && v.Like == 0 && number == 1; v.Landing {
		cited := radarView{Sites: true}
		if err := a.Store.linkRadar(ctx, uid, time.Now(), 30, &cited); err != nil {
			a.fail(w, r, err)
			return
		}
		v.Cited = cited.Results[:min(citedOnLanding, len(cited.Results))]
		recurring, err := a.siteSuggestions(ctx, uid, time.Now())
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if v.FrontPagesOn, err = a.Store.FrontPagesEnabled(r.Context()); err != nil {
			a.fail(w, r, err)
			return
		}
		v.Recurring, v.MoreRecurring = recurring[:min(sitesOnLanding, len(recurring))], len(recurring) > sitesOnLanding
		if v.Favorites, err = a.Store.favoriteSites(ctx, uid, time.Now(), favoritesOnLanding); err != nil {
			a.fail(w, r, err)
			return
		}
		for _, set := range starters {
			v.Collections = append(v.Collections, set.Tag)
		}
	}
	const pageSize = 12
	v.Total = len(results)
	start := min((number-1)*pageSize, len(results))
	end := min(start+pageSize, len(results))
	v.Suggestions = results[start:end]
	link := func(n int) string {
		params := url.Values{"language": {v.Language}, "page": {strconv.Itoa(n)}}
		if v.Query != "" {
			params.Set("q", v.Query)
		}
		if v.Like != 0 {
			params.Set("like", strconv.FormatInt(v.Like, 10))
		}
		return "/discover?" + params.Encode() + "#find-title"
	}
	if number > 1 {
		v.Previous = link(number - 1)
	}
	if end < len(results) {
		v.Next = link(number + 1)
	}
	p := page{Title: "Discover sources", Kind: "finder", Finder: v, CatalogLanguages: languages, InterestQuery: v.Query, InterestSearchEnabled: a.interestSearch != nil}
	a.render(w, r, p, http.StatusOK)
}

// Use only this reader's subscription and the publisher's recent labels.
// Never borrow another subscriber's tags, saved text or reading history.
func (a *App) similarTopics(ctx context.Context, uid int64, source Feed) ([]string, error) {
	terms := slices.Clone(source.Tags)
	for _, item := range a.Catalog {
		if item.URL == source.URL && !slices.Contains(terms, strings.ToLower(item.Category)) {
			terms = append(terms, item.Category)
		}
	}
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT e.title,`+topicsFor(uid)+` FROM entries e
 JOIN subscriptions s ON s.feed_id=e.feed_id
 WHERE s.user_id=? AND e.feed_id=? ORDER BY e.published DESC,e.id DESC LIMIT 24`, uid, source.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var headline, labels string
		if err := rows.Scan(&headline, &labels); err != nil {
			return nil, err
		}
		for _, label := range decodeTopics(labels) {
			if !slices.Contains(commonHeadlineWords, interestWords(label)) && !slices.Contains(terms, label) && len(terms) < 24 {
				terms = append(terms, label)
			}
		}
		words := habitWords(headline)
		slices.Sort(words)
		for _, word := range slices.Compact(words) {
			if !strings.Contains(word, " ") {
				counts[word]++
			}
		}
	}
	if len(terms) == 0 {
		// For untagged feeds look for a recurring subject in the recent titles.
		for _, word := range habitWords(source.Title) {
			counts[word] += 2
		}
		var words []string
		for word, count := range counts {
			if count >= 2 {
				words = append(words, word)
			}
		}
		slices.SortFunc(words, func(a, b string) int {
			if c := cmp.Compare(counts[b], counts[a]); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
		terms = words[:min(6, len(words))]
	}
	return terms, rows.Err()
}

// likeStories is how many of a source's newest stories describe it for
// "more like this"; with fewer than likeLeast, its vocabulary is too thin
// to compare and its labels and tags decide alone.
const (
	likeStories = 60
	likeLeast   = 5
)

// sourceVector describes one of the reader's own subscriptions by the
// subject words of its newest stories.
func (s *Store) sourceVector(ctx context.Context, uid, feedID int64) (termVector, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT e.title,substr(e.body,1,?) FROM entries e
 JOIN subscriptions s ON s.feed_id=e.feed_id AND s.user_id=?
 WHERE e.feed_id=? AND e.import_owner IS NULL ORDER BY e.published DESC,e.id DESC LIMIT ?`, profileText*4, uid, feedID, likeStories)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var texts []string
	for rows.Next() {
		var title, body string
		if err := rows.Scan(&title, &body); err != nil {
			return nil, err
		}
		texts = append(texts, storyTopicText(title, body))
	}
	if len(texts) < likeLeast {
		return nil, rows.Err()
	}
	return storiesVector(texts), rows.Err()
}

// directoryFields is everything a catalog source can be matched on: its
// name and blurb, and the words and headlines of its recent stories.
func directoryFields(item Suggestion, p TopicProfile) []topicField {
	fields := storyFields(item.Title, nil, item.Description+" "+item.Area+" "+item.Country, item.Category)
	if words := p.words(); words != "" {
		fields = append(fields, topicField{name: "recent stories", text: " " + interestWords(words) + " ", weight: 3})
	}
	if len(p.Headlines) > 0 {
		fields = append(fields, topicField{name: "recent headlines", text: " " + interestWords(strings.Join(p.Headlines, " ")) + " ", weight: 2})
	}
	return fields
}

// interestsScore adds up how well a source fits each of the reader's
// interests, so one matching many of them outranks one matching a single
// interest well. The three strongest count; an interest the reader keeps
// skipping counts against. It returns the interests that matched, best
// first, for the card's reason.
func interestsScore(topics []readingInterest, fields []topicField) (int, []readingInterest) {
	type graded struct {
		grade    int
		interest readingInterest
	}
	var good []graded
	penalty := 0
	for _, topic := range topics {
		m := bestTopicMatch([]readingInterest{topic}, fields)
		if m.Score == 0 {
			continue
		}
		if topic.Penalty > 0 {
			penalty += topic.Penalty
			continue
		}
		good = append(good, graded{m.Score, topic})
	}
	slices.SortStableFunc(good, func(a, b graded) int { return cmp.Compare(b.grade, a.grade) })
	score := 0
	var matched []readingInterest
	for _, g := range good[:min(3, len(good))] {
		score += g.grade
		matched = append(matched, g.interest)
	}
	if score == 0 {
		return 0, nil
	}
	return max(1, score-penalty), matched
}

// interestsReason names up to three matched interests.
func interestsReason(matched []readingInterest) string {
	var phrases []string
	learned := false
	for _, m := range matched {
		phrases = append(phrases, "“"+m.Phrase+"”")
		learned = learned || m.Learned
	}
	if learned {
		return "From your reading about " + listWords(phrases)
	}
	return "Matches " + listWords(phrases)
}

func rankDirectory(catalog []Suggestion, enabled, followed map[string]bool, v finderView, topics []readingInterest, ranking directoryRanking) []finding {
	like := ranking.space.weigh(ranking.like)
	taste, avoid := ranking.space.weigh(ranking.taste.like), ranking.space.weigh(ranking.taste.avoid)
	var matches []finding
	query := catalogSearchText(v.Query)
	words := strings.Fields(query)
	// Collection names are useful search terms even when publishers don't
	// describe themselves with the same words.
	collections := map[string]string{}
	for _, set := range starters {
		for _, name := range set.Titles {
			collections[name] = set.Tag
		}
	}
	for _, item := range catalog {
		if !enabled[item.Category] || followed[item.URL] || v.Language != "" && v.Language != item.Language {
			continue
		}
		if item.Category == localNewsCategory && query == "" {
			continue
		}
		set := collections[item.Title]
		profile := ranking.profiles[item.URL]
		fields := directoryFields(item, profile)
		why, score, subject := "", 0, ""
		if len(topics) > 0 {
			if total, matched := interestsScore(topics, fields); total > 0 {
				score, why, subject = total, interestsReason(matched), matched[0].Phrase
			}
		}
		// On the landing page, how well the source suits the reader, out of
		// 60, less what they skip. When it says more than the matched
		// interests do, it gives the reason.
		fits, placed := ranking.fits[item.URL]
		if placed && v.Query == "" && v.Like == 0 {
			theirs := ranking.space.weigh(profile.vector())
			if fit := int(math.Round(min(60, 15*fits.score) - 30*cosine(avoid, theirs))); fit >= 3 {
				shared := ranking.space.sharedWords(taste, theirs, 3)
				switch {
				case fit <= score:
				case len(fits.names) > 0:
					why, subject = "Close to "+listWords(fits.names), fits.names[0]
				case len(shared) > 0 && ranking.taste.fromReading:
					why, subject = "Close to your reading: "+listWords(shared), shared[0]
				}
				if why != "" {
					score += fit
				}
			}
		} else if len(taste) > 0 && len(profile.Terms) > 0 && v.Query == "" && v.Like == 0 {
			// A source with no place yet is compared by words alone.
			theirs := ranking.space.weigh(profile.vector())
			if fit := int(math.Round(tasteScore(taste, avoid, theirs))); fit >= 3 {
				if shared := ranking.space.sharedWords(taste, theirs, 3); fit > score && len(shared) > 0 {
					why, subject = "Close to what you follow: "+listWords(shared), shared[0]
					if ranking.taste.fromReading {
						why = "Close to your reading: " + listWords(shared)
					}
				}
				score += fit
			}
		}
		// More like a source: how much of its vocabulary the two share
		// counts most, as a whole number out of 60.
		if len(like) > 0 && len(profile.Terms) > 0 {
			theirs := ranking.space.weigh(profile.vector())
			if similarity := cosine(like, theirs); similarity >= 0.05 {
				score += int(math.Round(similarity * 60))
				if shared := ranking.space.sharedWords(like, theirs, 3); len(shared) > 0 {
					why, subject = "Also writes about "+listWords(shared), shared[0]
				}
			}
		}
		if query != "" {
			title := catalogSearchText(item.Title)
			switch {
			case title == query:
				score, why = 20, "Publisher name"
			case strings.Contains(title, query) && matchesCatalogTerms(title, words):
				score, why = 12, "Publisher name"
			case set != "" && strings.ReplaceAll(strings.ToLower(set), " ", "") == strings.ReplaceAll(query, " ", ""):
				score, why = 10, set+" collection"
			case catalogSearchText(item.Category) == query && score < 6:
				score, why = 6, item.Category
			case score == 0 && matchesCatalogTerms(catalogSearchText(item.Title+" "+item.Description+" "+item.Category+" "+item.URL+" "+item.Country+" "+item.Area+" "+set), words):
				score, why = 1, "All search terms"
			}
		} else if set != "" && v.Like == 0 && score == 0 {
			score, why, subject = 1, set+" collection", set
		}
		if score == 0 {
			continue
		}
		u, _ := url.Parse(item.URL)
		matches = append(matches, finding{Suggestion: item, Host: u.Hostname(), Reason: why, Profile: profile, score: score, subject: subject})
	}
	slices.SortStableFunc(matches, func(a, b finding) int { return cmp.Compare(b.score, a.score) })
	if v.Query == "" && v.Like == 0 {
		matches = varied(matches)
	}
	return matches
}

// again is what each earlier suggestion for the same subject takes off the
// next one's score, so that a second subject gets its turn unless the first
// fits much better.
const again = 10

// varied reorders suggestions, best first, to mix their subjects.
func varied(matches []finding) []finding {
	var subjects []string
	waiting := map[string][]finding{}
	for _, m := range matches {
		if waiting[m.subject] == nil {
			subjects = append(subjects, m.subject)
		}
		waiting[m.subject] = append(waiting[m.subject], m)
	}
	shown := map[string]int{}
	out := make([]finding, 0, len(matches))
	for len(out) < len(matches) {
		best, most := "", math.MinInt
		for _, subject := range subjects {
			if left := waiting[subject]; len(left) > 0 && left[0].score-again*shown[subject] > most {
				best, most = subject, left[0].score-again*shown[subject]
			}
		}
		out = append(out, waiting[best][0])
		waiting[best] = waiting[best][1:]
		shown[best]++
	}
	return out
}
