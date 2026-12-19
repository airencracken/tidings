// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/quick"
	"unicode/utf8"

	"golang.org/x/net/html"
)

func TestStoryWordsCountsChineseAndJapaneseByCharacter(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]int{
		"":                      0,
		"one two  three":        3,
		"don't stop — e.g. now": 4,
		"$110/year → $60/year":  2,
		"Hello <script> tag":    3,
		"名古屋市":                  4,
		"神社には、多くの人が。":           9,
		"東京 Tokyo タワー":          6,
		"有料会員になると会員限定の有料記事もお読みいただけます。": 27,
		"这是一篇中文文章":                   8,
		"한국어 문장은 띄어쓰기를 합니다":          4,
		"Ελληνικά και русский текст": 4,
		"​\t\n":                             0,
		strings.Repeat("— ", 20):            0,
		strings.Repeat(japaneseSentence, 3): 3 * (utf8.RuneCountInString(japaneseSentence) - 2),
	} {
		if got := storyWords(text); got != want {
			t.Errorf("storyWords(%q) = %d, want %d", text, got, want)
		}
	}
}

// Words never exceed runes, Latin text counts as strings.Fields does when
// every field has a letter, and counting is additive across a space.
func TestStoryWordsProperties(t *testing.T) {
	t.Parallel()
	check := func(a, b string) bool {
		n := storyWords(a)
		return n <= utf8.RuneCountInString(a) && storyWords(a+" "+b) == n+storyWords(b)
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 2000}); err != nil {
		t.Fatal(err)
	}
	latin := func(words []uint16) bool {
		var parts []string
		for _, w := range words {
			parts = append(parts, fmt.Sprintf("w%d", w))
		}
		return storyWords(strings.Join(parts, " ")) == len(strings.Fields(strings.Join(parts, " ")))
	}
	if err := quick.Check(latin, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
}

func TestReadDeclaredLengthUsesTheMainArticle(t *testing.T) {
	t.Parallel()
	ld := func(blocks ...string) []byte {
		var b strings.Builder
		for _, block := range blocks {
			b.WriteString(`<script type="application/ld+json">` + block + `</script>`)
		}
		return []byte(b.String())
	}
	page := "https://www.example.org/news/story/"
	for _, tc := range []struct {
		name        string
		page        []byte
		words, body int
	}{
		{"related story in the graph is larger", ld(`{"@graph":[{"@type":"NewsArticle","url":"https://example.org/news/other","wordCount":9000},{"@type":"NewsArticle","url":"https://example.org/news/story","wordCount":700}]}`), 700, 0},
		{"main entity as an object", ld(`{"@type":"NewsArticle","wordCount":5000}`, `{"@type":"Article","mainEntityOfPage":{"@type":"WebPage","@id":"https://example.org/news/story"},"wordCount":640}`), 640, 0},
		{"no address matches: the first article", ld(`{"@type":"NewsArticle","wordCount":300}`, `{"@type":"NewsArticle","url":"https://example.org/elsewhere","wordCount":9000}`), 300, 0},
		{"articleBody counted when there is no word count", ld(`{"@type":"NewsArticle","url":"https://example.org/news/story","articleBody":"one two three four five"}`), 0, 5},
		{"articleBody in markup", ld(`{"@type":"NewsArticle","articleBody":"<p>one two</p><p>three</p>"}`), 0, 3},
		{"articleBody in Japanese", ld(`{"@type":"NewsArticle","articleBody":"名古屋市の神社"}`), 0, 7},
		{"articleBody not a string", ld(`{"@type":"NewsArticle","articleBody":{"x":1}}`), 0, 0},
		{"address with query and fragment", ld(`[{"@type":"NewsArticle","url":"https://example.org/x","wordCount":1},{"@type":"NewsArticle","url":"http://EXAMPLE.org/news/story?utm=1#top","wordCount":2}]`), 2, 0},
	} {
		got := readDeclaredLength(tc.page, page)
		if got.Words != tc.words || got.BodyWords != tc.body {
			t.Errorf("%s: %d words, %d in articleBody; want %d, %d", tc.name, got.Words, got.BodyWords, tc.words, tc.body)
		}
	}
	// The selector of a paid part is kept, bounded.
	got := readDeclaredLength(ld(`{"@type":"NewsArticle","hasPart":[{"isAccessibleForFree":false,"cssSelector":".paywall"},{"isAccessibleForFree":true,"cssSelector":".free"},{"isAccessibleForFree":"False","cssSelector":["#rest",""]}]}`), page)
	if !got.Paywalled || strings.Join(got.Parts, "|") != ".paywall|#rest" {
		t.Errorf("paid parts %+v", got)
	}
	many := `{"@type":"NewsArticle","hasPart":[` + strings.TrimSuffix(strings.Repeat(`{"isAccessibleForFree":false,"cssSelector":".p"},`, 50), ",") + `,{"isAccessibleForFree":false,"cssSelector":".` + strings.Repeat("x", 300) + `"}]}`
	if got := readDeclaredLength(ld(many), page); len(got.Parts) != maxPartSelectors {
		t.Errorf("kept %d paid-part selectors, want the first %d", len(got.Parts), maxPartSelectors)
	}
}

func TestIsPartialNeedsEvidenceBeyondTheFreeFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		words int
		d     declaredLength
		want  bool
	}{
		{"metered story with its articleBody arrives whole", 614, declaredLength{Paywalled: true, BodyWords: 585}, false},
		{"articleBody longer than what arrived", 200, declaredLength{BodyWords: 900}, true},
		{"articleBody of only the opening, part missing", 200, declaredLength{Paywalled: true, BodyWords: 210, PartsMeasured: true}, true},
		{"word count beats articleBody", 700, declaredLength{Words: 800, BodyWords: 5000}, false},
		{"paid part sent", 300, declaredLength{Paywalled: true, PartsMeasured: true, PartWords: 600}, false},
		{"paid part missing", 314, declaredLength{Paywalled: true, PartsMeasured: true}, true},
		{"paid part an empty box", 314, declaredLength{Paywalled: true, PartsMeasured: true, PartWords: minPartWords - 1}, true},
		{"paid part just long enough", 314, declaredLength{Paywalled: true, PartsMeasured: true, PartWords: minPartWords}, false},
		{"flag alone, long extraction", shortOpening, declaredLength{Paywalled: true}, false},
		{"flag alone, short extraction", shortOpening - 1, declaredLength{Paywalled: true}, true},
		{"measured parts without the flag", 10, declaredLength{PartsMeasured: true}, false},
	} {
		if got := isPartial(tc.words, tc.d); got != tc.want {
			t.Errorf("%s: isPartial(%d, %+v) = %t, want %t", tc.name, tc.words, tc.d, got, tc.want)
		}
	}
}

func TestMeasureParts(t *testing.T) {
	t.Parallel()
	page := []byte(`<html><body><div class="Article Body">` + strings.Repeat("word ", 100) + `<script>var x = "` + strings.Repeat("hidden ", 500) + `"</script></div><section id="rest" data-paid>` + strings.Repeat("more ", 30) + `</section><p itemprop="articleBody">` + strings.Repeat("prop ", 7) + `</p></body></html>`)
	for _, tc := range []struct {
		selectors []string
		measured  bool
		words     int
	}{
		{[]string{".Body"}, true, 100},
		{[]string{"div.Article.Body"}, true, 100},
		{[]string{".body"}, true, 0},
		{[]string{"#rest"}, true, 30},
		{[]string{"section[data-paid]"}, true, 30},
		{[]string{`[itemprop="articleBody"]`}, true, 7},
		{[]string{"main > .Body"}, true, 100},
		{[]string{".Body, #rest"}, true, 130},
		{[]string{".article__reserved-content"}, true, 0},
		{[]string{"div:not(.x)"}, false, 0},
		{[]string{"[class^=Art]"}, false, 0},
		{[]string{"..", "#", "[", "[]", "*"}, false, 0},
	} {
		d := declaredLength{Paywalled: true, Parts: tc.selectors}
		d.measureParts(page)
		if d.PartsMeasured != tc.measured || d.PartWords != tc.words {
			t.Errorf("%q: measured %t, %d words; want %t, %d", tc.selectors, d.PartsMeasured, d.PartWords, tc.measured, tc.words)
		}
	}
	// A story not marked paid is never measured.
	d := declaredLength{Parts: []string{".Body"}}
	d.measureParts(page)
	if d.PartsMeasured {
		t.Error("measured the parts of a free story")
	}
}

// Whatever the selector, parsing it never panics, and a parsed selector
// never matches an element with no name and no attributes.
func TestParseSelectorAdversarial(t *testing.T) {
	t.Parallel()
	check := func(raw string) bool {
		s, ok := parseSelector(raw)
		return !ok || !s.matches(&html.Node{Type: html.ElementNode})
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 3000}); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"\x00", "[a=", ".é", "#a#b", "a[b=c][d]", strings.Repeat(".a", 1000), "]]]", "a,", ">>>"} {
		_, _ = parseSelector(raw)
	}
}

type htmlNode = html.Node

func mustParseHTML(t *testing.T, markup string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(markup))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestFetchArticleTrustsMeteredPagesThatSendTheWholeStory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, page, address string
		partial             bool
		declared            int
	}{
		{"metered page with articleBody", meteredPage(9, true), "https://www.example.com/gadgets/1/laptop-linux", false, 0},
		{"metered page without articleBody", meteredPage(9, false), "https://www.example.com/gadgets/1/laptop-linux", false, 0},
		{"metered page, only an opening, no articleBody", meteredPage(3, false), "https://www.example.com/gadgets/1/laptop-linux", true, 0},
		{"paid part sent", partPage(".c-article-body", true, 9), "https://www.example.net/2026/12/flights.shtml", false, 0},
		{"paid part kept back", partPage(".article__reserved-content", false, 9), "https://www.example.net/2026/12/flights.shtml", true, 0},
		{"Japanese story, whole", japanesePage(5*3*39, 5), "https://www.example.org/articles/1", false, 0},
		{"Japanese story, opening", japanesePage(20*3*39, 2), "https://www.example.org/articles/1", true, 20 * 3 * 39},
	} {
		page := tc.page
		got, err := pageFetcher(&page, nil).fetchArticle(t.Context(), tc.address)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Partial != tc.partial || tc.declared != 0 && got.DeclaredWords != tc.declared {
			t.Errorf("%s: partial %t with %d of %d words, want partial %t", tc.name, got.Partial, got.Words, got.DeclaredWords, tc.partial)
		}
	}
	// The related story's 9,000 words in the graph never stand in for the
	// story's own length.
	page := meteredPage(9, true)
	if got, _ := pageFetcher(&page, nil).fetchArticle(t.Context(), "https://www.example.com/gadgets/1/laptop-linux"); got.DeclaredWords > 1000 {
		t.Errorf("declared length taken from another story: %d", got.DeclaredWords)
	}
	// Folha's ad labels go; Asahi's member pitch goes and its story stays.
	page = partPage(".c-article-body", true, 9)
	if got, _ := pageFetcher(&page, nil).fetchArticle(t.Context(), "https://www.example.net/2026/12/flights.shtml"); strings.Contains(got.Text, "Publicidade") || !strings.Contains(got.Text, "Paragraph 9 of the airport story") {
		t.Errorf("ad labels stayed or the story was cut: %s", got.Text)
	}
	page = japanesePage(5*3*39, 5)
	got, _ := pageFetcher(&page, nil).fetchArticle(t.Context(), "https://www.example.org/articles/1")
	if strings.Contains(got.Text, "有料会員") || strings.Count(got.Text, japaneseSentence) != 15 {
		t.Errorf("member pitch stayed or story text lost: %s", got.Text)
	}
}

func TestPartialNoteCountsJapaneseWords(t *testing.T) {
	t.Parallel()
	e := Entry{URL: "https://www.example.org/articles/1", Body: strings.Repeat(japaneseSentence, 4), DeclaredWords: 1200}
	if got := partialStoryNote(e); !strings.Contains(got, "about 156 of the story’s 1,200 words") {
		t.Errorf("note %q", got)
	}
}

func TestElementLimitIsTidingsOwn(t *testing.T) {
	t.Parallel()
	page := `<!DOCTYPE html><html><body><article><h1>Busy page</h1>` + fixtureParagraphs("busy", 6) + strings.Repeat("<i></i>", maxArticleElements) + `</article></body></html>`
	if len(page) > maxArticleBytes {
		t.Fatalf("fixture is %d bytes, over the byte limit", len(page))
	}
	_, err := pageFetcher(&page, nil).fetchArticle(t.Context(), "https://example.org/busy")
	if !errors.Is(err, errArticleComplex) || errors.Is(err, errArticleParse) {
		t.Fatalf("element limit error %v", err)
	}
	if got := fetchOutcome(fetchedArticle{}, err); got != "" {
		t.Errorf("our own element limit recorded %q against the publisher", got)
	}
	message, reason, status := articleFailure(err)
	if !strings.Contains(message, "too complex for Tidings") || reason != "element-limit" || status != 0 {
		t.Errorf("failure %q %q %d", message, reason, status)
	}
	// A page just under the limit, far past the old 12,000, still reads.
	page = `<!DOCTYPE html><html><body><article><h1>Busy page</h1>` + fixtureParagraphs("busy", 6) + strings.Repeat("<i></i>", 20000) + `</article></body></html>`
	if got, err := pageFetcher(&page, nil).fetchArticle(t.Context(), "https://example.org/busy"); err != nil || !strings.Contains(got.Text, "Paragraph 6 of the busy story") {
		t.Fatalf("a large but allowed page failed: %v", err)
	}
	if n := countElements(mustParseHTML(t, "<p><b>x</b><i>y</i></p>"), 100); n != 6 {
		t.Errorf("countElements = %d, want html, head, body, p, b, i", n)
	}
	if n := countElements(mustParseHTML(t, strings.Repeat("<i></i>", 50)), 10); n != 10 {
		t.Errorf("countElements past its limit = %d, want 10", n)
	}
}

func TestMeteredAndBusyPagesDoNotLabelTheSource(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := testSource(t, h.store, 2, "metered-whole", false)
	id := entryID(t, h.store, feed)
	path := fmt.Sprintf("/story/%d", id)
	page := meteredPage(9, true)
	h.app.Fetcher = pageFetcher(&page, nil)
	shelf := func() string { return h.request(2, "GET", "/?view=all", nil).Body.String() }
	for range 2 {
		if w := h.request(2, "POST", path+"/fetch", nil); w.Code != http.StatusSeeOther {
			t.Fatalf("fetch = %d", w.Code)
		}
	}
	if body := h.request(2, "GET", path, nil).Body.String(); strings.Contains(body, "This is only the opening") || !strings.Contains(body, "Paragraph 9 of the laptop story") {
		t.Error("a metered story that arrived whole was called an opening")
	}
	if strings.Contains(shelf(), "source-fetch-badge") {
		t.Error("two whole metered stories labeled the source")
	}
	page = `<!DOCTYPE html><html><body><article>` + fixtureParagraphs("busy", 4) + strings.Repeat("<i></i>", maxArticleElements) + `</article></body></html>`
	for range 3 {
		w := h.request(2, "POST", path+"/fetch", nil)
		if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "too complex for Tidings") {
			t.Fatalf("busy page fetch = %d", w.Code)
		}
	}
	if strings.Contains(shelf(), "source-fetch-badge") {
		t.Error("Tidings' own element limit labeled the source as refusing")
	}
	var results string
	if err := h.store.DB.QueryRow("SELECT article_results FROM feeds WHERE id=?", feed.ID).Scan(&results); err != nil || results != "ww" {
		t.Errorf("recorded outcomes %q, want only the two whole stories (%v)", results, err)
	}
}

func TestExcerptOnlyNeedsASummarySignal(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("A code-heavy article explains <script> and <style> tags. ", 20)
	for _, tc := range []struct {
		name string
		e    Entry
		want bool
	}{
		{"short complete post", Entry{Body: "A comic about compilers, with the joke in its title text."}, false},
		{"link post", Entry{Body: "Search open data portals and import data into Datasette. Via the announcement."}, false},
		{"ends in an ellipsis", Entry{Body: "Officials met on Thursday to go over the figures again, and the people…"}, true},
		{"ends in three dots", Entry{Body: "Officials met on Thursday to go over the figures again..."}, true},
		{"bracketed ellipsis", Entry{Body: "Officials met on Thursday [&#8230;] [...]"}, true},
		{"continue reading link", Entry{Body: "Officials met on Thursday. Continue reading →"}, true},
		{"read more", Entry{Body: "Officials met on Thursday. Read more."}, true},
		{"WordPress footer after an ellipsis", Entry{Body: "Officials met on Thursday […] The post Storm closes airport appeared first on Example News."}, true},
		{"WordPress footer after a whole post", Entry{Body: "Officials met on Thursday. The post Storm closes airport appeared first on Example News."}, false},
		{"Portuguese read more", Entry{Body: "Autoridades se reuniram na quinta. Leia mais"}, true},
		{"Japanese read more", Entry{Body: "神社には多くの参拝者が訪れた。続きを読む"}, true},
		{"refusing source", Entry{Body: "Hello world.", SourceFetch: sourceRefusesFetch}, true},
		{"full copy", Entry{Body: "Officials met…", FullStory: true}, false},
		{"code-heavy article is not short", Entry{Body: long + "…"}, false},
		{"empty", Entry{}, false},
	} {
		if got := excerptOnly(tc.e); got != tc.want {
			t.Errorf("%s: excerptOnly = %t, want %t", tc.name, got, tc.want)
		}
	}
	if storyWords(long) < excerptWords {
		t.Fatalf("fixture too short: %d words", storyWords(long))
	}
}

func TestDropSubscriptionPitchKeepsStoryLinks(t *testing.T) {
	t.Parallel()
	lead := `<p>First paragraph of the story, long enough to be the story itself and to anchor it.</p>`
	page := "https://www.example.org/politics/vote"
	for _, tc := range []struct {
		name, markup string
		gone, kept   []string
	}{
		{"voter registration links on other sites stay",
			`<div>` + lead + `<ul><li><a href="https://vote.example/register/ohio">Register in Ohio</a></li><li><a href="https://vote.example/register/utah">Register in Utah</a></li><li><a href="https://sos.example/join/">Check your status</a></li></ul></div>`,
			nil, []string{"Register in Ohio", "Register in Utah", "Check your status"}},
		{"a same-site pitch in a list takes only its own item",
			`<div>` + lead + `<ul><li><a href="https://elsewhere.example/a">Sources for this story</a></li><li><a href="/subscribe/">Our offers</a></li><li>A list item that is story text.</li></ul></div>`,
			[]string{"Our offers"}, []string{"Sources for this story", "A list item that is story text."}},
		{"a quote linking to a join page on another site stays",
			`<div>` + lead + `<blockquote><p><a href="https://union.example/join/">Join the union</a></p></blockquote></div>`,
			nil, []string{"Join the union"}},
		{"a same-site pitch in a quote takes only itself",
			`<div>` + lead + `<blockquote><p>Words quoted from the union leader at the rally.</p><p><a href="/join/">Join us</a></p></blockquote></div>`,
			[]string{"Join us"}, []string{"Words quoted from the union leader"}},
		{"a subdomain of the publisher counts as the publisher",
			`<div>` + lead + `<p><a href="https://members.example.org/join/">Members area</a></p></div>`,
			[]string{"Members area"}, []string{"First paragraph"}},
		{"a look-alike domain does not",
			`<div>` + lead + `<p><a href="https://example.org.evil.example/join/">Members area</a></p></div>`,
			nil, []string{"Members area"}},
		{"trailing pitch with other words",
			`<div>` + lead + `<p>Second paragraph of the story with its own ordinary words.</p><p><em>I write well-researched, original articles about circuits and more. If you like the content, please subscribe.</em></p></div>`,
			[]string{"please subscribe", "well-researched"}, []string{"Second paragraph"}},
		{"newsletter sign-up with its blurb",
			`<div>` + lead + `<p>More story.</p><p><em>Gastro Obscura covers food and drink.<br><a href="https://www.example.org/newsletters/gastro">Sign up for our regular newsletter</a>.</em></p></div>`,
			[]string{"Gastro Obscura covers", "regular newsletter"}, []string{"More story."}},
		{"offer box goes whole",
			`<div>` + lead + `<p>Closing paragraph of the story, which stays where it is.</p><div><p>Bring news into your home</p><p>45% off</p><p>$110/year → $60/year</p><p>Journalism above the fray.</p><p>Perspectives found nowhere else.</p><p>Already a subscriber? <a href="https://www.example.org/auth/login">Sign in</a></p></div></div>`,
			[]string{"45% off", "$110/year", "Already a subscriber", "Bring news", "above the fray", "Perspectives found"}, []string{"Closing paragraph"}},
		{"sponsor section",
			`<div>` + lead + `<p>Story end.</p><section><h3>Monthly briefing</h3><p>Sponsor me for $10/month and get a digest.</p><p>Pay me to send you less!</p><a href="https://sponsors.example/me">Sponsor &amp; subscribe</a></section></div>`,
			[]string{"Monthly briefing", "Pay me", "Sponsor &amp; subscribe"}, []string{"Story end."}},
		{"pitches in other languages",
			`<div>` + lead + `<p>Mais texto da reportagem.</p><p>Segundo parágrafo.</p><p>Terceiro parágrafo.</p><p>Quarto parágrafo.</p><p>Quinto parágrafo.</p><p>Assine a Folha e tenha acesso ilimitado.</p><p>Jetzt abonnieren und weiterlesen.</p><p>Suscríbete para seguir leyendo.</p><p>Abonnez-vous pour lire la suite.</p><p>会員登録すると続きを読めます。</p></div>`,
			[]string{"Assine", "Jetzt abonnieren", "Suscríbete", "Abonnez-vous", "会員登録"}, []string{"Mais texto da reportagem."}},
		{"lone ad labels anywhere",
			`<div>` + lead + `<div><p> Publicidade </p></div><p>Middle of the story.</p><p>Advertisement</p><p>Anzeige</p><p>Publicité</p><p>広告</p><p>More of the story.</p></div>`,
			[]string{"Publicidade", "Advertisement", "Anzeige", "Publicité", "広告"}, []string{"Middle of the story.", "More of the story."}},
		{"a sentence about advertising stays",
			`<div>` + lead + `<p>Advertisement revenue fell by a third.</p></div>`,
			nil, []string{"Advertisement revenue"}},
		{"an ad label with a story image keeps the image",
			`<div>` + lead + `<div><figure><img src="https://img.example/a.jpg" alt=""></figure><p>Advertisement</p></div></div>`,
			[]string{"<p>Advertisement</p>"}, []string{"img.example/a.jpg"}},
		{"a pitch phrase in the first half is story",
			`<div>` + lead + `<p>She asked readers to please subscribe to the council's alerts.</p><p>Third.</p><p>Fourth.</p><p>Fifth paragraph closes the story.</p></div>`,
			nil, []string{"please subscribe to the council"}},
		{"a long paragraph with a pitch phrase stays",
			`<div>` + lead + `<p>Story.</p><p>` + strings.Repeat("A long paragraph of the story itself that happens to quote someone. ", 8) + `They said: please subscribe.</p></div>`,
			nil, []string{"happens to quote someone"}},
		{"unsubscribe is not subscribe",
			`<div>` + lead + `<p>Story.</p><p>Users can unsubscribe at any time, the company said.</p></div>`,
			nil, []string{"unsubscribe at any time"}},
	} {
		got, _ := dropSubscriptionPitch(tc.markup, page)
		for _, s := range tc.gone {
			if strings.Contains(got, s) {
				t.Errorf("%s: %q stayed: %s", tc.name, s, got)
			}
		}
		for _, s := range tc.kept {
			if !strings.Contains(got, s) {
				t.Errorf("%s: %q was removed: %s", tc.name, s, got)
			}
		}
	}
}

// Whatever the markup and pitches in it, the story's first line stays and
// nothing is added.
func TestDropSubscriptionPitchNeverTakesTheLead(t *testing.T) {
	t.Parallel()
	pieces := []string{"<p>", "</p>", "<div>", "</div>", "<ul><li>", "</li><li>", "</li></ul>", `<a href="/join/">`, `<a href="https://other.example/register/">`, "</a>",
		"please subscribe", "Advertisement", "45% off", "Assine", "会員登録", "story words ", "<blockquote>", "</blockquote>", "<section>", "</section>", "Sign in"}
	check := func(picks []uint8) bool {
		var b strings.Builder
		b.WriteString("<p>Lead line of the story.</p>")
		for _, p := range picks {
			b.WriteString(pieces[int(p)%len(pieces)])
		}
		markup := articleHTML(b.String(), "https://example.org/", nil)
		got, removed := dropSubscriptionPitch(markup, "https://example.org/a")
		before, after := readerText(markup, 64000), readerText(got, 64000)
		return strings.Contains(after, "Lead line of the story.") && len(after) <= len(before) && (removed || got == markup)
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"", "::", "https://", "mailto:x@example.org", "https://例え.jp/"} {
		_, _ = dropSubscriptionPitch(`<p>Lead.</p><p><a href="/join/">Join</a></p>`, address)
	}
}

func TestSamePublisher(t *testing.T) {
	t.Parallel()
	parse := func(s string) *url.URL { u, _ := url.Parse(s); return u }
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://www.example.co.uk/a", "https://members.example.co.uk/join", true},
		{"https://example.org/", "https://EXAMPLE.org./x", true},
		{"https://a.example.co.uk/", "https://b.other.co.uk/", false},
		{"https://example.org/", "https://example.org.evil.example/", false},
		{"https://example.org/", "/relative", false},
		{"https://localhost/", "https://localhost/x", true},
	} {
		if got := samePublisher(parse(tc.a), parse(tc.b)); got != tc.want {
			t.Errorf("samePublisher(%q, %q) = %t", tc.a, tc.b, got)
		}
	}
}

func TestSplitStoryKeepsImagesBetweenParts(t *testing.T) {
	t.Parallel()
	page := splitImagePage()
	joined, ok := joinSplitBody([]byte(page), "<p>"+storyParagraph(0, 0)+"</p>")
	if !ok {
		t.Fatal("parts not joined")
	}
	text := string(joined)
	order := []string{storyParagraph(0, 4), "court.jpg", "A sketch of the hearing", storyParagraph(0, 5), storyParagraph(0, 8), storyParagraph(0, 9)}
	last := -1
	for _, s := range order {
		at := strings.Index(text, s)
		if at < 0 || at < last {
			t.Fatalf("%q missing or out of order in the joined page", s)
		}
		last = at
	}
	block := text[strings.Index(text, storyParagraph(0, 0)):strings.Index(text, storyParagraph(0, 12))]
	for _, junk := range []string{"related-thumb.jpg", "ads.example/banner.jpg", "most-read.jpg"} {
		if strings.Contains(block, junk) {
			t.Errorf("%s moved into the story", junk)
		}
	}
	article, err := splitFetcher(page).fetchArticle(t.Context(), "https://www.example.org/news/articles/1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(article.HTML, "https://images.example.com/court.jpg") || !strings.Contains(article.Text, "A sketch of the hearing") || !strings.Contains(article.Text, storyParagraph(0, 12)) {
		t.Fatalf("the image between parts was lost: %s", article.HTML)
	}
	for _, junk := range []string{"related-thumb.jpg", "banner.jpg", "most-read.jpg", "Most read story teaser"} {
		if strings.Contains(article.HTML, junk) {
			t.Errorf("fetched story picked up %s", junk)
		}
	}
}

func TestIsChromeBlockAndNameWords(t *testing.T) {
	t.Parallel()
	if got := strings.Join(nameWords("ssrcss-ccqz3i-PromoImageContainer OnwardJourneys_wrapper topStories HTMLParser"), " "); got != "ssrcss ccqz3i promo image container onward journeys wrapper top stories html parser" {
		t.Errorf("nameWords = %q", got)
	}
	for markup, want := range map[string]bool{
		`<div data-component="mostRead">`: true, `<div class="ad-slot">`: true, `<div id="related-links">`: true,
		`<div role="navigation">`: true, `<div class="ssrcss-1uy5kw5-FullWidthWrapper" data-testid="image">`: false,
		`<div class="headline-loader">`: false, `<div class="shadow">`: false,
	} {
		n := mustParseHTML(t, markup+"</div>")
		var div *htmlNode
		walkNodes(n, func(c *htmlNode) bool {
			if div == nil && c.Data == "div" {
				div = c
			}
			return div == nil
		})
		if div == nil || isChromeBlock(div) != want {
			t.Errorf("isChromeBlock(%s) != %t", markup, want)
		}
	}
}
