package reader

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func storyParagraph(block, i int) string {
	return fmt.Sprintf("Paragraph %d of part %d carries enough ordinary words to read like a real story sentence for the parser.", i, block)
}

// splitPage lays a story out the way some publishers do: each part in its
// own wrapper, with an ad and a sidebar between the parts, so the parts are
// cousins rather than siblings.
func splitPage(parts []int, extra string) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html><head><title>Split story</title></head><body><header><nav><a href="/">Home</a> <a href="/tech">Tech</a></nav></header><main>`)
	for p, n := range parts {
		b.WriteString(`<div class="row grid"><div class="col"><div class="post-content post-content-double">`)
		for i := range n {
			b.WriteString("<p>" + storyParagraph(p, i) + "</p>")
		}
		if p == 1 {
			b.WriteString(`<blockquote><p>A statement quoted in full from a spokesperson, set apart from the story text.</p></blockquote>`)
		}
		b.WriteString(`<div class="interlude"></div></div></div><aside class="rail"><div class="ad ad--rail">Advertisement</div></aside></div>`)
		b.WriteString(`<div class="ad-wrapper"><div class="ad ad--mid-content">Sponsored message between parts</div></div>`)
	}
	b.WriteString(extra)
	b.WriteString(`</main><footer><p>Copyright notice and links to the rest of the site.</p></footer></body></html>`)
	return b.String()
}

func splitFetcher(page string) *Fetcher {
	return &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(page)), Request: r}, nil
	})}}
}

func TestSplitStoryIsFetchedWhole(t *testing.T) {
	t.Parallel()
	comments := `<section class="comments"><div class="comment"><p>A reader comment that goes on long enough to look like a paragraph of text.</p></div><div class="comment"><p>Another reader comment that also goes on long enough to look like a paragraph.</p></div></section>`
	article, err := splitFetcher(splitPage([]int{5, 4, 3}, comments)).fetchArticle(t.Context(), "https://example.org/split")
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for p, n := range []int{5, 4, 3} {
		for i := range n {
			at := strings.Index(article.Text, storyParagraph(p, i))
			if at < 0 || at < last {
				t.Fatalf("part %d paragraph %d missing or out of order:\n%s", p, i, article.Text)
			}
			last = at
		}
	}
	if !strings.Contains(article.HTML, "<blockquote>") || !strings.Contains(article.Text, "A statement quoted in full") {
		t.Fatalf("quote lost: %s", article.HTML)
	}
	for _, junk := range []string{"Sponsored message", "reader comment", "Copyright notice"} {
		if strings.Contains(article.Text, junk) {
			t.Fatalf("joined story picked up %q: %s", junk, article.Text)
		}
	}
	if article.Partial {
		t.Fatal("whole story marked partial")
	}
}

func TestJoinSplitBodyLeavesOtherPagesAlone(t *testing.T) {
	t.Parallel()
	whole := splitPage([]int{6}, "")
	rich, _, err := readArticle([]byte(whole), &url.URL{Scheme: "https", Host: "example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := joinSplitBody([]byte(whole), rich); ok {
		t.Fatal("a story in one block was rewritten")
	}
	if _, ok := joinSplitBody([]byte(splitPage([]int{3, 3}, "")), "<p>Too short.</p><p>Also short.</p>"); ok {
		t.Fatal("joined without a paragraph long enough to find")
	}
	if _, ok := joinSplitBody([]byte(splitPage([]int{3, 3}, "")), "<p>"+strings.Repeat("words not on the page ", 4)+"</p>"); ok {
		t.Fatal("joined though the kept story is not on the page")
	}
	// A block with another class after the story stays where it is.
	other := strings.Replace(splitPage([]int{3, 3}, ""), `post-content post-content-double`, `post-content`, 1)
	if _, ok := joinSplitBody([]byte(other), "<p>"+storyParagraph(0, 0)+"</p>"); ok {
		t.Fatal("joined blocks whose classes differ")
	}
}

func TestJoinSplitBodyAdversarialPages(t *testing.T) {
	t.Parallel()
	lead := "<p>" + storyParagraph(0, 0) + "</p>"
	cases := map[string]string{
		"nested same class": `<div class="body"><p>` + storyParagraph(0, 0) + `</p><div class="body"><p>inner</p></div></div>`,
		"unclosed tags":     `<div class="body"><p>` + storyParagraph(0, 0) + `<div class="ad"><div class="body"><p>tail`,
		"no class anywhere": `<div><p>` + storyParagraph(0, 0) + `</p></div><div><p>more</p></div>`,
		"deep nesting":      strings.Repeat(`<div class="x">`, 3000) + `<p>` + storyParagraph(0, 0) + `</p>`,
		"empty":             ``,
		"binary":            "\x00\xff\xfe<div class=\"body\">\x00",
	}
	for name, page := range cases {
		out, ok := joinSplitBody([]byte(page), lead)
		switch name {
		case "nested same class", "no class anywhere", "empty", "binary", "deep nesting":
			if ok {
				t.Fatalf("%s: joined: %s", name, out)
			}
		case "unclosed tags":
			if ok && !strings.Contains(string(out), "tail") {
				t.Fatalf("%s: lost text: %s", name, out)
			}
		}
	}
}

func TestJoinedStoryKeepsEveryPartInOrder(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(7, 11))
	base := &url.URL{Scheme: "https", Host: "example.org"}
	for trial := range 40 {
		parts := make([]int, 2+rng.IntN(6))
		for i := range parts {
			parts[i] = 2 + rng.IntN(5)
		}
		article, err := splitFetcher(splitPage(parts, "")).fetchArticle(t.Context(), base.String()+fmt.Sprintf("/trial-%d", trial))
		if err != nil {
			t.Fatal(err)
		}
		last := -1
		for p, n := range parts {
			for i := range n {
				at := strings.Index(article.Text, storyParagraph(p, i))
				if at <= last {
					t.Fatalf("trial %d %v: part %d paragraph %d missing or out of order", trial, parts, p, i)
				}
				last = at
			}
		}
	}
}

// When a middle part scores best, the parts before it come back in front.
func TestJoinSplitBodyPutsEarlierPartsFirst(t *testing.T) {
	t.Parallel()
	page := splitPage([]int{2, 2, 2}, "")
	out, ok := joinSplitBody([]byte(page), "<p>"+storyParagraph(1, 0)+"</p>")
	if !ok {
		t.Fatal("not joined")
	}
	text := string(out)
	order := []string{storyParagraph(0, 0), storyParagraph(0, 1), storyParagraph(1, 0), storyParagraph(2, 1)}
	last := -1
	for _, p := range order {
		at := strings.Index(text, p)
		if at <= last {
			t.Fatalf("out of order at %q", p)
		}
		last = at
	}
	if strings.Count(text, `class="post-content post-content-double"`) != 1 {
		t.Fatal("emptied parts left behind")
	}
}
