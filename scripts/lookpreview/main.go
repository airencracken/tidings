// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build preview

// Command lookpreview shows Worth a look on one person's own stories, on their
// own computer, with a page for judging what it picked. It contacts nobody.
//
//	go run -tags preview ./scripts/lookpreview -dir PRIVATE -stories stories.json -reading reading.json -feeds FEEDS
//
// The first run fills PRIVATE/data. Later runs open it again. Answers go in
// PRIVATE/answers.json.
package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/airencracken/tidings/internal/reader"
)

type settings struct{ addr, dir, stories, reading, feeds string }

func main() {
	var s settings
	flag.StringVar(&s.addr, "addr", "127.0.0.1:18191", "address to listen on, on this computer only")
	flag.StringVar(&s.dir, "dir", "", "private folder for the preview")
	flag.StringVar(&s.stories, "stories", "", "exported stories")
	flag.StringVar(&s.reading, "reading", "", "exported reading")
	flag.StringVar(&s.feeds, "feeds", "", "folder with index.json and saved directory feeds")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, s); err != nil {
		fmt.Fprintln(os.Stderr, "lookpreview:", err)
		os.Exit(1)
	}
}

// offline answers every request with a refusal.
type offline struct{}

func (offline) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the preview contacts nobody")
}

func run(ctx context.Context, set settings) (err error) {
	host, _, err := net.SplitHostPort(set.addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return errors.New("listen on this computer only, such as 127.0.0.1:18191")
	}
	if set.dir == "" {
		return errors.New("choose a private folder with -dir")
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", set.addr)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	data := filepath.Join(set.dir, "data")
	fresh := false
	if _, err := os.Stat(filepath.Join(set.dir, "filled")); errors.Is(err, os.ErrNotExist) {
		fresh = true
		// What an interrupted first run left is no use.
		if err := os.RemoveAll(data); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	store, err := reader.OpenStore(data)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	appCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	app, err := reader.NewApp(appCtx, store, reader.Config{BaseURL: "http://" + set.addr})
	if err != nil {
		return err
	}
	app.Fetcher = &reader.Fetcher{Client: &http.Client{Transport: offline{}}}
	defer func() { cancel(); app.Wait() }()
	now := time.Now()
	if fresh {
		fmt.Println("Filling the preview. This takes about a minute the first time.")
		if err := fill(ctx, app, set, now); err != nil {
			return err
		}
	}
	if err := app.PreviewReady(ctx, now); err != nil {
		return err
	}
	if err := app.PreviewAnswers(filepath.Join(set.dir, "answers.json")); err != nil {
		return err
	}
	sign, err := os.ReadFile(filepath.Join(set.dir, "sign-in.txt"))
	if err != nil {
		return err
	}
	fmt.Printf("\nOpen http://%s/answers\n%sPress Ctrl-C to stop.\n", set.addr, sign)
	server := &http.Server{Handler: framed(app), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(stop)
	}
}

const bar = `<link rel="stylesheet" href="/answers.css"><nav class="preview-bar" aria-label="Preview"><strong>Preview</strong><a href="/worth-a-look">Worth a look</a><a href="/answers">Your answers</a></nav>`

// framed adds the preview's links to every page, and starts on the answers.
func framed(app http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := httptest.NewRecorder()
		app.ServeHTTP(got, r)
		body := got.Body.Bytes()
		if strings.HasPrefix(got.Header().Get("Content-Type"), "text/html") {
			body = bytes.Replace(body, []byte(`<main id="main"`), []byte(bar+`<main id="main"`), 1)
			got.Header().Del("Content-Length")
		}
		for name, values := range got.Header() {
			w.Header()[name] = values
		}
		// Signing in ends on this page, which checks the cookie was kept.
		if r.URL.Path == "/signed-in" && got.Header().Get("Location") == "/" {
			w.Header().Set("Location", "/answers")
		}
		w.WriteHeader(got.Code)
		_, _ = w.Write(body)
	})
}

type exported struct {
	Source    string `json:"source"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Published int64  `json:"published"`
	Read      int    `json:"read"`
	Saved     int    `json:"saved"`
	Skipped   int    `json:"skipped"`
	Opened    int64  `json:"opened"`
}

func readJSON(file string, into any) error {
	data, err := os.ReadFile(file) //nolint:gosec // The person running the preview names it.
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

// fill makes the preview's data. A followed source found among the saved feeds
// gets its address and its stories' links from there. The other saved feeds
// are places not followed.
func fill(ctx context.Context, app *reader.App, set settings, now time.Time) error {
	var stories, reading []exported
	var index [][]string
	if err := errors.Join(readJSON(set.stories, &stories), readJSON(set.reading, &reading), readJSON(filepath.Join(set.feeds, "index.json"), &index)); err != nil {
		return err
	}
	password := strings.ToLower(rand.Text()[:16])
	if err := app.Store.CreateOwner(ctx, "preview", password); err != nil {
		return err
	}
	sources := map[string]map[string]exported{}
	for _, s := range append(stories, reading...) {
		if sources[s.Source] == nil {
			sources[s.Source] = map[string]exported{}
		}
		// The reading comes last, with what was read.
		sources[s.Source][s.Title] = s
	}
	carrying := map[string][]string{}
	for source, list := range sources {
		for title := range list {
			carrying[title] = append(carrying[title], source)
		}
	}
	type found struct {
		address string
		shared  int
		entries map[string]reader.Entry
	}
	matched := map[string]found{}
	listed := map[string][]reader.Entry{}
	for _, row := range index {
		if len(row) != 3 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(set.feeds, filepath.Base(row[2]))) //nolint:gosec // The base name keeps it in the folder.
		if err != nil {
			continue
		}
		feed, err := reader.ParseFeed(data, row[0], now)
		if err != nil {
			continue
		}
		shared, byTitle := map[string]int{}, map[string]reader.Entry{}
		for _, e := range feed.Entries {
			byTitle[e.Title] = e
			for _, source := range carrying[e.Title] {
				shared[source]++
			}
		}
		for source, n := range shared {
			if n >= 2 && n > matched[source].shared {
				matched[source] = found{row[0], n, byTitle}
			}
		}
		listed[row[0]] = feed.Entries
	}
	for source, list := range sources {
		h := fnv.New64a()
		_, _ = h.Write([]byte(source))
		address := cmp.Or(matched[source].address, fmt.Sprintf("https://%x.preview.example.com/feed", h.Sum64()))
		delete(listed, address)
		feed := reader.Feed{URL: address, Title: source}
		if err := app.Store.Subscribe(ctx, 1, []reader.Feed{feed}, false); err != nil {
			return fmt.Errorf("follow a source: %w", err)
		}
		if err := app.Store.DB.QueryRowContext(ctx, "SELECT id FROM feeds WHERE url=?", address).Scan(&feed.ID); err != nil {
			return err
		}
		parsed := reader.ParsedFeed{Title: source}
		for title, s := range list {
			h.Reset()
			_, _ = h.Write([]byte(source + title))
			e := reader.Entry{Key: fmt.Sprintf("%x", h.Sum64()), Title: title, Body: s.Body, Published: s.Published, URL: fmt.Sprintf("https://%x.preview.example.com/story", h.Sum64())}
			if real, ok := matched[source].entries[title]; ok {
				e.URL, e.BodyHTML, e.ImageURL = cmp.Or(real.URL, e.URL), real.BodyHTML, real.ImageURL
			}
			parsed.Entries = append(parsed.Entries, e)
		}
		if err := app.Store.ApplyFetch(ctx, feed, reader.FetchResult{Feed: parsed}); err != nil {
			return fmt.Errorf("store a source: %w", err)
		}
		for title, s := range list {
			if s.Read+s.Saved+s.Skipped == 0 && s.Opened == 0 {
				continue
			}
			var id int64
			if err := app.Store.DB.QueryRowContext(ctx, "SELECT id FROM entries WHERE feed_id=? AND title=?", feed.ID, title).Scan(&id); err != nil {
				return err
			}
			for field, on := range map[string]int{"read": s.Read, "saved": s.Saved, "skipped": s.Skipped} {
				if on != 0 {
					if err := app.Store.SetState(ctx, 1, id, field, true); err != nil {
						return err
					}
				}
			}
			if s.Opened != 0 {
				if _, err := app.Store.DB.ExecContext(ctx, "INSERT OR IGNORE INTO story_visits(user_id,entry_id,opened) VALUES(1,?,?)", id, s.Opened); err != nil {
					return err
				}
			}
		}
	}
	for address, entries := range listed {
		if err := app.PreviewListed(ctx, address, entries, now); err != nil {
			return err
		}
	}
	fmt.Printf("%d sources followed, %d of them found among the saved feeds. %d places not followed.\n", len(sources), len(matched), len(listed))
	return errors.Join(
		os.WriteFile(filepath.Join(set.dir, "sign-in.txt"), []byte("Name: preview\nPassword: "+password+"\n"), 0o600),
		os.WriteFile(filepath.Join(set.dir, "filled"), nil, 0o600))
}
