package reader

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestReadingPackUsesOnlyCurrentReadersSavedCopies(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := testSource(t, h.store, 2, "reading-pack", false)
	ctx := t.Context()
	stories := []Entry{
		{Key: "one", Title: "<First> & Friends", URL: "https://example.org/one?q=yes&sort=old", Body: "Short first excerpt"},
		{Key: "two", Title: "Second story", URL: "https://example.org/two", Body: "Second story excerpt"},
		{Key: "three", Title: "Third story", URL: "https://example.org/three", Body: "Third story excerpt"},
	}
	if err := h.store.ApplyFetch(ctx, feed, FetchResult{Feed: ParsedFeed{Title: feed.Title, Entries: stories}}); err != nil {
		t.Fatal(err)
	}
	var id [3]int64
	for i, e := range stories {
		if err := h.store.DB.QueryRow("SELECT id FROM entries WHERE feed_id=? AND key=?", feed.ID, e.Key).Scan(&id[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, selected := range id[:2] {
		if err := h.store.SetState(ctx, 2, selected, "saved", true); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.store.saveArticle(ctx, 2, id[0], "Full first & text\n\n<script>example</script>\x1b", ""); err != nil {
		t.Fatal(err)
	}
	if err := h.store.saveArticle(ctx, 2, id[1], "Access Denied\nAccess Denied\nYou don't have permissions to access this resource.\nReference #20", ""); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		user   int64
		action string
		want   int
		text   string
	}{
		{2, "/?view=saved", 200, "Download EPUB"},
		{2, "/?view=all", 200, ""},
		{2, "/account/reading-pack", 405, ""},
		{0, "/account/reading-pack", 303, ""},
	} {
		response := h.request(check.user, "GET", check.action, nil)
		if response.Code != check.want || strings.Contains(response.Body.String(), "Download EPUB") != (check.text != "") {
			t.Fatalf("%s returned %d", check.action, response.Code)
		}
	}
	post := "/account/reading-pack"
	form := func(ids ...int64) url.Values {
		values := url.Values{}
		for _, id := range ids {
			values.Add("story", strconv.FormatInt(id, 10))
		}
		return values
	}
	for _, bad := range []struct {
		user   int64
		values url.Values
		want   int
	}{
		{0, form(id[0]), 303},
		{3, form(id[0]), 404},
		{2, form(id[0], id[2]), 404},
		{2, form(id[0], id[0]), 400},
		{2, form(), 400},
		{2, url.Values{"story": {"-2"}}, 400},
		{2, url.Values{"story": {"9223372036854775808"}}, 400},
	} {
		w := h.request(bad.user, "POST", post, bad.values)
		if w.Code != bad.want || w.Header().Get("Content-Type") == readingPackType {
			t.Fatalf("unexpected rejection %d, want %d", w.Code, bad.want)
		}
	}
	many := make([]int64, readingPackLimit+1)
	for i := range many {
		many[i] = int64(i + 1)
	}
	if w := h.request(2, "POST", post, form(many...)); w.Code != 400 {
		t.Fatal("too many stories accepted", w.Code)
	}
	forged := form(id[0])
	forged.Set("csrf", "bad")
	if w := h.request(2, "POST", post, forged); w.Code != 403 {
		t.Fatal("missing CSRF protection", w.Code)
	}
	w := h.request(2, "POST", post, form(id[1], id[0]))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != readingPackType ||
		w.Header().Get("Content-Disposition") != `attachment; filename="tidings-reading-pack.epub"` ||
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Length") != strconv.Itoa(w.Body.Len()) {
		t.Fatal(w.Code, w.Header())
	}
	book := decodeTestReadingPack(t, w.Body.Bytes())
	if !strings.Contains(book["EPUB/story-1.xhtml"], "Second story excerpt") ||
		strings.Contains(book["EPUB/story-1.xhtml"], "Access Denied") ||
		!strings.Contains(book["EPUB/story-1.xhtml"], "Feed excerpt") ||
		!strings.Contains(book["EPUB/story-2.xhtml"], "Full first &amp; text") ||
		!strings.Contains(book["EPUB/story-2.xhtml"], "&lt;script&gt;example&lt;/script&gt;") ||
		strings.ContainsAny(book["EPUB/story-2.xhtml"], "\x1b") ||
		strings.Contains(book["EPUB/story-2.xhtml"], "Short first excerpt") ||
		strings.Contains(book["EPUB/story-2.xhtml"], "Feed excerpt") {
		t.Fatal("incorrect body preference, escaping or story order", book)
	}
	if !strings.Contains(book["EPUB/package.opf"], `properties="nav"`) ||
		!strings.Contains(book["EPUB/contents.xhtml"], `epub:type="toc"`) ||
		!strings.Contains(book["EPUB/contents.xhtml"], `<a href="story-2.xhtml">&lt;First&gt; &amp; Friends</a>`) {
		t.Fatal("missing navigation", book)
	}
	for _, selected := range id[:2] {
		e, err := h.store.Entry(ctx, 2, selected)
		if err != nil || e.Read || !e.Saved {
			t.Fatal("export changed reading state", e, err)
		}
	}
}

func TestReadingPackDropsUnsafeLinksAndEmbeds(t *testing.T) {
	t.Parallel()
	var book bytes.Buffer
	err := writeReadingPack(&book, []Entry{
		{Title: "Test", URL: "javascript:alert(1)", BodyHTML: `<p>Readable text</p><img src="https://example.org/pixel"><script>alert("tracking")</script>`},
		{Title: "Nope", URL: "https://user:password@example.org/"},
	}, nil, time.Unix(20, 0))
	if err != nil {
		t.Fatal(err)
	}
	files := decodeTestReadingPack(t, book.Bytes())
	for i := 1; i <= 2; i++ {
		chapter := files[fmt.Sprintf("EPUB/story-%d.xhtml", i)]
		for _, bad := range []string{"javascript:", "<img", "<script", "password", "pixel", "tracking"} {
			if strings.Contains(chapter, bad) {
				t.Fatalf("chapter %d included %q", i, bad)
			}
		}
	}
	if !strings.Contains(files["EPUB/story-1.xhtml"], "Readable text") {
		t.Fatal("excerpt lost while stripping embeds")
	}
}

func decodeTestReadingPack(t *testing.T, data []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(z.File) < 5 || z.File[0].Name != "mimetype" || z.File[0].Method != zip.Store ||
		len(z.File[0].Extra) != 0 || string(data[30:38]) != "mimetype" {
		t.Fatal("invalid first EPUB archive member")
	}
	files := make(map[string]string)
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = string(b)
		if f.Name != "mimetype" {
			var root struct{ XMLName xml.Name }
			if err := xml.Unmarshal(b, &root); err != nil {
				t.Fatalf("%s is not well-formed XML: %v", f.Name, err)
			}
		}
	}
	if files["mimetype"] != readingPackType || !strings.Contains(files["META-INF/container.xml"], `full-path="EPUB/package.opf"`) {
		t.Fatal("invalid container")
	}
	return files
}
