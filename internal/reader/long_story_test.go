package reader

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

// longStoryPage is a page whose story text runs past the old 64,000-rune
// cap, ending in a sentence the reader must still get.
func longStoryPage(paragraphs int) string {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html><html><head><title>Long read</title></head><body><article>")
	for i := range paragraphs {
		fmt.Fprintf(&b, "<p>Paragraph %d of a very long read keeps going with ordinary words so the story runs on and on for the reader.</p>", i)
	}
	b.WriteString("<p>The final sentence of the long read.</p></article></body></html>")
	return b.String()
}

func TestLongFetchedStoriesKeepTheirEnd(t *testing.T) {
	t.Parallel()
	page := longStoryPage(900) // about 100,000 runes of text
	f := &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(page)), Request: r}, nil
	})}}
	article, err := f.fetchArticle(t.Context(), "https://example.org/long-read")
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(article.Text) <= 64000 || !strings.HasSuffix(strings.TrimSpace(article.Text), "The final sentence of the long read.") {
		t.Fatalf("long story cut short: %d runes, ends %q", utf8.RuneCountInString(article.Text), article.Text[max(0, len(article.Text)-80):])
	}
	// Feed copies keep their end too.
	parsed, err := ParseFeed([]byte(`<rss version="2.0"><channel><title>Long</title><item><title>Long read</title><link>https://example.org/long-read</link><description><![CDATA[`+page+`]]></description></item></channel></rss>`), "https://example.org/feed", fixtureTime)
	if err != nil {
		t.Fatal(err)
	}
	if body := parsed.Entries[0].Body; utf8.RuneCountInString(body) <= 64000 || !strings.HasSuffix(strings.TrimSpace(body), "The final sentence of the long read.") {
		t.Fatalf("feed copy cut short: %d runes", utf8.RuneCountInString(body))
	}
}

func TestLongStoriesSurviveExportAndRestore(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := testSource(t, h.store, 2, "long-reads", false)
	long := readerText(longStoryPage(900), maxStoryText)
	story := Entry{Key: "long", Title: "Long read", URL: "https://example.org/long-reads/long", Body: long, BodyHTML: "<p>" + long + "</p>", Published: fixtureTime.Unix()}
	applyRepeatStories(t, h.store, feed, story)
	id := repeatID(t, h.store, feed, "long")
	if _, err := h.store.DB.Exec("INSERT INTO states(user_id,entry_id,saved) VALUES(2,?,1) ON CONFLICT(user_id,entry_id) DO UPDATE SET saved=1", id); err != nil {
		t.Fatal(err)
	}
	data, err := h.store.Export(t.Context(), User{ID: 2, Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range data.Stories {
		if e.Key == "long" && utf8.RuneCountInString(e.Body) > 64000 {
			found = true
		}
	}
	if !found {
		t.Fatal("export lost the long story")
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeExport(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RestorePersonal(t.Context(), User{ID: 3}, decoded); err != nil {
		t.Fatalf("a backup with a long story did not restore: %v", err)
	}
	// One rune past the limit is still refused.
	for i := range decoded.Stories {
		if decoded.Stories[i].Key == "long" {
			decoded.Stories[i].Body = strings.Repeat("x", maxStoryText+1)
			decoded.Stories[i].BodyHTML = ""
		}
	}
	if err := validateExport(decoded); err == nil {
		t.Fatal("story text over the limit accepted")
	}
}
