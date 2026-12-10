// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func savedSearchIDs(t *testing.T, s *Store, uid int64, query string) []int64 {
	t.Helper()
	results, _, err := s.searchSaved(t.Context(), uid, query, 0)
	if err != nil {
		t.Fatal(query, err)
	}
	ids := make([]int64, len(results))
	for i, r := range results {
		ids[i] = r.EntryID
	}
	return ids
}

func savedKinds(r savedSearchResult) []string {
	var kinds []string
	for _, m := range r.Matches {
		kinds = append(kinds, m.Kind)
	}
	return kinds
}

func TestSavedSearchTermsNeutraliseQuerySyntax(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want string
	}{
		{"Garden", `"garden"*`},
		{"  café   CRÈME ", `"cafe"* OR "creme"*`},
		{`"quoted phrase"`, `"quoted"* OR "phrase"*`},
		{`title:frost OR body:*`, `"title"* OR "frost"* OR "or"* OR "body"*`},
		{`NEAR(a b, 2) NOT c ^d -e +f`, `"near"* OR "a"* OR "b"* OR "2"* OR "not"* OR "c"* OR "d"* OR "e"* OR "f"*`},
		{`frost frost FROST`, `"frost"*`},
		{`*`, ``},
		{`"" '' () {} :`, ``},
		{"\xff\xfefrost", `"frost"*`},
		{"日本語 テスト", `"日本語"* OR "テスト"*`},
	} {
		if got := savedSearchMatch(savedSearchTerms(c.raw)); got != c.want {
			t.Errorf("%q: got %s want %s", c.raw, got, c.want)
		}
	}
	many := make([]string, 30)
	for i := range many {
		many[i] = fmt.Sprintf("w%d", i)
	}
	if n := len(savedSearchTerms(strings.Join(many, " "))); n != savedSearchMaxWords {
		t.Fatal("terms not capped", n)
	}
	if terms := savedSearchTerms(strings.Repeat("x", 500)); len(terms) != 1 || len([]rune(terms[0])) != savedSearchMaxWord {
		t.Fatal("long word not trimmed", terms)
	}
	if terms := savedSearchTerms(strings.Repeat("ab ", 100) + "late"); slices.Contains(terms, "late") {
		t.Fatal("query past the length limit was searched")
	}
}

func TestExcerptMarksMatchesAroundTheFirstHit(t *testing.T) {
	text := strings.Repeat("filler words go here ", 20) + "the Café opened early and the cafes nearby followed " + strings.Repeat("more trailing text ", 20)
	parts := excerpt(text, savedSearchTerms("cafe"), false)
	var hits []string
	var joined strings.Builder
	for _, p := range parts {
		joined.WriteString(p.Text)
		if p.Hit {
			hits = append(hits, p.Text)
		}
	}
	if !slices.Equal(hits, []string{"Café", "cafes"}) {
		t.Fatalf("hits %q", hits)
	}
	got := joined.String()
	if !strings.HasPrefix(got, "… ") || !strings.HasSuffix(got, " …") || len([]rune(got)) > 2*savedSearchExcerpt+40 {
		t.Fatalf("excerpt not trimmed: %q", got)
	}
	if excerpt("nothing here", []string{"frost"}, false) != nil {
		t.Fatal("excerpt without a match")
	}
	if whole := excerpt("An early frost", []string{"frost"}, true); len(whole) != 2 || whole[0].Text != "An early " || !whole[1].Hit {
		t.Fatalf("title excerpt %+v", whole)
	}
	if excerpt("defrost", []string{"frost"}, false) != nil {
		t.Fatal("matched inside a word")
	}
	if short := excerpt("frost", []string{"frost"}, false); len(short) != 1 || short[0].Text != "frost" {
		t.Fatalf("short text got ellipses: %+v", short)
	}
}

// savedSearchFixture gives alice (2) a saved story with a highlight and a
// note, a saved story without, and an unsaved story; bob (3) follows the
// same source and saves nothing.
func savedSearchFixture(t *testing.T) (*harness, int64, int64, int64) {
	t.Helper()
	h, story := highlightFixture(t)
	if err := h.store.Subscribe(t.Context(), 3, []Feed{{URL: "https://example.org/garden-notes"}}, false); err != nil {
		t.Fatal(err)
	}
	var feed Feed
	if err := h.store.DB.QueryRow(`SELECT id,url,title FROM feeds WHERE url='https://example.org/garden-notes'`).Scan(&feed.ID, &feed.URL, &feed.Title); err != nil {
		t.Fatal(err)
	}
	applyRepeatStories(t, h.store, feed,
		Entry{Key: "bees", Title: "Keeping bees in winter", URL: "https://example.org/story/bees", Body: "Hives need shelter from the lantern-lit wind.", Published: time.Now().Unix() - 60},
		Entry{Key: "unsaved", Title: "Frost warnings for the valley", URL: "https://example.org/story/unsaved", Body: "Tomatoes and patience.", Published: time.Now().Unix() - 120})
	bees, unsaved := repeatID(t, h.store, feed, "bees"), repeatID(t, h.store, feed, "unsaved")
	if err := h.store.SetState(t.Context(), 2, bees, "saved", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.createHighlight(t.Context(), 2, story, textAnchor{Quote: "patience is the only tool"}, "Ask Grandmother about the cloches", time.Now()); err != nil {
		t.Fatal(err)
	}
	return h, story, bees, unsaved
}

func TestSavedSearchFindsTitlesTextHighlightsAndNotes(t *testing.T) {
	h, story, bees, unsaved := savedSearchFixture(t)
	for _, c := range []struct {
		query string
		want  []int64
		kinds []string
	}{
		{"frost", []int64{story}, []string{"Title", "Story text"}},
		{"tomato", []int64{story}, []string{"Story text"}},
		{"patience tool", []int64{story}, []string{"Story text", "Highlight"}},
		{"grandmother", []int64{story}, []string{"Note"}},
		{"GRANDMÖTHER cloche", []int64{story}, []string{"Note"}},
		{"bees", []int64{bees}, []string{"Title"}},
		{"lantern", []int64{bees}, []string{"Story text"}},
		{"valley", []int64{story}, []string{"Story text"}},
		{"bees frost", nil, nil},
		{"frost grandmother", []int64{story}, []string{"Title", "Story text", "Note"}},
		{"bees grandmother", nil, nil},
		{"warnings", nil, nil},
	} {
		results, more, err := h.store.searchSaved(t.Context(), 2, c.query, 0)
		if err != nil || more {
			t.Fatal(c.query, err, more)
		}
		var ids []int64
		for _, r := range results {
			ids = append(ids, r.EntryID)
		}
		if !slices.Equal(ids, c.want) {
			t.Errorf("%q found %v want %v", c.query, ids, c.want)
			continue
		}
		if len(results) == 1 && !slices.Equal(savedKinds(results[0]), c.kinds) {
			t.Errorf("%q matched %v want %v", c.query, savedKinds(results[0]), c.kinds)
		}
	}
	if slices.Contains(savedSearchIDs(t, h.store, 2, "warnings frost valley"), unsaved) {
		t.Fatal("unsaved story found")
	}
	// Bob follows the same source but has saved nothing; Alice's notes are hers.
	for _, q := range []string{"frost", "grandmother", "bees", "patience"} {
		if ids := savedSearchIDs(t, h.store, 3, q); len(ids) != 0 {
			t.Fatalf("bob found %v for %q", ids, q)
		}
	}
}

func TestSavedSearchThroughRouter(t *testing.T) {
	h, story, _, _ := savedSearchFixture(t)
	page := h.request(2, http.MethodGet, "/?view=saved", nil).Body.String()
	if !strings.Contains(page, `id="saved-search"`) || !strings.Contains(page, "Search your saved stories, highlights and notes") {
		t.Fatal("saved page has no search box")
	}
	if strings.Count(page, `type="search"`) != 1 {
		t.Fatal("saved page has more than one search box")
	}
	w := h.request(2, http.MethodGet, "/?view=saved&q=grandmother", nil)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "<mark>Grandmother</mark>") || !strings.Contains(body, `<span class="saved-match-kind">Note</span>`) || !strings.Contains(body, "Matched in note") {
		t.Fatalf("note match not shown: %d", w.Code)
	}
	if !strings.Contains(body, fmt.Sprintf(`href="/story/%d?return_to=`, story)) || !strings.Contains(body, "Back to all saved stories") {
		t.Fatal("result does not link back")
	}
	if strings.Contains(body, "Download a reading pack") || strings.Contains(body, "Mark this page read") {
		t.Fatal("story list tools shown with search results")
	}
	w = h.request(2, http.MethodGet, "/?view=saved&q="+url.QueryEscape(`<script>alert(1)</script>`), nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "<script>alert") || !strings.Contains(w.Body.String(), "Nothing you saved matches") {
		t.Fatalf("adversarial query: %d", w.Code)
	}
	if w := h.request(3, http.MethodGet, "/?view=saved&q=grandmother", nil); strings.Contains(w.Body.String(), "Grandmother") {
		t.Fatal("another member saw the note")
	}
	if w := h.request(2, http.MethodGet, fmt.Sprintf("/?view=saved&q=frost&page=%d", savedSearchMaxPage+1), nil); w.Code != http.StatusBadRequest {
		t.Fatalf("deep page: %d", w.Code)
	}
	if w := h.request(0, http.MethodGet, "/?view=saved&q=frost", nil); strings.Contains(w.Body.String(), "saved-result") {
		t.Fatal("signed-out search")
	}
}

func TestSavedSearchPagesAndRanksTitlesFirst(t *testing.T) {
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "pages", false)
	var stories []Entry
	for i := range savedSearchOnPage + 5 {
		title, body := fmt.Sprintf("Story %d", i), "Mentions orchard once."
		if i == 7 {
			title, body = "The orchard in spring", "Nothing else."
		}
		stories = append(stories, Entry{Key: fmt.Sprint(i), Title: title, URL: fmt.Sprintf("https://example.org/p/%d", i), Body: body, Published: int64(1000 + i)})
	}
	applyRepeatStories(t, h.store, feed, stories...)
	if _, err := h.store.DB.Exec(`INSERT INTO states(user_id,entry_id,saved) SELECT 2,id,1 FROM entries WHERE feed_id=?`, feed.ID); err != nil {
		t.Fatal(err)
	}
	first, more, err := h.store.searchSaved(t.Context(), 2, "orchard", 0)
	if err != nil || !more || len(first) != savedSearchOnPage {
		t.Fatal(len(first), more, err)
	}
	if first[0].EntryID != repeatID(t, h.store, feed, "7") {
		t.Fatal("title match is not first")
	}
	second, more, err := h.store.searchSaved(t.Context(), 2, "orchard", 1)
	if err != nil || more || len(second) != 5 {
		t.Fatal(len(second), more, err)
	}
	for _, r := range second {
		if slices.ContainsFunc(first, func(f savedSearchResult) bool { return f.EntryID == r.EntryID }) {
			t.Fatal("pages overlap")
		}
	}
	body := h.request(2, http.MethodGet, "/?view=saved&q=orchard", nil).Body.String()
	if !strings.Contains(body, `href="/?page=1&amp;q=orchard&amp;view=saved"`) {
		t.Fatal("no next page link")
	}
}

// TestSavedSearchFollowsChanges checks the triggers keep the index in step
// with saves, copies, story edits, highlights and deletions.
func TestSavedSearchFollowsChanges(t *testing.T) {
	h, story, bees, _ := savedSearchFixture(t)
	s := h.store
	expect := func(q string, want ...int64) {
		t.Helper()
		if got := savedSearchIDs(t, s, 2, q); !slices.Equal(got, want) {
			t.Fatalf("%q found %v want %v", q, got, want)
		}
	}
	if _, err := s.DB.Exec(`INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) VALUES(2,?,'A complete copy about apiaries','',1)`, bees); err != nil {
		t.Fatal(err)
	}
	expect("apiaries", bees)
	expect("lantern")
	if _, err := s.DB.Exec(`UPDATE article_copies SET body='Rewritten about smokers' WHERE user_id=2 AND entry_id=?`, bees); err != nil {
		t.Fatal(err)
	}
	expect("apiaries")
	expect("smokers", bees)
	if _, err := s.DB.Exec(`DELETE FROM article_copies WHERE user_id=2 AND entry_id=?`, bees); err != nil {
		t.Fatal(err)
	}
	expect("smokers")
	expect("lantern", bees)
	// Bob's copy of the same story never reaches Alice's index.
	if _, err := s.DB.Exec(`INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) VALUES(3,?,'Bob only words zeppelin','',1)`, bees); err != nil {
		t.Fatal(err)
	}
	expect("zeppelin")
	if _, err := s.DB.Exec(`UPDATE entries SET title='Bees and wax',body='Candles from wax.' WHERE id=?`, bees); err != nil {
		t.Fatal(err)
	}
	expect("candles", bees)
	expect("lantern")
	var highlight int64
	if err := s.DB.QueryRow(`SELECT id FROM highlights WHERE user_id=2 AND note<>''`).Scan(&highlight); err != nil {
		t.Fatal(err)
	}
	if err := s.updateHighlightNote(t.Context(), 2, highlight, "Ask the neighbour instead", time.Now()); err != nil {
		t.Fatal(err)
	}
	expect("grandmother")
	expect("neighbour", story)
	// Unsaving drops the story's text but keeps the highlight searchable.
	if err := s.SetState(t.Context(), 2, story, "saved", false); err != nil {
		t.Fatal(err)
	}
	expect("tomatoes")
	expect("neighbour", story)
	results, _, err := s.searchSaved(t.Context(), 2, "neighbour", 0)
	if err != nil || len(results) != 1 || results[0].Saved || !slices.Equal(savedKinds(results[0]), []string{"Note"}) {
		t.Fatal("unsaved story with a highlight", results, err)
	}
	// The story's own text no longer counts once it is unsaved.
	results, _, err = s.searchSaved(t.Context(), 2, "patience", 0)
	if err != nil || len(results) != 1 || !slices.Equal(savedKinds(results[0]), []string{"Highlight"}) {
		t.Fatal("unsaved story still matched its text", results, err)
	}
	if err := s.deleteHighlight(t.Context(), 2, highlight); err != nil {
		t.Fatal(err)
	}
	expect("neighbour")
	if err := s.SetState(t.Context(), 2, story, "saved", true); err != nil {
		t.Fatal(err)
	}
	expect("tomatoes", story)
	if _, err := s.DB.Exec(`DELETE FROM entries WHERE id=?`, bees); err != nil {
		t.Fatal(err)
	}
	expect("candles")
	if _, err := s.DB.Exec(`DELETE FROM users WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	var items int
	if err := s.DB.QueryRow(`SELECT count(*) FROM saved_search_items`).Scan(&items); err != nil || items != 0 {
		t.Fatal("items left after the member was deleted", items, err)
	}
	if hits := ftsRows(t, s, "tomatoes"); hits != 0 {
		t.Fatal("index rows left after the member was deleted", hits)
	}
}

func ftsRows(t *testing.T, s *Store, word string) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(`SELECT count(*) FROM saved_search WHERE saved_search MATCH ?`, savedSearchMatch([]string{word})).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// savedSearchOracle finds the member's matching stories by brute force over
// the same text the index holds.
func savedSearchOracle(t *testing.T, s *Store, uid int64, query string) []int64 {
	t.Helper()
	terms := savedSearchTerms(query)
	rows, err := s.DB.Query(`SELECT e.id,e.title||' '||coalesce(c.body,e.body) FROM states st JOIN entries e ON e.id=st.entry_id
 LEFT JOIN article_copies c ON c.user_id=st.user_id AND c.entry_id=e.id WHERE st.user_id=?1 AND st.saved=1
 UNION ALL SELECT h.entry_id,h.quote||' '||h.note FROM highlights h WHERE h.user_id=?1`, uid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	texts := map[int64]string{}
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			t.Fatal(err)
		}
		texts[id] += " " + text
	}
	var ids []int64
	for id, text := range texts {
		words := markWords(text, nil)
		all := len(terms) > 0
		for _, term := range terms {
			if !slices.ContainsFunc(words, func(w searchWord) bool {
				return strings.HasPrefix(foldSearch(text[w.start:w.end]), term)
			}) {
				all = false
				break
			}
		}
		if all {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func TestSavedSearchMatchesBruteForceProperty(t *testing.T) {
	vocabulary := []string{"frost", "frosty", "garden", "gärten", "bee", "beekeeping", "lantern", "harbour", "Café", "cafe", "orchard", "night", "nightfall", "tide"}
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 7))
			s := testStore(t)
			feed := recommendationSource(t, s, 2, "property", false)
			if err := s.Subscribe(t.Context(), 3, []Feed{{URL: feed.URL}}, false); err != nil {
				t.Fatal(err)
			}
			words := func(n int) string {
				out := make([]string, n)
				for i := range out {
					out[i] = vocabulary[r.IntN(len(vocabulary))]
				}
				return strings.Join(out, " ")
			}
			var stories []Entry
			for i := range 30 {
				stories = append(stories, Entry{Key: fmt.Sprint(i), Title: words(3), URL: fmt.Sprintf("https://example.org/q/%d", i), Body: words(12), Published: int64(i + 1)})
			}
			applyRepeatStories(t, s, feed, stories...)
			for i := range 30 {
				id := repeatID(t, s, feed, fmt.Sprint(i))
				for _, uid := range []int64{2, 3} {
					if r.IntN(2) != 0 {
						continue
					}
					if err := s.SetState(t.Context(), uid, id, "saved", true); err != nil {
						t.Fatal(err)
					}
					if r.IntN(3) == 0 {
						if _, err := s.DB.Exec(`INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) VALUES(?,?,?,'',1)`, uid, id, words(10)); err != nil {
							t.Fatal(err)
						}
					}
					if r.IntN(3) == 0 {
						if _, err := s.DB.Exec(`INSERT INTO highlights(user_id,entry_id,quote,note,created,updated) VALUES(?,?,?,?,1,1)`, uid, id, words(4), words(r.IntN(3))); err != nil {
							t.Fatal(err)
						}
					}
					if r.IntN(4) == 0 {
						if err := s.SetState(t.Context(), uid, id, "saved", false); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			for range 25 {
				query := words(1 + r.IntN(2))
				if r.IntN(3) == 0 {
					query = vocabulary[r.IntN(len(vocabulary))][:3]
				}
				for _, uid := range []int64{2, 3} {
					got := savedSearchIDs(t, s, uid, query)
					slices.Sort(got)
					if want := savedSearchOracle(t, s, uid, query); !slices.Equal(got, want) {
						t.Fatalf("member %d %q: index %v, brute force %v", uid, query, got, want)
					}
				}
			}
		})
	}
}

func TestSavedSearchAdversarialQueriesNeverFail(t *testing.T) {
	h, _, _, _ := savedSearchFixture(t)
	for _, q := range []string{`"`, `""""`, `*`, `frost*`, `^frost`, `title:frost`, `{title body}:frost`, `NEAR(frost tool)`, `frost AND`, `OR`, `NOT`, `(`, `)`, `'; DROP TABLE saved_search; --`, "\x00frost", strings.Repeat("a ", 1000), strings.Repeat("é", 400), "\u202efrost", "frost\u200b", "\U00020000 frost"} {
		if _, _, err := h.store.searchSaved(t.Context(), 2, q, 0); err != nil {
			t.Errorf("%q: %v", q, err)
		}
		if w := h.request(2, http.MethodGet, "/?view=saved&q="+url.QueryEscape(q), nil); w.Code != http.StatusOK && w.Code != http.StatusBadRequest {
			t.Errorf("%q: status %d", q, w.Code)
		}
	}
	if _, _, err := h.store.searchSaved(t.Context(), 2, "frost", -1); err == nil {
		t.Fatal("negative page accepted")
	}
}

func FuzzSavedSearchTerms(f *testing.F) {
	for _, seed := range []string{"frost", `"a" OR b*`, "NEAR(x y)", "café", "\xff", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		terms := savedSearchTerms(raw)
		if len(terms) > savedSearchMaxWords {
			t.Fatal("too many terms")
		}
		for _, term := range terms {
			if term == "" || strings.ContainsAny(term, `"*:^(){}+- `) || len([]rune(term)) > savedSearchMaxWord {
				t.Fatalf("unsafe term %q", term)
			}
		}
		for _, p := range excerpt(raw, terms, false) {
			if p.Text == "" {
				t.Fatal("empty excerpt part")
			}
		}
	})
}

func TestSavedSearchSchema(t *testing.T) {
	s := testStore(t)
	for _, q := range []string{
		`INSERT INTO saved_search_items(user_id,entry_id,highlight_id) VALUES(2,1,-1)`,
		`INSERT INTO saved_search_items(user_id,entry_id) VALUES(99,1)`,
	} {
		if _, err := s.DB.Exec(q); err == nil {
			t.Errorf("schema accepted %s", q)
		}
	}
	var definition string
	if err := s.DB.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='saved_search'`).Scan(&definition); err != nil || !strings.Contains(definition, "remove_diacritics 2") || !strings.Contains(definition, "content=''") {
		t.Fatal("saved_search is not a contentless diacritic-folding index", definition, err)
	}
	rows, err := s.DB.Query(`EXPLAIN QUERY PLAN SELECT i.entry_id FROM saved_search JOIN saved_search_items i ON i.id=saved_search.rowid WHERE saved_search MATCH '"x"*' AND i.user_id=2`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "\n"
	}
	if !strings.Contains(plan, "VIRTUAL TABLE INDEX") || !strings.Contains(plan, "INTEGER PRIMARY KEY") {
		t.Fatalf("saved search does not use the index:\n%s", plan)
	}
}

func TestSchema23AddsSavedSearchWithBackfillAtomically(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint(conflict), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "reader")
			s, err := OpenStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			setup := []string{
				`INSERT INTO users(id,username,password) VALUES(2,'alice','x'),(3,'bob','x')`,
				`INSERT INTO feeds(id,url,title) VALUES(1,'https://example.org/f','F')`,
				`INSERT INTO entries(id,feed_id,key,title,url,body,published) VALUES(1,1,'a','Winter beans','https://example.org/a','Soak them overnight.',1),(2,1,'b','Other','https://example.org/b','Unsaved words.',2)`,
				`INSERT INTO states(user_id,entry_id,saved) VALUES(2,1,1),(3,2,0)`,
				`INSERT INTO highlights(user_id,entry_id,quote,note,created,updated) VALUES(2,1,'Soak them','Remember the brine',1,1)`,
				dropSavedSearch + `DROP TABLE saved_search_items; DROP TABLE saved_search; PRAGMA user_version=21`,
			}
			if conflict {
				setup = append(setup, `CREATE TABLE saved_search_items(unrelated TEXT)`)
			}
			for _, q := range setup {
				if _, err := s.DB.Exec(q); err != nil {
					_ = s.Close()
					t.Fatal(q, err)
				}
			}
			_ = s.Close()
			s, err = OpenStore(dir)
			if conflict {
				if err == nil {
					_ = s.Close()
					t.Fatal("conflicting schema accepted")
				}
				db, err := sql.Open("sqlite", filepath.Join(dir, "reader.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				var version, fts int
				if err := db.QueryRow(`SELECT (SELECT user_version FROM pragma_user_version),(SELECT count(*) FROM sqlite_schema WHERE name='saved_search')`).Scan(&version, &fts); err != nil {
					t.Fatal(err)
				}
				if version != 21 || fts != 0 {
					t.Fatalf("failed upgrade left version %d and %d index tables", version, fts)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			for q, want := range map[string]int64{"beans": 1, "overnight": 1, "brine": 1} {
				if got := savedSearchIDs(t, s, 2, q); !slices.Equal(got, []int64{want}) {
					t.Fatalf("backfill: %q found %v", q, got)
				}
			}
			if got := savedSearchIDs(t, s, 3, "unsaved"); len(got) != 0 {
				t.Fatal("backfill indexed an unsaved story", got)
			}
		})
	}
}
