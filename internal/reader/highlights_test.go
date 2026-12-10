// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/quick"
	"time"
)

const highlightArticle = `<h2>Garden notes</h2><p>The first frost arrived early this year, and the  tomatoes
were not ready.</p><p>Gardeners in the valley say <em>patience</em> is the only tool that never breaks.</p><ul>
<li>Cover the beds</li>
<li>Water in the morning</li>
</ul><p>Use &lt;script&gt; tags carefully.</p>`

// highlightFixture gives alice (2) a saved story with a rich body.
func highlightFixture(t *testing.T) (*harness, int64) {
	t.Helper()
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "garden-notes", false)
	applyRepeatStories(t, h.store, feed, Entry{Key: "frost", Title: "An early frost", URL: "https://example.org/story/frost", Body: readerText(highlightArticle, 64000), BodyHTML: highlightArticle, Published: time.Now().Unix()})
	id := repeatID(t, h.store, feed, "frost")
	if err := h.store.SetState(t.Context(), 2, id, "saved", true); err != nil {
		t.Fatal(err)
	}
	return h, id
}

func addHighlightForm(quote, note string) url.Values {
	return url.Values{"quote": {quote}, "note": {note}}
}

func TestHighlightsThroughRouter(t *testing.T) {
	t.Parallel()
	h, story := highlightFixture(t)
	path := fmt.Sprintf("/story/%d", story)
	page := h.request(2, http.MethodGet, path, nil).Body.String()
	if !strings.Contains(page, "Highlight a passage") || !strings.Contains(page, `src="/static/highlights.js"`) || !strings.Contains(page, "data-highlight-root") {
		t.Fatal("saved story did not offer highlighting")
	}
	form := addHighlightForm("the  tomatoes\n were not ready", `<img src=x onerror=alert(1)> remember the cloches`)
	form.Set("prefix", "first frost arrived early this year, and")
	form.Set("return_to", path+"?return_to=%2Fhighlights")
	w := h.request(2, http.MethodPost, path+"/highlights", form)
	location := w.Header().Get("Location")
	match := regexp.MustCompile(`^/story/\d+\?return_to=%2Fhighlights#highlight-(\d+)$`).FindStringSubmatch(location)
	if w.Code != http.StatusSeeOther || match == nil {
		t.Fatalf("create returned %d to %q", w.Code, location)
	}
	id := match[1]
	page = h.request(2, http.MethodGet, path, nil).Body.String()
	if !strings.Contains(page, `<span class="highlight-anchor" id="highlight-`+id+`"></span><mark class="highlight" data-highlight="`+id+`">the  tomatoes
were not ready</mark>`) {
		t.Fatalf("highlight was not marked in the reading copy:\n%s", page)
	}
	if strings.Contains(page, "<img src=x") || !strings.Contains(page, "&lt;img src=x onerror=alert(1)&gt; remember the cloches") {
		t.Fatal("highlight note was not escaped")
	}
	if !strings.Contains(page, `href="#highlight-`+id+`"`) {
		t.Fatal("highlight list did not link to the passage")
	}
	listing := h.request(2, http.MethodGet, "/highlights", nil).Body.String()
	if !strings.Contains(listing, "An early frost") || !strings.Contains(listing, "the tomatoes were not ready") || !strings.Contains(listing, "remember the cloches") {
		t.Fatal("Highlights view did not list the passage and note")
	}
	if w := h.request(2, http.MethodPost, "/highlights/"+id+"/note", url.Values{"note": {"Plant garlic\nin October"}, "return_to": {path}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != path+"#highlight-"+id {
		t.Fatalf("note edit returned %d to %q", w.Code, w.Header().Get("Location"))
	}
	if page := h.request(2, http.MethodGet, path, nil).Body.String(); !strings.Contains(page, "Plant garlic\nin October") {
		t.Fatal("edited note not shown")
	}
	if w := h.request(2, http.MethodPost, "/highlights/"+id+"/delete", url.Values{"return_to": {"/highlights"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/highlights" {
		t.Fatalf("delete returned %d", w.Code)
	}
	if page := h.request(2, http.MethodGet, path, nil).Body.String(); strings.Contains(page, "<mark") {
		t.Fatal("deleted highlight still marked")
	}
}

func TestHighlightAcrossElementsAndEscapedText(t *testing.T) {
	t.Parallel()
	h, story := highlightFixture(t)
	for _, quote := range []string{"never breaks. Cover the beds Water", "Use <script> tags", "say patience is"} {
		if w := h.request(2, http.MethodPost, fmt.Sprintf("/story/%d/highlights", story), addHighlightForm(quote, "")); w.Code != http.StatusSeeOther {
			t.Fatalf("%q returned %d", quote, w.Code)
		}
	}
	page := h.request(2, http.MethodGet, fmt.Sprintf("/story/%d", story), nil).Body.String()
	if strings.Contains(page, "<script> tags") || !strings.Contains(page, `">Use &lt;script&gt; tags</mark>`) {
		t.Fatal("escaped article text was not kept escaped inside a mark")
	}
	if !strings.Contains(page, `<li><mark class="highlight"`) || !strings.Contains(page, `<em><mark class="highlight"`) {
		t.Fatal("highlight across elements was not split per element")
	}
	if strings.Contains(page, "<ul><mark") {
		t.Fatal("whitespace between list items was marked")
	}
}

func TestHighlightRejectsAdversarialInput(t *testing.T) {
	t.Parallel()
	h, story := highlightFixture(t)
	path := fmt.Sprintf("/story/%d/highlights", story)
	cases := []struct {
		name string
		form url.Values
		code int
	}{
		{"missing quote", url.Values{}, 400},
		{"blank quote", addHighlightForm(" \n\t ", ""), 400},
		{"outside the text", addHighlightForm("words that never appear", ""), 400},
		{"markup instead of text", addHighlightForm("<p>The first frost", ""), 400},
		{"too long", addHighlightForm(strings.Repeat("a", maxHighlightQuote+1), ""), 400},
		{"megabyte quote", addHighlightForm(strings.Repeat("frost ", 200000), ""), 400},
		{"invalid UTF-8", addHighlightForm("first \xff frost", ""), 400},
		{"huge note", addHighlightForm("first frost", strings.Repeat("n", maxHighlightNote+1)), 400},
		{"two quotes", url.Values{"quote": {"first frost", "tomatoes"}}, 400},
		{"forged token", url.Values{"quote": {"first frost"}, "csrf": {"forged"}}, 403},
		{"missing token", url.Values{"quote": {"first frost"}, "csrf": {""}}, 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if w := h.request(2, http.MethodPost, path, tc.form); w.Code != tc.code {
				t.Fatalf("status %d, want %d", w.Code, tc.code)
			}
		})
	}
	if body := h.request(2, http.MethodPost, path, addHighlightForm("words that never appear", "")).Body.String(); !strings.Contains(body, "that passage is not in this story") {
		t.Fatal("a passage outside the text was not explained")
	}
	// Oversized client context is bounded rather than stored.
	form := addHighlightForm("first frost", "")
	form.Set("prefix", strings.Repeat("p", 10000))
	form.Set("suffix", "\xff")
	if w := h.request(2, http.MethodPost, path, form); w.Code != http.StatusSeeOther {
		t.Fatalf("oversized context returned %d", w.Code)
	}
	if err := h.store.SetState(t.Context(), 2, story, "saved", false); err != nil {
		t.Fatal(err)
	}
	if w := h.request(2, http.MethodPost, path, addHighlightForm("tomatoes", "")); w.Code != http.StatusBadRequest {
		t.Fatalf("unsaved story accepted a highlight: %d", w.Code)
	}
	if w := h.request(3, http.MethodPost, path, addHighlightForm("tomatoes", "")); w.Code != http.StatusNotFound {
		t.Fatalf("unreadable story accepted a highlight: %d", w.Code)
	}
	if w := h.request(2, http.MethodPost, "/story/999999/highlights", addHighlightForm("tomatoes", "")); w.Code != http.StatusNotFound {
		t.Fatal("missing story accepted a highlight")
	}
	var n int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM highlights").Scan(&n); err != nil || n != 1 {
		t.Fatalf("rejected highlights were stored: %d", n)
	}
	var prefix, suffix string
	if err := h.store.DB.QueryRow("SELECT prefix,suffix FROM highlights").Scan(&prefix, &suffix); err != nil || prefix != "Garden notesThe" || !strings.HasPrefix(suffix, "arrived early") {
		t.Fatalf("stored context was not rebuilt from the article: %q %q %v", prefix, suffix, err)
	}
}

func TestHighlightOwnership(t *testing.T) {
	t.Parallel()
	h, story := highlightFixture(t)
	if _, err := h.store.createHighlight(t.Context(), 2, story, textAnchor{Quote: "patience"}, "alice's private thought", time.Now()); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := h.store.DB.QueryRow("SELECT id FROM highlights").Scan(&id); err != nil {
		t.Fatal(err)
	}
	// Bob can open the same story through a share and save it.
	if err := h.store.shareStory(t.Context(), 2, story, []int64{3}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetState(t.Context(), 3, story, "saved", true); err != nil {
		t.Fatal(err)
	}
	page := h.request(3, http.MethodGet, fmt.Sprintf("/story/%d", story), nil).Body.String()
	if strings.Contains(page, "alice's private thought") || strings.Contains(page, "<mark") {
		t.Fatal("another member's highlight appeared on a shared story")
	}
	if listing := h.request(3, http.MethodGet, "/highlights", nil).Body.String(); strings.Contains(listing, "patience") {
		t.Fatal("another member's highlight appeared in Highlights")
	}
	for _, action := range []string{"note", "delete", "move"} {
		if w := h.request(3, http.MethodPost, fmt.Sprintf("/highlights/%d/%s", id, action), url.Values{"note": {"mine now"}}); w.Code != http.StatusNotFound {
			t.Fatalf("another member could %s a highlight: %d", action, w.Code)
		}
	}
	if err := h.store.updateHighlightNote(t.Context(), 3, id, "mine", time.Now()); err == nil {
		t.Fatal("store updated another member's highlight")
	}
	if err := h.store.deleteHighlight(t.Context(), 3, id); err == nil {
		t.Fatal("store deleted another member's highlight")
	}
	var note string
	if err := h.store.DB.QueryRow("SELECT note FROM highlights WHERE id=?", id).Scan(&note); err != nil || note != "alice's private thought" {
		t.Fatal("highlight changed")
	}
	if w := h.request(2, http.MethodPost, fmt.Sprintf("/highlights/%d/note", id), url.Values{"note": {strings.Repeat("x", maxHighlightNote+1)}}); w.Code != http.StatusBadRequest {
		t.Fatal("oversized note edit accepted")
	}
	if w := h.request(2, http.MethodPost, fmt.Sprintf("/highlights/%d/note", id), url.Values{}); w.Code != http.StatusBadRequest {
		t.Fatal("note edit without a note accepted")
	}
	// Removing the member removes their highlights.
	if err := h.store.ManageMember(t.Context(), 1, 2, "remove", "alice", testPassword); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM highlights").Scan(&n); err != nil || n != 0 {
		t.Fatal("removed member's highlights remained")
	}
}

func TestOrphanedHighlightsAreListedNotLost(t *testing.T) {
	t.Parallel()
	h, story := highlightFixture(t)
	if _, err := h.store.createHighlight(t.Context(), 2, story, textAnchor{Quote: "patience is the only tool"}, "keep this", time.Now()); err != nil {
		t.Fatal(err)
	}
	setBody := func(body string) {
		t.Helper()
		if _, err := h.store.DB.Exec("UPDATE entries SET body_html=? WHERE id=?", body, story); err != nil {
			t.Fatal(err)
		}
	}
	// A re-render with different markup and wrapping keeps the anchor.
	setBody("<div><p>Gardeners in the valley say\n<strong>patience</strong>\n\nis   the only\ntool that never breaks.</p></div>")
	page := h.request(2, http.MethodGet, fmt.Sprintf("/story/%d", story), nil).Body.String()
	if !strings.Contains(page, `<mark class="highlight"`) || strings.Contains(page, "Not found in the current text") {
		t.Fatal("highlight lost after a minor re-render")
	}
	// Changed words orphan the highlight; it is listed, not dropped.
	setBody("<p>The article was rewritten entirely.</p>")
	page = h.request(2, http.MethodGet, fmt.Sprintf("/story/%d", story), nil).Body.String()
	if strings.Contains(page, "<mark") || !strings.Contains(page, "Not found in the current text of this story") || !strings.Contains(page, "keep this") {
		t.Fatal("orphaned highlight was not listed")
	}
	if listing := h.request(2, http.MethodGet, "/highlights", nil).Body.String(); !strings.Contains(listing, "Not found in the current text.") {
		t.Fatal("Highlights view did not mark the orphan")
	}
	// A story that leaves the reader's shelves keeps its highlights listed.
	if err := h.store.SetState(t.Context(), 2, story, "saved", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("DELETE FROM subscriptions WHERE user_id=2"); err != nil {
		t.Fatal(err)
	}
	listing := h.request(2, http.MethodGet, "/highlights", nil).Body.String()
	if !strings.Contains(listing, "No longer on your shelves") || !strings.Contains(listing, "patience is the only tool") {
		t.Fatal("highlights on an unavailable story were not listed")
	}
	if strings.Contains(listing, fmt.Sprintf(`href="/story/%d`, story)) {
		t.Fatal("Highlights linked to an unreadable story")
	}
}

func TestHighlightLimitsHoldUnderConcurrency(t *testing.T) {
	t.Parallel()
	h, story := highlightFixture(t)
	for i := range maxHighlightsPerStory - 1 {
		if _, err := h.store.DB.Exec("INSERT INTO highlights(user_id,entry_id,quote,created,updated) VALUES(2,?,?,1,1)", story, fmt.Sprint("filler ", i)); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := h.store.createHighlight(context.Background(), 2, story, textAnchor{Quote: "first frost"}, "", time.Now())
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	succeeded := 0
	for err := range errs {
		if err == nil {
			succeeded++
		} else if err != errHighlightLimit {
			t.Fatal(err)
		}
	}
	var n int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM highlights WHERE user_id=2").Scan(&n); err != nil || n != maxHighlightsPerStory || succeeded != 1 {
		t.Fatalf("limit not held: %d stored, %d succeeded", n, succeeded)
	}
}

func TestHighlightRoutes(t *testing.T) {
	t.Parallel()
	h, _ := highlightFixture(t)
	for _, path := range []string{"/highlights", "/highlights?page=2"} {
		if w := h.request(2, http.MethodGet, path, nil); w.Code != http.StatusOK {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		if w := h.request(0, http.MethodGet, path, nil); w.Code != http.StatusSeeOther {
			t.Fatalf("%s was public", path)
		}
	}
	if w := h.request(2, http.MethodGet, "/highlights?page=-4", nil); w.Code != http.StatusBadRequest {
		t.Fatal("negative page accepted")
	}
	for _, path := range []string{"/story/1/highlights", "/highlights/1/note", "/highlights/1/delete"} {
		if w := h.request(2, http.MethodPost, path, url.Values{"csrf": {"forged"}}); w.Code != http.StatusForbidden {
			t.Fatalf("%s bypassed CSRF: %d", path, w.Code)
		}
	}
	if w := h.request(2, http.MethodGet, "/highlights/1/note", nil); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET changed a highlight route: %d", w.Code)
	}
}

func TestHighlightsInReadingPack(t *testing.T) {
	t.Parallel()
	h, story := highlightFixture(t)
	if _, err := h.store.createHighlight(t.Context(), 2, story, textAnchor{Quote: "patience is the only tool"}, "Note with <b>markup</b> & more\nsecond line", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("INSERT INTO highlights(user_id,entry_id,quote,note,created,updated) VALUES(2,?,'a passage from an older version','old note',1,1)", story); err != nil {
		t.Fatal(err)
	}
	// Bob's highlight on the same story never enters Alice's pack.
	if _, err := h.store.DB.Exec("INSERT INTO highlights(user_id,entry_id,quote,note,created,updated) VALUES(3,?,'tomatoes','bob only',1,1)", story); err != nil {
		t.Fatal(err)
	}
	w := h.request(2, http.MethodPost, "/account/reading-pack", url.Values{"story": {fmt.Sprint(story)}})
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	chapter := decodeTestReadingPack(t, w.Body.Bytes())["EPUB/story-1.xhtml"]
	for _, want := range []string{`<span id="highlight-1"></span><mark class="highlight">patience is the only tool</mark>`, `<h2>Highlights and notes</h2>`, `<a href="#highlight-1">patience is the only tool</a>`, `Note with &lt;b&gt;markup&lt;/b&gt; &amp; more<br/>second line`, `Not found in this copy of the story.`, `mark.highlight`} {
		if !strings.Contains(chapter, want) {
			t.Fatalf("reading pack chapter lacks %q:\n%s", want, chapter)
		}
	}
	if strings.Contains(chapter, "bob only") {
		t.Fatal("another member's note entered the reading pack")
	}
}

func TestHighlightsExportAndRestore(t *testing.T) {
	t.Parallel()
	h, story := highlightFixture(t)
	if _, err := h.store.createHighlight(t.Context(), 2, story, textAnchor{Quote: "Water in the morning"}, "before work", time.Now()); err != nil {
		t.Fatal(err)
	}
	data, err := h.store.Export(t.Context(), User{ID: 2, Username: "alice"})
	if err != nil || len(data.Highlights) != 1 || data.Highlights[0].Quote != "Water in the morning" || data.Highlights[0].Note != "before work" {
		t.Fatalf("export lacked the highlight: %+v %v", data.Highlights, err)
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeExport(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.store.RestorePersonal(t.Context(), User{ID: 3}, decoded); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var note string
	if err := h.store.DB.QueryRow("SELECT count(*),max(note) FROM highlights WHERE user_id=3 AND entry_id=?", story).Scan(&n, &note); err != nil || n != 1 || note != "before work" {
		t.Fatalf("restore attached %d highlights (%q): %v", n, note, err)
	}
	if page := h.request(3, http.MethodGet, fmt.Sprintf("/story/%d", story), nil).Body.String(); !strings.Contains(page, `<mark class="highlight"`) {
		t.Fatal("restored highlight not shown")
	}
	for _, mutate := range []func(*Export){
		func(e *Export) { e.Highlights[0].FeedID = 999999 },
		func(e *Export) { e.Highlights[0].Quote = strings.Repeat("q", maxHighlightQuote+1) },
		func(e *Export) { e.Highlights[0].Note = strings.Repeat("n", maxHighlightNote+1) },
		func(e *Export) { e.Highlights[0].Prefix = strings.Repeat("p", maxHighlightContext+1) },
		func(e *Export) { e.Highlights[0].Quote = " " },
		func(e *Export) { e.Highlights[0].Key = "" },
		func(e *Export) { e.Highlights[0].Updated = e.Highlights[0].Created - 1 },
	} {
		bad, _ := DecodeExport(encoded)
		mutate(&bad)
		if err := validateExport(bad); err == nil {
			t.Fatal("invalid highlight import accepted")
		}
	}
}

func TestHighlightMigrationFromSchema19(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	if _, err := s.DB.Exec(dropSavedSearch + "DROP TABLE highlights; PRAGMA user_version=19"); err != nil {
		t.Fatal(err)
	}
	dir := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var version, tables int
	if err := upgraded.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchema {
		t.Fatal(version, err)
	}
	if err := upgraded.DB.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='highlights'").Scan(&tables); err != nil || tables != 1 {
		t.Fatal("highlights table missing")
	}
	feed := testSource(t, upgraded, 2, "after-highlights", false)
	entry := entryID(t, upgraded, feed)
	for _, bad := range []string{
		fmt.Sprintf("INSERT INTO highlights(user_id,entry_id,quote,created,updated) VALUES(2,%d,'',1,1)", entry),
		fmt.Sprintf("INSERT INTO highlights(user_id,entry_id,quote,note,created,updated) VALUES(2,%d,'q','%s',1,1)", entry, strings.Repeat("n", 1001)),
		fmt.Sprintf("INSERT INTO highlights(user_id,entry_id,quote,prefix,created,updated) VALUES(2,%d,'q','%s',1,1)", entry, strings.Repeat("p", 65)),
		fmt.Sprintf("INSERT INTO highlights(user_id,entry_id,quote,created,updated) VALUES(2,%d,'q',5,4)", entry),
		"INSERT INTO highlights(user_id,entry_id,quote,created,updated) VALUES(2,999999,'q',1,1)",
	} {
		if _, err := upgraded.DB.Exec(bad); err == nil {
			t.Fatalf("schema accepted %s", bad)
		}
	}
}

func TestRestoredStoryKeepsHighlightsWhenPublisherReturns(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "restored-highlight", false)
	restored := recommendationStory(t, s, feed.ID, 2, "Restored copy", time.Now())
	if _, err := s.DB.Exec("UPDATE entries SET original_key='canon',url='https://example.org/story/canon' WHERE id=?", restored); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO states(user_id,entry_id,saved) VALUES(2,?,1)", restored); err != nil {
		t.Fatal(err)
	}
	if _, err := s.createHighlight(t.Context(), 2, restored, textAnchor{Quote: "useful idea"}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	applyRepeatStories(t, s, feed, repeatStory("canon", "Restored copy", time.Now().Unix()))
	var n int
	if err := s.DB.QueryRow("SELECT count(*) FROM highlights WHERE entry_id=?", repeatID(t, s, feed, "canon")).Scan(&n); err != nil || n != 1 {
		t.Fatal("highlight did not move to the publisher's entry")
	}
}

// randomArticle builds paragraphs of words with irregular whitespace.
func randomArticle(r *rand.Rand) []string {
	words := strings.Fields("river stone lantern quiet meadow ember willow harbor tide orchard pebble cedar morning letter garden bridge kettle sparrow")
	var paragraphs []string
	for range 2 + r.IntN(5) {
		var b strings.Builder
		for i := range 5 + r.IntN(30) {
			if i > 0 {
				b.WriteString([]string{" ", "  ", "\n", " \t"}[r.IntN(4)])
			}
			b.WriteString(words[r.IntN(len(words))])
			if r.IntN(9) == 0 {
				fmt.Fprint(&b, r.IntN(1000))
			}
		}
		paragraphs = append(paragraphs, b.String())
	}
	return paragraphs
}

func TestHighlightAnchoringRoundTripsProperty(t *testing.T) {
	t.Parallel()
	property := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		paragraphs := randomArticle(r)
		html := "<p>" + strings.Join(paragraphs, "</p>\n<p>") + "</p>"
		text := articleText(html)
		start := r.IntN(len(text))
		end := start + 1 + r.IntN(min(200, len(text)-start))
		if strings.TrimFunc(string(text[start:end]), ignorable) == "" {
			return true
		}
		anchor := canonicalAnchor(text, textSpan{Start: start, End: end, Found: true})
		// Re-render: different block markup, wrapping and inline elements.
		rerendered := "<div>" + strings.ReplaceAll(strings.Join(paragraphs, "\n\n<br>"), " ", "\n ") + "</div>"
		for _, candidate := range []string{html, rerendered} {
			again := articleText(candidate)
			span := locateQuote(again, anchor)
			if !span.Found {
				return false
			}
			if string(squeezeString(string(again[span.Start:span.End]), false)) != string(squeezeString(anchor.Quote, false)) {
				return false
			}
		}
		// In the original, the located span covers the selected words.
		span := locateQuote(text, anchor)
		got := squeezeString(string(text[span.Start:span.End]), false)
		want := squeezeString(string(text[start:end]), false)
		if string(got) != string(want) {
			return false
		}
		if strings.Count(string(squeezeString(string(text), false)), string(squeezeString(anchor.Prefix+anchor.Quote+anchor.Suffix, false))) == 1 {
			kept, _ := squeeze(text[:start], false)
			keptSpan, _ := squeeze(text[:span.Start], false)
			if len(kept) != len(keptSpan) {
				return false
			}
		}
		return true
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
}

func TestMarkingPreservesArticleTextProperty(t *testing.T) {
	t.Parallel()
	property := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 7))
		paragraphs := randomArticle(r)
		html := "<h2>Title</h2><p>" + strings.Join(paragraphs, "</p><ul><li>item</li></ul><p><em>") + "</em></p>"
		rendered := articleHTML(html, "https://example.org/", nil)
		text := articleText(rendered)
		var anchors []textAnchor
		var ids []int64
		for i := range 1 + r.IntN(5) {
			start := r.IntN(len(text))
			end := min(len(text), start+1+r.IntN(80))
			anchors = append(anchors, canonicalAnchor(text, textSpan{Start: start, End: end, Found: true}))
			ids = append(ids, int64(i+1))
		}
		anchors = append(anchors, textAnchor{Quote: "absent words xyzzy"})
		ids = append(ids, 99)
		marked, found := markArticle(rendered, anchors, ids)
		if string(articleText(marked)) != string(text) || found[len(found)-1] {
			return false
		}
		for i, ok := range found[:len(found)-1] {
			if strings.TrimFunc(anchors[i].Quote, ignorable) != "" && !ok {
				return false
			}
			if ok != strings.Contains(marked, `id="highlight-`+fmt.Sprint(ids[i])+`"`) {
				return false
			}
		}
		// Marking is idempotent on text and never introduces scripts.
		again, _ := markArticle(marked, anchors, ids)
		return string(articleText(again)) == string(text) && !strings.Contains(marked, "<script")
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 300}); err != nil {
		t.Fatal(err)
	}
}

func TestMarkingTopLevelTextAndPlainArticles(t *testing.T) {
	t.Parallel()
	for _, rendered := range []string{
		"Plain feed text with no markup at all.",
		string(renderArticle(Entry{Body: "Plain feed text with no markup at all."}, false)),
		"Lead text <b>no markup</b> trailing text with no markup at all.",
	} {
		marked, found := markArticle(rendered, []textAnchor{{Quote: "no markup at all"}}, []int64{4})
		if !found[0] || !strings.Contains(marked, `<mark class="highlight" data-highlight="4">no markup at all</mark>`) || string(articleText(marked)) != string(articleText(rendered)) {
			t.Fatalf("top-level text was not marked: %q -> %q", rendered, marked)
		}
	}
}

func TestLocateQuoteEdgeCases(t *testing.T) {
	t.Parallel()
	text := []rune("one two three. one two four. ONE TWO five.")
	// Context chooses between repeated passages.
	span := locateQuote(text, textAnchor{Quote: "one two", Prefix: "three.", Suffix: "four"})
	if !span.Found || string(text[span.Start:span.End]) != "one two" || span.Start != 15 {
		t.Fatalf("context did not disambiguate: %+v", span)
	}
	// Without context the first of several equal passages wins.
	if span := locateQuote(text, textAnchor{Quote: "one two"}); span.Start != 0 {
		t.Fatalf("first passage not preferred: %+v", span)
	}
	// Case-insensitive fallback.
	if span := locateQuote([]rune("Hello World"), textAnchor{Quote: "hello world"}); !span.Found || span.End != 11 {
		t.Fatal("case fallback failed")
	}
	for _, anchor := range []textAnchor{{}, {Quote: "   "}, {Quote: "missing"}, {Quote: strings.Repeat("one two ", 100)}} {
		if locateQuote(text, anchor).Found {
			t.Fatalf("found %q", anchor.Quote)
		}
	}
	if locateQuote(nil, textAnchor{Quote: "x"}).Found {
		t.Fatal("found in empty text")
	}
	// Soft hyphens and zero-width spaces do not break matching.
	if !locateQuote([]rune("hy\u00adphen\u200bated word"), textAnchor{Quote: "hyphenated word"}).Found {
		t.Fatal("invisible characters broke matching")
	}
}

// TestNotesAreCleanedLikeEveryComfyNote checks highlight and share notes go
// through plaintext.Note: line breaks kept, lone carriage returns become
// breaks, trailing spaces, extra blank lines and the byte order mark go, and
// both limits hold.
func TestNotesAreCleanedLikeEveryComfyNote(t *testing.T) {
	t.Parallel()
	for _, clean := range []struct {
		name  string
		fn    func(string) (string, error)
		limit int
	}{{"highlight", cleanHighlightNote, maxHighlightNote}, {"share", cleanShareNote, maxShareNote}} {
		got, err := clean.fn("\ufeffFirst line   \r\rsecond\rthird\n\n\n\nlast\x00\t ")
		if err != nil || got != "First line\n\nsecond\nthird\n\nlast" {
			t.Errorf("%s note cleaned to %q, %v", clean.name, got, err)
		}
		if _, err := clean.fn(strings.Repeat("x", clean.limit)); err != nil {
			t.Errorf("%s note at the limit refused: %v", clean.name, err)
		}
		if _, err := clean.fn(strings.Repeat("x", clean.limit+1)); err == nil {
			t.Errorf("%s note over the limit accepted", clean.name)
		}
		if _, err := clean.fn("\xff"); err == nil {
			t.Errorf("%s note with invalid UTF-8 accepted", clean.name)
		}
	}
}
