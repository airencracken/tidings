// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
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
}
type finding struct {
	Suggestion
	Reason, Host      string
	Headlines         []Entry
	Failed, Following bool
	score             int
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
	results := rankDirectory(a.Catalog, enabled, followed, v, topics)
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
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT e.title,`+entryTopics+` FROM entries e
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

func rankDirectory(catalog []Suggestion, enabled, followed map[string]bool, v finderView, topics []readingInterest) []finding {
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
		why, score := "", 0
		if len(topics) > 0 {
			match := bestTopicMatch(topics, storyFields(item.Title, nil, item.Description+" "+item.Area+" "+item.Country, item.Category))
			if match.Score > 0 {
				score = match.Score
				why = "Matches “" + match.Interest.Phrase + "”"
				if match.Interest.Learned {
					why = "From your reading about “" + match.Interest.Phrase + "”"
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
			score, why = 1, set+" collection"
		}
		if score == 0 {
			continue
		}
		u, _ := url.Parse(item.URL)
		matches = append(matches, finding{Suggestion: item, Host: u.Hostname(), Reason: why, score: score})
	}
	slices.SortStableFunc(matches, func(a, b finding) int { return cmp.Compare(b.score, a.score) })
	// On the landing page show different subjects before second choices.
	if v.Query == "" && v.Like == 0 {
		first, rest := []finding{}, []finding{}
		seen := map[string]bool{}
		for _, m := range matches {
			if seen[m.Reason] {
				rest = append(rest, m)
			} else {
				first = append(first, m)
				seen[m.Reason] = true
			}
		}
		matches = append(first, rest...)
	}
	return matches
}
