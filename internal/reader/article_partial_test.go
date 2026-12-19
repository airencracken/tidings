// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

// openingPage is shaped like a metered publisher's page: structured data
// for the whole story, then only its opening and a subscription pitch.
func openingPage(words string, paragraphs int, pitch bool) string {
	var b strings.Builder
	b.WriteString(`<!doctype html><html><head><title>Notebook fair draws crowds</title>`)
	if words != "" {
		fmt.Fprintf(&b, `<script type="application/ld+json">{"@context":"https://schema.org","@type":"NewsArticle","headline":"Notebook fair draws crowds","wordCount":%s}</script>`, words)
	}
	b.WriteString(`</head><body><nav><a href="/">Home</a></nav><main><article><h1>Notebook fair draws crowds</h1><div class="article-body">`)
	for i := range paragraphs {
		fmt.Fprintf(&b, `<p>Paragraph %d of the notebook fair story: collectors queued in the cold outside the convention hall, comparing fountain pens and paper samples while staff with megaphones asked everyone to walk slowly once the doors opened.</p>`, i+1)
	}
	b.WriteString(`</div>`)
	if pitch {
		b.WriteString(`<div class="article-end"><p>In a time of both misinformation and too much information,<br> quality journalism is more crucial than ever.<br>By subscribing, you can help us get the story right.</p><p><a href="https://example.org/sub/">SUBSCRIBE NOW</a></p></div>`)
	}
	b.WriteString(`</article></main><footer>About us</footer></body></html>`)
	return b.String()
}

func pageFetcher(page *string, status *int) *Fetcher {
	return &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		code := http.StatusOK
		if status != nil && *status != 0 {
			code = *status
		}
		return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(*page)), Request: r}, nil
	})}}
}

func TestFetchArticleMarksOpeningsAndDropsPitch(t *testing.T) {
	t.Parallel()
	page := openingPage("1273", 3, true)
	f := pageFetcher(&page, nil)
	got, err := f.fetchArticle(t.Context(), "https://example.org/life/notebook-fair/")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Partial || got.DeclaredWords != 1273 || got.Words < 90 || got.Words > 200 {
		t.Fatalf("opening not marked partial: %+v", got)
	}
	for _, pitch := range []string{"SUBSCRIBE NOW", "quality journalism", "By subscribing"} {
		if strings.Contains(got.Text, pitch) || strings.Contains(got.HTML, pitch) {
			t.Errorf("the subscription pitch %q stayed in the story", pitch)
		}
	}
	if !strings.Contains(got.Text, "Paragraph 3 of the notebook fair story") {
		t.Error("the story's own text was dropped with the pitch")
	}
	// The whole story, with the same structured data, is not partial.
	page = openingPage("110", 3, false)
	if whole, err := f.fetchArticle(t.Context(), "https://example.org/life/notebook-fair/"); err != nil || whole.Partial {
		t.Fatalf("a whole story was marked partial: %+v %v", whole, err)
	}
	// Without a word count, a story marked as not free is partial.
	page = strings.Replace(openingPage("", 3, false), "</head>", `<script type="application/ld+json">{"@type":"NewsArticle","isAccessibleForFree":"False"}</script></head>`, 1)
	if marked, err := f.fetchArticle(t.Context(), "https://example.org/a/"); err != nil || !marked.Partial || marked.DeclaredWords != 0 {
		t.Fatalf("a story marked not free was not partial: %+v %v", marked, err)
	}
	// And a page that says nothing about its length is taken as whole.
	page = openingPage("", 3, false)
	if plain, err := f.fetchArticle(t.Context(), "https://example.org/a/"); err != nil || plain.Partial {
		t.Fatalf("a page without structured data was marked partial: %+v %v", plain, err)
	}
}

func TestReadDeclaredLength(t *testing.T) {
	t.Parallel()
	ld := func(json string) []byte {
		return []byte(`<html><head><script type="application/ld+json">` + json + `</script></head><body></body></html>`)
	}
	for _, tc := range []struct {
		name      string
		page      []byte
		words     int
		paywalled bool
	}{
		{"number", ld(`{"@type":"NewsArticle","wordCount":1273}`), 1273, false},
		{"string with comma", ld(`{"@type":"Article","wordCount":"1,273"}`), 1273, false},
		{"graph", ld(`{"@context":"https://schema.org","@graph":[{"@type":"WebPage","wordCount":9999},{"@type":["NewsArticle","Article"],"wordCount":"800"}]}`), 800, false},
		{"top-level list", ld(`[{"@type":"BreadcrumbList"},{"@type":"BlogPosting","wordCount":450}]`), 450, false},
		{"schema URL type", ld(`{"@type":"https://schema.org/ReportageNewsArticle","wordCount":300}`), 300, false},
		{"not free, string", ld(`{"@type":"NewsArticle","isAccessibleForFree":"False"}`), 0, true},
		{"not free, bool", ld(`{"@type":"NewsArticle","isAccessibleForFree":false}`), 0, true},
		{"free", ld(`{"@type":"NewsArticle","isAccessibleForFree":true,"wordCount":200}`), 200, false},
		{"paywalled part", ld(`{"@type":"NewsArticle","hasPart":{"@type":"WebPageElement","isAccessibleForFree":"False","cssSelector":".paywall"}}`), 0, true},
		{"paywalled parts list", ld(`{"@type":"NewsArticle","hasPart":[{"isAccessibleForFree":true},{"isAccessibleForFree":false}]}`), 0, true},
		{"word count on a page, not an article", ld(`{"@type":"WebPage","wordCount":5000,"isAccessibleForFree":false}`), 0, false},
		{"malformed JSON", ld(`{"@type":"NewsArticle","wordCount":`), 0, false},
		{"implausible count", ld(`{"@type":"NewsArticle","wordCount":99999999}`), 0, false},
		{"negative count", ld(`{"@type":"NewsArticle","wordCount":-4}`), 0, false},
		{"other script type", []byte(`<script type="text/javascript">{"@type":"NewsArticle","wordCount":10}</script>`), 0, false},
		{"type with spaces and case", []byte(`<script type=" Application/LD+JSON ">{"@type":"NewsArticle","wordCount":10}</script>`), 10, false},
	} {
		got := readDeclaredLength(tc.page, "")
		if got.Words != tc.words || got.Paywalled != tc.paywalled {
			t.Errorf("%s: %d words, paywalled %t; want %d, %t", tc.name, got.Words, got.Paywalled, tc.words, tc.paywalled)
		}
	}
}

func TestReadDeclaredLengthBounds(t *testing.T) {
	t.Parallel()
	// Too many blocks: those past the limit are not read.
	var many strings.Builder
	for range maxLengthScripts {
		many.WriteString(`<script type="application/ld+json">{"@type":"WebPage"}</script>`)
	}
	many.WriteString(`<script type="application/ld+json">{"@type":"NewsArticle","wordCount":500}</script>`)
	if got := readDeclaredLength([]byte(many.String()), ""); got.Words != 0 {
		t.Errorf("read past %d structured-data blocks: %+v", maxLengthScripts, got)
	}
	// A huge block is skipped, deep nesting is not followed, and nothing panics.
	huge := `<script type="application/ld+json">{"@type":"NewsArticle","wordCount":500,"x":"` + strings.Repeat("a", maxLengthScriptBytes) + `"}</script>`
	if got := readDeclaredLength([]byte(huge), ""); got.Words != 0 {
		t.Errorf("read an oversized block: %+v", got)
	}
	deep := strings.Repeat(`{"@graph":[`, 50) + `{"@type":"NewsArticle","wordCount":500}` + strings.Repeat(`]}`, 50)
	if got := readDeclaredLength([]byte(`<script type="application/ld+json">`+deep+`</script>`), ""); got.Words != 0 {
		t.Errorf("followed nesting past depth %d: %+v", maxLengthDepth, got)
	}
	for _, junk := range []string{"", "<script", `<script type="application/ld+json">`, "\x00\xff<script type=application/ld+json>[[[[", strings.Repeat("<script type=application/ld+json>{}", 5000)} {
		_ = readDeclaredLength([]byte(junk), "")
	}
}

func TestIsPartial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		words int
		d     declaredLength
		want  bool
	}{
		{170, declaredLength{Words: 1273}, true},
		{763, declaredLength{Words: 1273}, true},
		{764, declaredLength{Words: 1273}, false},
		{1100, declaredLength{Words: 1273, Paywalled: true}, false},
		{170, declaredLength{Paywalled: true}, true},
		{170, declaredLength{}, false},
	} {
		if got := isPartial(tc.words, tc.d); got != tc.want {
			t.Errorf("isPartial(%d, %+v) = %t, want %t", tc.words, tc.d, got, tc.want)
		}
	}
}

func TestDropSubscriptionPitch(t *testing.T) {
	t.Parallel()
	story := `<div><p>First paragraph of the story, long enough to be the story.</p><p>Second paragraph, with a <a href="https://example.org/sub/">link to subscribe</a> in the middle of a sentence.</p>`
	for _, tc := range []struct {
		name, markup string
		removed      bool
		gone, kept   []string
	}{
		{"pitch block with a call to action",
			story + `<div><p>Quality journalism is more crucial than ever.</p><p><a href="https://example.org/sub/">SUBSCRIBE NOW</a></p></div></div>`,
			true, []string{"SUBSCRIBE NOW", "more crucial"}, []string{"First paragraph", "link to subscribe"}},
		{"call to action by its words alone",
			story + `<p><a href="https://shop.example/offer">Start your free trial →</a></p></div>`,
			true, []string{"free trial"}, []string{"Second paragraph"}},
		{"call to action by its address alone",
			story + `<p><a href="/membership/?from=story">Members get more</a></p></div>`,
			true, []string{"Members get more"}, []string{"First paragraph"}},
		{"a link inside a sentence stays",
			story + `</div>`, false, nil, []string{"link to subscribe"}},
		{"a long paragraph that is a link stays",
			story + `<p><a href="/sub/">` + strings.Repeat("A long linked passage of the story itself. ", 3) + `</a></p></div>`, false, nil, []string{"A long linked passage"}},
		{"a pitch never takes the story with it",
			`<div><p>One.</p><p>Two.</p><p>Three.</p><p><a href="/subscribe">Subscribe</a></p></div>`,
			true, []string{"Subscribe"}, []string{"One.", "Two.", "Three."}},
		{"a page that is only a pitch is left alone",
			`<p><a href="/subscribe">Subscribe</a></p>`, false, nil, []string{"Subscribe"}},
		{"ordinary links to other stories stay",
			story + `<p><a href="https://example.org/related/story">Related: the fair last year</a></p></div>`, false, nil, []string{"Related: the fair"}},
	} {
		got, removed := dropSubscriptionPitch(tc.markup, "https://example.org/story")
		if removed != tc.removed {
			t.Errorf("%s: removed %t, want %t: %s", tc.name, removed, tc.removed, got)
		}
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

// Whatever the markup, dropping pitches never adds text and never empties
// a story that had text.
func TestDropSubscriptionPitchProperty(t *testing.T) {
	t.Parallel()
	pieces := []string{"<p>", "</p>", "<div>", "</div>", `<a href="/sub/">`, `<a href="/x">`, "</a>", "Subscribe now", "story text ", "<br>", "Sign in", "<section>", "</section>"}
	check := func(picks []uint8) bool {
		var b strings.Builder
		for _, p := range picks {
			b.WriteString(pieces[int(p)%len(pieces)])
		}
		before := readerText(articleHTML(b.String(), "https://example.org/", nil), 64000)
		got, _ := dropSubscriptionPitch(articleHTML(b.String(), "https://example.org/", nil), "https://example.org/")
		after := readerText(got, 64000)
		return len(after) <= len(before) && (strings.TrimSpace(before) == "" || strings.TrimSpace(after) != "")
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
}

func TestFetchOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		article fetchedArticle
		err     error
		want    string
	}{
		{fetchedArticle{}, nil, outcomeWhole},
		{fetchedArticle{Partial: true}, nil, outcomePartial},
		{fetchedArticle{}, &publisherError{Status: 401}, outcomeFailed},
		{fetchedArticle{}, &publisherError{Status: 402}, outcomeFailed},
		{fetchedArticle{}, &publisherError{Status: 403}, outcomeFailed},
		{fetchedArticle{}, &publisherError{Status: 451}, outcomeFailed},
		{fetchedArticle{}, &publisherError{Status: 404}, ""},
		{fetchedArticle{}, &publisherError{Status: 429}, ""},
		{fetchedArticle{}, &publisherError{Status: 503}, ""},
		{fetchedArticle{}, errArticleBlocked, outcomeFailed},
		{fetchedArticle{}, errArticleType, outcomeFailed},
		{fetchedArticle{}, errArticleEmpty, outcomeFailed},
		{fetchedArticle{}, fmt.Errorf("%w: x", errArticleParse), outcomeFailed},
		{fetchedArticle{}, errArticleTooLarge, ""},
		{fetchedArticle{}, errors.New("dial tcp: connection refused"), ""},
	} {
		if got := fetchOutcome(tc.article, tc.err); got != tc.want {
			t.Errorf("fetchOutcome(%+v, %v) = %q, want %q", tc.article, tc.err, got, tc.want)
		}
	}
}

func TestSourceFetchLabel(t *testing.T) {
	t.Parallel()
	for results, want := range map[string]string{
		"": "", "p": "", "x": "", "pp": sourceSendsOpenings, "xx": sourceRefusesFetch, "xp": sourceSendsOpenings,
		"ppw": "", "ppwp": "", "wpppp": sourceSendsOpenings, "pxpxp": sourceSendsOpenings, "xxxxx": sourceRefusesFetch,
		"pwxx": sourceRefusesFetch, "xxwpw": "",
	} {
		if got := sourceFetchLabel(results); got != want {
			t.Errorf("sourceFetchLabel(%q) = %q, want %q", results, got, want)
		}
	}
}

func TestRecordArticleOutcomeKeepsTheLastFew(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := testSource(t, s, 2, "outcome-source", false)
	results := func() string {
		t.Helper()
		var r string
		if err := s.DB.QueryRow("SELECT article_results FROM feeds WHERE id=?", feed.ID).Scan(&r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, outcome := range []string{"w", "", "p", "p", "x", "p", "p", ""} {
		if err := s.recordArticleOutcome(t.Context(), feed.ID, outcome, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if got := results(); got != "ppxpp" {
		t.Fatalf("recent outcomes %q, want the last five recorded", got)
	}
	// The column refuses anything but outcome letters, or too many.
	for _, bad := range []string{"z", "wwwwww", "w'", "\x00"} {
		if _, err := s.DB.Exec("UPDATE feeds SET article_results=? WHERE id=?", bad, feed.ID); err == nil {
			t.Errorf("stored %q as recent outcomes", bad)
		}
	}
}

func TestPartialStoriesOnTheStoryPageAndShelves(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := testSource(t, h.store, 2, "metered-source", false)
	id := entryID(t, h.store, feed)
	path := fmt.Sprintf("/story/%d", id)
	page := openingPage("1273", 3, true)
	status := 0
	h.app.Fetcher = pageFetcher(&page, &status)
	if w := h.request(2, "POST", path+"/fetch", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("fetch = %d", w.Code)
	}
	body := h.request(2, "GET", path, nil).Body.String()
	for _, want := range []string{`<aside class="story-partial"`, "This is only the opening", "of the story’s 1,273 words", "Read the rest on example.org"} {
		if !strings.Contains(body, want) {
			t.Errorf("the story page lacks %q", want)
		}
	}
	if strings.Contains(body, "SUBSCRIBE NOW") {
		t.Error("the pitch reached the story page")
	}
	// One partial fetch is not yet a pattern; a second labels the source.
	shelf := func() string { return h.request(2, "GET", "/?view=all", nil).Body.String() }
	if strings.Contains(shelf(), "source-fetch-badge") {
		t.Fatal("one partial story labeled its source")
	}
	if w := h.request(2, "POST", path+"/fetch", nil); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if got := shelf(); !strings.Contains(got, `<span class="source-fetch-badge" title="This publisher sends only the opening of full stories. The rest is on its site.">Opening only</span>`) {
		t.Fatal("the shelf does not mark stories from a source that sends only openings")
	}
	if src := h.request(2, "GET", fmt.Sprintf("/source/%d", feed.ID), nil).Body.String(); !strings.Contains(src, "Sends only openings.") {
		t.Error("the source page does not explain its label")
	}
	if other := h.request(3, "GET", path, nil); other.Code == http.StatusOK && strings.Contains(other.Body.String(), "This is only the opening") {
		t.Error("another member saw this member's partial copy")
	}
	// A whole story clears the label and the notice.
	page = openingPage("110", 3, false)
	if w := h.request(2, "POST", path+"/fetch", nil); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if strings.Contains(shelf(), "source-fetch-badge") || strings.Contains(h.request(2, "GET", path, nil).Body.String(), "story-partial") {
		t.Error("a whole story did not clear the label and the notice")
	}
	// Refusals label the source too; then Read here skips the wait for a
	// day, and the story page says Tidings will try again.
	status = http.StatusForbidden
	for range 2 {
		h.request(2, "POST", path+"/fetch", nil)
	}
	if !strings.Contains(shelf(), ">Summary only</span>") {
		t.Fatal("the shelf does not mark stories from a source that refuses fetches")
	}
	if _, err := h.store.DB.Exec("DELETE FROM article_copies"); err != nil {
		t.Fatal(err)
	}
	story := h.request(2, "GET", path, nil).Body.String()
	if !strings.Contains(story, "This is the feed’s summary") || !strings.Contains(story, "refused recent full-story fetches") ||
		!strings.Contains(story, "Tidings tries again by itself once a day") || !strings.Contains(story, `<button class="button secondary">Get full story</button>`) {
		t.Error("the story page does not say the summary is all there is")
	}
	if h.request(2, "POST", "/account/auto-fetch", url.Values{"enabled": {"true"}}).Code != http.StatusSeeOther {
		t.Fatal("could not turn on automatic fetching")
	}
	before := h.store.DB.QueryRow("SELECT article_results FROM feeds WHERE id=?", feed.ID)
	var was string
	if err := before.Scan(&was); err != nil {
		t.Fatal(err)
	}
	if w := h.request(2, "POST", path+"/read", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != path {
		t.Fatalf("Read here waited for a refusal: %d %q", w.Code, w.Header().Get("Location"))
	}
	var now string
	if err := h.store.DB.QueryRow("SELECT article_results FROM feeds WHERE id=?", feed.ID).Scan(&now); err != nil || now != was {
		t.Errorf("Read here fetched anyway: %q then %q", was, now)
	}
	tried := func() int64 {
		t.Helper()
		var at int64
		if err := h.store.DB.QueryRow("SELECT article_tried FROM feeds WHERE id=?", feed.ID).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	age := func(d time.Duration) {
		t.Helper()
		if _, err := h.store.DB.Exec("UPDATE feeds SET article_tried=? WHERE id=?", time.Now().Add(-d).Unix(), feed.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Just under a day later Read here still skips; a day later it tries,
	// and a refusal keeps the label and restarts the day.
	age(refusedRetry - time.Minute)
	before24 := tried()
	h.request(2, "POST", path+"/read", nil)
	if tried() != before24 {
		t.Error("Read here retried a refusing source within the day")
	}
	age(refusedRetry + time.Minute)
	h.request(2, "POST", path+"/read", nil)
	if at := tried(); time.Since(time.Unix(at, 0)) > time.Minute || !strings.Contains(shelf(), ">Summary only</span>") {
		t.Fatalf("a day later Read here did not retry, or a refusal cleared the label: tried %v ago", time.Since(time.Unix(at, 0)))
	}
	// The publisher recovers: the next day's Read here gets the whole story
	// and the label clears without anyone pressing Get full story.
	status = http.StatusOK
	page = openingPage("110", 3, false)
	age(refusedRetry + time.Minute)
	if w := h.request(2, "POST", path+"/read", nil); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if strings.Contains(shelf(), "source-fetch-badge") {
		t.Error("a recovered publisher kept its Summary only label")
	}
}

func TestAutoFetchSkipped(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := testSource(t, s, 2, "skip-rule", false)
	now := time.Now()
	for _, tc := range []struct {
		results string
		ago     time.Duration
		want    bool
	}{
		{"xx", time.Hour, true},
		{"xx", refusedRetry - time.Second, true},
		{"xx", refusedRetry + time.Second, false},
		{"pp", time.Hour, false},
		{"x", time.Hour, false},
		{"xxw", time.Hour, false},
		{"", 0, false},
	} {
		if _, err := s.DB.Exec("UPDATE feeds SET article_results=?,article_tried=? WHERE id=?", tc.results, now.Add(-tc.ago).Unix(), feed.ID); err != nil {
			t.Fatal(err)
		}
		if got, err := s.autoFetchSkipped(t.Context(), feed.ID, now); err != nil || got != tc.want {
			t.Errorf("%q tried %v ago: skipped %v, want %v (%v)", tc.results, tc.ago, got, tc.want, err)
		}
	}
	if _, err := s.autoFetchSkipped(t.Context(), 999999, now); err == nil {
		t.Error("a missing source was not an error")
	}
	if _, err := s.DB.Exec("UPDATE feeds SET article_tried=-1 WHERE id=?", feed.ID); err == nil {
		t.Error("article_tried accepted a negative time")
	}
}

func TestFeedSummaryNoticeOnlyForShortCopies(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := testSource(t, h.store, 2, "summary-source", false)
	id := entryID(t, h.store, feed)
	path := fmt.Sprintf("/story/%d", id)
	// A short post that ends as a whole post is not called a summary.
	if strings.Contains(h.request(2, "GET", path, nil).Body.String(), "story-partial") {
		t.Fatal("a short complete post was marked as the feed's summary")
	}
	cut := "Officials met on Thursday to go over the figures again, and the people who live nearby… Continue reading"
	if _, err := h.store.DB.Exec("UPDATE entries SET body=?,body_html=? WHERE id=?", cut, "<p>"+cut+"</p>", id); err != nil {
		t.Fatal(err)
	}
	body := h.request(2, "GET", path, nil).Body.String()
	if !strings.Contains(body, "This is the feed’s summary") || !strings.Contains(body, `<button class="button">Get full story</button>`) {
		t.Fatal("a cut-off feed copy is not marked as the feed's summary")
	}
	long := "<p>" + strings.Repeat("Full text from a feed that sends whole stories. ", 40) + "</p>"
	if _, err := h.store.DB.Exec("UPDATE entries SET body=?,body_html=? WHERE id=?", long, long, id); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.request(2, "GET", path, nil).Body.String(), "story-partial") {
		t.Error("a feed that sends whole stories was marked as a summary")
	}
}

func TestPartialCopyMigrationAndRegroup(t *testing.T) {
	t.Parallel()
	s, ids := groupingFixture(t, peacekeeperStories...)
	reopen := func(version string) *Store {
		t.Helper()
		if _, err := s.DB.Exec("DELETE FROM story_variants; PRAGMA user_version=" + version); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		upgraded, err := OpenStore(s.Directory)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = upgraded.Close() })
		return upgraded
	}
	s = reopen("27")
	if storyGroupOf(t, s, ids["second"]) != storyGroupOf(t, s, ids["first"]) {
		t.Fatal("upgrading from schema 27 did not regroup with the new matcher")
	}
	for table, columns := range map[string][]string{"article_copies": {"partial", "declared_words"}, "feeds": {"article_results", "article_tried"}} {
		for _, column := range columns {
			var n int
			if err := s.DB.QueryRow("SELECT count(*) FROM pragma_table_info(?) WHERE name=?", table, column).Scan(&n); err != nil || n != 1 {
				t.Errorf("%s.%s missing after upgrade: %v", table, column, err)
			}
		}
	}
	s = reopen(fmt.Sprint(currentSchema))
	var groups int
	if err := s.DB.QueryRow("SELECT count(*) FROM story_variants").Scan(&groups); err != nil || groups != 0 {
		t.Fatalf("opening a current store regrouped again: %d rows, %v", groups, err)
	}
	if _, err := s.DB.Exec("INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched,partial) VALUES(2,?,'x','',0,2)", ids["first"]); err == nil {
		t.Error("partial accepted a value other than 0 or 1")
	}
}

func TestPartialFlagSurvivesExportAndRestore(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := testSource(t, h.store, 2, "export-partial", false)
	id := entryID(t, h.store, feed)
	if err := h.store.saveArticleCopy(t.Context(), 2, id, fetchedArticle{Text: "The opening.", HTML: "<p>The opening.</p>", Partial: true, DeclaredWords: 900}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("UPDATE states SET saved=1 WHERE user_id=2 AND entry_id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("INSERT INTO states(user_id,entry_id,saved) VALUES(2,?,1) ON CONFLICT(user_id,entry_id) DO UPDATE SET saved=1", id); err != nil {
		t.Fatal(err)
	}
	e, err := h.store.Entry(t.Context(), 2, id)
	if err != nil || !e.PartialStory || e.DeclaredWords != 900 {
		t.Fatalf("the story lost its partial flag: %+v %v", e, err)
	}
	// A whole copy saved with a stray word count keeps none.
	if err := h.store.saveArticleCopy(t.Context(), 2, id, fetchedArticle{Text: "All of it.", DeclaredWords: 900}); err != nil {
		t.Fatal(err)
	}
	if e, _ := h.store.Entry(t.Context(), 2, id); e.PartialStory || e.DeclaredWords != 0 {
		t.Fatalf("a whole copy kept the partial flag: %+v", e)
	}
}
