// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// subscribeFeed subscribes member 1 to address and returns the source.
func subscribeFeed(t *testing.T, s *Store, address string) Feed {
	t.Helper()
	f := Feed{URL: address, Title: "Source"}
	if err := s.Subscribe(context.Background(), 1, []Feed{f}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow("SELECT id FROM feeds WHERE url=?", address).Scan(&f.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

// readerStories lists the stories member 1 sees from every source, newest
// first.
func readerStories(t *testing.T, s *Store) []Entry {
	t.Helper()
	entries, _, err := s.Entries(context.Background(), 1, Filter{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func storedCount(t *testing.T, s *Store, feedID int64) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow("SELECT count(*) FROM entries WHERE feed_id=?", feedID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// latin1Feed is a feed served as ISO-8859-1 without an XML declaration, with
// zone-less times nine hours ahead of UTC, literal angle brackets in
// titles, whitespace guids, and WordPress boilerplate.
const latin1Feed = "<rss version=\"2.0\"><channel><title>Caf\xe9 &lt;News&gt;</title><lastBuildDate>2026-12-18 18:00:00</lastBuildDate>" +
	"<item><title>Why &lt;dialog&gt; beats modals</title><link>https://example.org/dialog?utm_source=rss</link><guid>\n</guid><pubDate>2026-12-18 18:00:00</pubDate>" +
	"<description><![CDATA[<p>R\xe9sum\xe9 of the change.</p><p>The post <a href=\"https://example.org/dialog\">Why</a> appeared first on <a href=\"https://example.org\">Caf\xe9</a>.</p>]]></description></item>" +
	"<item><title>&lt;script&gt; loading strategies</title><link>https://example.org/script</link><guid>\n</guid><pubDate>2026-12-18 17:00:00</pubDate>" +
	"<description>Defer it.</description></item>" +
	"</channel></rss>"

// TestFeedFixesReachReaders fetches a feed from a fake publisher and checks
// what a member then reads: the charset from Content-Type, the publisher's
// offset from Last-Modified, titles with literal angle brackets, every
// story although the guids are blank, and no boilerplate.
func TestFeedFixesReachReaders(t *testing.T) {
	s := testStore(t)
	p := newFakePublisher(t)
	p.serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/xml; charset=ISO-8859-1")
		w.Header().Set("Last-Modified", "Fri, 18 Dec 2026 09:00:00 GMT")
		w.Write([]byte(latin1Feed))
	})
	f := subscribeFeed(t, s, "http://example.org/feed")
	result, err := p.fetcher().Fetch(context.Background(), f.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.last().Header.Get("Accept"); !strings.Contains(got, "application/feed+json") {
		t.Fatalf("Accept %q", got)
	}
	if err = s.ApplyFetch(context.Background(), f, result); err != nil {
		t.Fatal(err)
	}
	stories := readerStories(t, s)
	if len(stories) != 2 {
		t.Fatalf("stories %d", len(stories))
	}
	dialog, script := stories[0], stories[1]
	if dialog.Title != "Why <dialog> beats modals" || script.Title != "<script> loading strategies" {
		t.Fatalf("titles %q %q", dialog.Title, script.Title)
	}
	if dialog.Body != "Résumé of the change." || strings.Contains(dialog.BodyHTML, "appeared first") {
		t.Fatalf("body %q %q", dialog.Body, dialog.BodyHTML)
	}
	if dialog.URL != "https://example.org/dialog" {
		t.Fatalf("url %q", dialog.URL)
	}
	if want := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC).Unix(); dialog.Published != want || script.Published != want-3600 {
		t.Fatalf("published %v %v", time.Unix(dialog.Published, 0).UTC(), time.Unix(script.Published, 0).UTC())
	}
	var title string
	if err = s.DB.QueryRow("SELECT title FROM feeds WHERE id=?", f.ID).Scan(&title); err != nil || title != "Café <News>" {
		t.Fatalf("feed title %q %v", title, err)
	}
	// The same fetch again adds nothing.
	if err = s.ApplyFetch(context.Background(), f, result); err != nil {
		t.Fatal(err)
	}
	if n := storedCount(t, s, f.ID); n != 2 {
		t.Fatalf("stored %d", n)
	}
}

// TestJSONFeedReachesReaders fetches a JSON Feed and stores its stories.
func TestJSONFeedReachesReaders(t *testing.T) {
	s := testStore(t)
	p := newFakePublisher(t)
	p.serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/feed+json")
		w.Write([]byte(jsonFeedFixture))
	})
	f := subscribeFeed(t, s, "http://example.org/feed.json")
	result, err := p.fetcher().Fetch(context.Background(), f.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyFetch(context.Background(), f, result); err != nil {
		t.Fatal(err)
	}
	if n := len(readerStories(t, s)); n != 4 {
		t.Fatalf("stories %d", n)
	}
}

// TestRepeatedKeysShowInTheFetchHistory: two items with one guid were
// stored as one story without a trace; the check now counts the loss.
func TestRepeatedKeysShowInTheFetchHistory(t *testing.T) {
	s := testStore(t)
	f := subscribeFeed(t, s, "https://example.org/dupes")
	parsed := mustParse(t, rssItems(`<item><title>A</title><link>https://example.org/a</link><guid>same</guid></item><item><title>B</title><link>https://example.org/b</link><guid>same</guid></item>`))
	if err := s.ApplyFetch(context.Background(), f, FetchResult{Feed: parsed}); err != nil {
		t.Fatal(err)
	}
	var skipped, items int
	if err := s.DB.QueryRow("SELECT skipped,items FROM feed_checks WHERE feed_id=? ORDER BY id DESC LIMIT 1", f.ID).Scan(&skipped, &items); err != nil {
		t.Fatal(err)
	}
	if skipped != 1 || items != 1 || storedCount(t, s, f.ID) != 1 {
		t.Fatalf("skipped %d items %d stored %d", skipped, items, storedCount(t, s, f.ID))
	}
}

// TestKeyUpgradeKeepsStoredStories stores stories the way Tidings 0.27 keyed
// them, then applies a fetch with today's keys: every story is adopted, not
// added again, and its reading state stays.
func TestKeyUpgradeKeepsStoredStories(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	f := subscribeFeed(t, s, "https://example.org/upgrade")
	published := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix()
	old := []Entry{
		// A guid-less story keyed on its raw link, tracking field and all.
		{Key: storyKey("https://example.org/a?utm_source=rss"), Title: "A", URL: "https://example.org/a", Published: published},
		// A padded guid and a padded Atom-style id, keyed untrimmed.
		{Key: storyKey("  guid-b  "), Title: "B", URL: "https://example.org/b", Published: published},
		{Key: storyKey("\n  tag:c  "), Title: "C", URL: "https://example.org/c", Published: published},
		// A guid-less story whose feed rotates its utm_ fields every fetch.
		{Key: storyKey("http://example.org/d?utm_campaign=monday"), Title: "D", URL: "http://example.org/d", Published: published},
		// A story with a guid that shares its address with a guid-less one.
		{Key: storyKey("guid-e"), Title: "E", URL: "https://example.org/shared", Published: published},
		// A FeedBurner story keyed on the relay address before origLink.
		{Key: storyKey("https://feedproxy.google.com/~r/x/~3/f/"), Title: "F", URL: "https://feedproxy.google.com/~r/x/~3/f/", Published: published},
	}
	if err := s.ApplyFetch(ctx, f, FetchResult{Feed: ParsedFeed{Title: "Upgrade", Entries: old}}); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, e := range readerStories(t, s) {
		ids[e.Title] = e.ID
		if err := s.SetState(ctx, 1, e.ID, "read", true); err != nil {
			t.Fatal(err)
		}
	}
	parsed := mustParse(t, rssItems(`
<item><title>A</title><link>https://example.org/a?utm_source=rss</link></item>
<item><title>B</title><link>https://example.org/b</link><guid>  guid-b  </guid></item>
<item><title>C</title><link>https://example.org/c</link><id>
  tag:c  </id></item>
<item><title>D</title><link>https://example.org/d?utm_campaign=tuesday</link></item>
<item><title>E</title><link>https://example.org/shared</link><guid>guid-e</guid></item>
<item><title>Shared</title><link>https://example.org/shared?utm_source=x</link></item>
<item><title>F</title><link>https://feedproxy.google.com/~r/x/~3/f/</link><feedburner:origLink>https://example.org/f</feedburner:origLink></item>
`))
	if err := s.ApplyFetch(ctx, f, FetchResult{Feed: parsed}); err != nil {
		t.Fatal(err)
	}
	// Six stories were adopted; only the new guid-less "Shared" story is
	// added, and it did not take over E, which is in the same fetch.
	if n := storedCount(t, s, f.ID); n != 7 {
		t.Fatalf("stored %d, want 7", n)
	}
	var added int
	if err := s.DB.QueryRow("SELECT added FROM feed_checks WHERE feed_id=? ORDER BY id DESC LIMIT 1", f.ID).Scan(&added); err != nil || added != 1 {
		t.Fatalf("added %d %v", added, err)
	}
	for _, e := range readerStories(t, s) {
		if e.Title == "Shared" {
			if e.Read {
				t.Fatal("the new story inherited a reading state")
			}
			continue
		}
		if e.ID != ids[e.Title] || !e.Read {
			t.Errorf("%s: id %d (was %d) read %v", e.Title, e.ID, ids[e.Title], e.Read)
		}
	}
	var url string
	if err := s.DB.QueryRow("SELECT url FROM entries WHERE id=?", ids["F"]).Scan(&url); err != nil || url != "https://example.org/f" {
		t.Fatalf("FeedBurner story url %q %v", url, err)
	}
	// A further fetch is stable.
	if err := s.ApplyFetch(ctx, f, FetchResult{Feed: parsed}); err != nil {
		t.Fatal(err)
	}
	if n := storedCount(t, s, f.ID); n != 7 {
		t.Fatalf("stored %d after a repeat fetch", n)
	}
}

// TestKeyAdoptionIsAtomic: a fetch that fails part way leaves stored keys
// as they were.
func TestKeyAdoptionIsAtomic(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	f := subscribeFeed(t, s, "https://example.org/atomic")
	oldKey := storyKey("  padded  ")
	if err := s.ApplyFetch(ctx, f, FetchResult{Feed: ParsedFeed{Title: "A", Entries: []Entry{{Key: oldKey, Title: "P", URL: "https://example.org/p", Published: 1}}}}); err != nil {
		t.Fatal(err)
	}
	// The second story fails to insert after the first has been adopted.
	if _, err := s.DB.Exec(`CREATE TRIGGER refuse_boom BEFORE INSERT ON entries WHEN NEW.title='Boom' BEGIN SELECT RAISE(ABORT,'boom'); END`); err != nil {
		t.Fatal(err)
	}
	parsed := mustParse(t, rssItems(`<item><title>P</title><link>https://example.org/p</link><guid>  padded  </guid></item><item><title>Boom</title><link>https://example.org/boom</link></item>`))
	if err := s.ApplyFetch(ctx, f, FetchResult{Feed: parsed}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("the failing fetch was applied: %v", err)
	}
	var key string
	if err := s.DB.QueryRow("SELECT key FROM entries WHERE feed_id=?", f.ID).Scan(&key); err != nil || key != oldKey {
		t.Fatalf("key %q %v", key, err)
	}
}

// TestSubscribeKeepsTitleText: a source's title is text, so "<dialog>" in it
// survives subscribing.
func TestSubscribeKeepsTitleText(t *testing.T) {
	s := testStore(t)
	f := Feed{URL: "https://example.org/titles", Title: "  Why <dialog> &amp; <script> matter  "}
	if err := s.Subscribe(context.Background(), 1, []Feed{f}, false); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := s.DB.QueryRow("SELECT title FROM feeds WHERE url=?", f.URL).Scan(&title); err != nil || title != "Why <dialog> &amp; <script> matter" {
		t.Fatalf("title %q %v", title, err)
	}
}
