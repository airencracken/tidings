// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build preview

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/tidings/internal/reader"
)

func TestPreviewListensHereOnly(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.168.1.5:0", "example.org:80", "nonsense"} {
		if err := run(t.Context(), settings{addr: addr, dir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "this computer only") {
			t.Errorf("%s: %v", addr, err)
		}
	}
	if err := run(t.Context(), settings{addr: "127.0.0.1:0"}); err == nil {
		t.Error("ran without a private folder")
	}
	if _, err := (offline{}).RoundTrip(nil); err == nil {
		t.Error("a request went out")
	}
}

func TestPreviewAddsItsLinks(t *testing.T) {
	t.Parallel()
	h := framed(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/signed-in" {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<body><main id="main">x</main>`))
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(w.Body.String(), `href="/answers"`) {
		t.Error("no way back to the answers")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/signed-in", nil))
	if w.Header().Get("Location") != "/answers" {
		t.Error("signing in does not lead to the answers")
	}
}

func TestPreviewFillsFromExports(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Now()
	at := now.Add(-time.Hour)
	write := func(name string, value any) string {
		data, ok := value.(string)
		if !ok {
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			data = string(raw)
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	feed := func(titles ...string) string {
		out := `<rss version="2.0"><channel><title>F</title>`
		for _, title := range titles {
			out += "<item><title>" + title + "</title><guid>" + title + "</guid><link>https://a-example.org/" + strings.ReplaceAll(title, " ", "-") + "</link><pubDate>" + at.Format(time.RFC1123Z) + "</pubDate></item>"
		}
		return out + "</channel></rss>"
	}
	write("one.xml", feed("First story", "Second story"))
	write("two.xml", feed("Elsewhere"))
	write("index.json", [][]string{{"https://a-example.org/feed", "Tech", "dir/one.xml"}, {"https://b-example.org/feed", "Tech", "dir/two.xml"}, {"https://c-example.org/feed", "Tech", "dir/missing.xml"}})
	story := func(source, title string, read int) exported {
		return exported{Source: source, Title: title, Published: at.Unix(), Read: read, Opened: int64(read)}
	}
	set := settings{dir: dir, feeds: dir,
		stories: write("stories.json", []exported{story("Known", "First story", 0), story("Known", "Second story", 0), story("Unknown", "Third story", 0)}),
		reading: write("reading.json", []exported{story("Known", "First story", 1)})}
	store, err := reader.OpenStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	app, err := reader.NewApp(context.WithoutCancel(t.Context()), store, reader.Config{BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fill(t.Context(), app, set, now); err != nil {
		t.Fatal(err)
	}
	var follows, read, listed int
	var link string
	if err := store.DB.QueryRow(`SELECT (SELECT count(*) FROM subscriptions),(SELECT count(*) FROM states WHERE read=1),
 (SELECT count(*) FROM catalog_profile_stories WHERE link<>''),(SELECT url FROM entries WHERE title='First story')`).Scan(&follows, &read, &listed, &link); err != nil {
		t.Fatal(err)
	}
	if follows != 2 || read != 1 || listed != 1 || link != "https://a-example.org/First-story" {
		t.Error(follows, read, listed, link)
	}
	if sign, err := os.ReadFile(filepath.Join(dir, "sign-in.txt")); err != nil || !strings.Contains(string(sign), "Name: preview\nPassword: ") {
		t.Error(string(sign), err)
	}
	set.stories = filepath.Join(dir, "missing.json")
	if err := fill(t.Context(), app, set, now); err == nil {
		t.Error("filled from a missing file")
	}
}
