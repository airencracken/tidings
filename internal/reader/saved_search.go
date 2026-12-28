// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Saved search finds a member's saved stories by their title, the text they
// saved, and their highlights and notes. The saved_search FTS5 index holds
// one item per saved story and one per highlight, kept in step by schema 23's
// triggers; excerpts are cut from the original text here.
const (
	savedSearchOnPage   = 20
	savedSearchMaxWords = 12
	savedSearchMaxQuery = 200
	savedSearchMaxWord  = 40
	savedSearchExcerpt  = 70
	savedSearchMaxPage  = 500
)

// savedSearchTerms splits a member's search into the words FTS5 matches:
// letters, digits and marks, folded to lower case without diacritics, so
// FTS5 syntax in the query is never interpreted.
func savedSearchTerms(raw string) []string {
	if !utf8.ValidString(raw) {
		raw = strings.ToValidUTF8(raw, " ")
	}
	if utf8.RuneCountInString(raw) > savedSearchMaxQuery {
		raw = string([]rune(raw)[:savedSearchMaxQuery])
	}
	var terms []string
	seen := map[string]bool{}
	for _, word := range strings.FieldsFunc(foldSearch(raw), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if utf8.RuneCountInString(word) > savedSearchMaxWord {
			word = string([]rune(word)[:savedSearchMaxWord])
		}
		if seen[word] {
			continue
		}
		seen[word] = true
		terms = append(terms, word)
		if len(terms) == savedSearchMaxWords {
			break
		}
	}
	return terms
}

// savedSearchMatch builds an FTS5 query matching any of the words, each as a
// quoted prefix in any column. searchSaved then keeps the stories where every
// word appears in one of their items: the title, the saved text, or a
// highlight or its note.
func savedSearchMatch(terms []string) string {
	parts := make([]string, len(terms))
	for i, term := range terms {
		parts[i] = `"` + term + `"*`
	}
	return strings.Join(parts, " OR ")
}

// foldSearch lowercases text and drops combining marks after decomposing it,
// in step with FTS5's unicode61 tokenizer with remove_diacritics 2.
func foldSearch(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range norm.NFD.String(text) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// excerptPart is a run of an excerpt, marked when it is a matched word.
type excerptPart struct {
	Text string
	Hit  bool
}

// savedMatchPart is one place a saved story matched.
type savedMatchPart struct {
	Kind    string
	Excerpt []excerptPart
}

// savedSearchResult is one saved story that matched a search.
type savedSearchResult struct {
	EntryID   int64
	Title     []excerptPart
	Source    string
	Published int64
	Saved     bool
	Matches   []savedMatchPart
}

type searchWord struct {
	start, end int // byte offsets in the original text
	hit        bool
}

// markWords splits text into words and reports for each whether it starts
// with one of the terms after folding.
func markWords(text string, terms []string) []searchWord {
	var words []searchWord
	start := -1
	flush := func(end int) {
		if start < 0 {
			return
		}
		folded := foldSearch(text[start:end])
		hit := false
		for _, term := range terms {
			if strings.HasPrefix(folded, term) {
				hit = true
				break
			}
		}
		words = append(words, searchWord{start, end, hit})
		start = -1
	}
	for i, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Mn, r) {
			if start < 0 {
				start = i
			}
			continue
		}
		flush(i)
	}
	flush(len(text))
	return words
}

// excerpt cuts a short passage around the first matched word, at most about
// savedSearchExcerpt runes either side, with every matched word marked. It
// returns nil when no word matches. whole keeps the full text, for titles.
func excerpt(text string, terms []string, whole bool) []excerptPart {
	text = strings.Join(strings.Fields(text), " ")
	words := markWords(text, terms)
	first := -1
	for i, w := range words {
		if w.hit {
			first = i
			break
		}
	}
	if first < 0 {
		return nil
	}
	from, to := 0, len(text)
	if !whole {
		from = words[first].start
		for i := first - 1; i >= 0 && utf8.RuneCountInString(text[words[i].start:words[first].start]) <= savedSearchExcerpt; i-- {
			from = words[i].start
		}
		to = words[first].end
		for i := first + 1; i < len(words) && utf8.RuneCountInString(text[words[first].end:words[i].end]) <= savedSearchExcerpt; i++ {
			to = words[i].end
		}
	}
	var parts []excerptPart
	add := func(s string, hit bool) {
		if s == "" {
			return
		}
		if n := len(parts); n > 0 && parts[n-1].Hit == hit {
			parts[n-1].Text += s
			return
		}
		parts = append(parts, excerptPart{s, hit})
	}
	if from > 0 {
		add("… ", false)
	}
	at := from
	for _, w := range words {
		if !w.hit || w.start < from || w.end > to {
			continue
		}
		add(text[at:w.start], false)
		add(text[w.start:w.end], true)
		at = w.end
	}
	add(text[at:to], false)
	if to < len(text) {
		add(" …", false)
	}
	return parts
}

var errSavedSearchPage = errors.New("invalid page")

// searchSaved finds a page of the member's saved stories, and stories they
// have highlighted, matching every word of the query, best matches first.
func (s *Store) searchSaved(ctx context.Context, uid int64, query string, page int) ([]savedSearchResult, bool, error) {
	if page < 0 || page > savedSearchMaxPage {
		return nil, false, errSavedSearchPage
	}
	terms := savedSearchTerms(query)
	if len(terms) == 0 {
		return nil, false, nil
	}
	args := []any{savedSearchMatch(terms), uid, uid}
	var every strings.Builder
	if len(terms) > 1 {
		for _, term := range terms {
			every.WriteString(` AND b.entry_id IN (SELECT i.entry_id FROM saved_search JOIN saved_search_items i ON i.id=saved_search.rowid WHERE saved_search MATCH ? AND i.user_id=?)`)
			args = append(args, savedSearchMatch([]string{term}), uid)
		}
	}
	args = append(args, savedSearchOnPage+1, page*savedSearchOnPage)
	rows, err := s.DB.QueryContext(ctx, `WITH hits AS MATERIALIZED (
 SELECT i.entry_id,bm25(saved_search,4.0,1.0,2.0,2.0) AS score
 FROM saved_search JOIN saved_search_items i ON i.id=saved_search.rowid
 WHERE saved_search MATCH ? AND i.user_id=?),
best AS (SELECT entry_id,sum(score) AS score FROM hits GROUP BY entry_id)
SELECT b.entry_id,e.title,`+storySource+`,e.published,
 coalesce((SELECT saved FROM states WHERE user_id=? AND entry_id=b.entry_id),0)
FROM best b JOIN entries e ON e.id=b.entry_id JOIN feeds f ON f.id=e.feed_id
WHERE 1`+every.String()+`
ORDER BY b.score,e.published DESC,b.entry_id DESC
LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, false, err
	}
	var results []savedSearchResult
	var titles []string
	for rows.Next() {
		var r savedSearchResult
		var title string
		if err := rows.Scan(&r.EntryID, &title, &r.Source, &r.Published, &r.Saved); err != nil {
			return nil, false, errors.Join(err, rows.Close())
		}
		results = append(results, r)
		titles = append(titles, title)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, false, err
	}
	more := len(results) > savedSearchOnPage
	if more {
		results, titles = results[:savedSearchOnPage], titles[:savedSearchOnPage]
	}
	for i := range results {
		r := &results[i]
		r.Title = excerpt(titles[i], terms, true)
		if r.Title != nil {
			r.Matches = append(r.Matches, savedMatchPart{Kind: "Title"})
		} else {
			r.Title = []excerptPart{{Text: titles[i]}}
		}
		if r.Saved {
			var body string
			if err := s.DB.QueryRowContext(ctx, `SELECT coalesce((SELECT body FROM article_copies WHERE user_id=? AND entry_id=e.id),e.body) FROM entries e WHERE e.id=?`, uid, r.EntryID).Scan(&body); err != nil {
				return nil, false, err
			}
			if part := excerpt(body, terms, false); part != nil {
				r.Matches = append(r.Matches, savedMatchPart{Kind: "Story text", Excerpt: part})
			}
		}
		hl, err := s.DB.QueryContext(ctx, `SELECT quote,note FROM highlights WHERE user_id=? AND entry_id=? ORDER BY id LIMIT 200`, uid, r.EntryID)
		if err != nil {
			return nil, false, err
		}
		var quoteHit, noteHit bool
		for hl.Next() {
			var quote, note string
			if err := hl.Scan(&quote, &note); err != nil {
				return nil, false, errors.Join(err, hl.Close())
			}
			if part := excerpt(quote, terms, false); part != nil && !quoteHit {
				quoteHit = true
				r.Matches = append(r.Matches, savedMatchPart{Kind: "Highlight", Excerpt: part})
			}
			if part := excerpt(note, terms, false); part != nil && !noteHit {
				noteHit = true
				r.Matches = append(r.Matches, savedMatchPart{Kind: "Note", Excerpt: part})
			}
		}
		if err := errors.Join(hl.Err(), hl.Close()); err != nil {
			return nil, false, err
		}
	}
	return results, more, nil
}

// savedSearchPage shows a page of the member's saved search in place of the
// Saved page's story list.
func (a *App) savedSearchPage(w http.ResponseWriter, r *http.Request, p page) {
	f := p.Filter
	if f.Page > savedSearchMaxPage {
		a.bad(w, r, errSavedSearchPage.Error())
		return
	}
	var err error
	p.Title = "Search saved stories"
	p.SavedResults, p.More, err = a.Store.searchSaved(r.Context(), current(r).User.ID, f.Query, f.Page)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	query := url.Values{"view": {"saved"}, "q": {f.Query}}
	query.Set("page", strconv.Itoa(f.Page+1))
	p.Next = "/?" + query.Encode()
	query.Set("page", strconv.Itoa(f.Page-1))
	p.Previous = "/?" + query.Encode()
	p.ReturnTo = (&url.URL{Path: "/", RawQuery: url.Values{"view": {"saved"}, "q": {f.Query}, "page": {strconv.Itoa(f.Page)}}.Encode()}).String()
	a.render(w, r, p, 200)
}
