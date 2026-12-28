// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Many blogs put the whole article in their feed. A link to one shows it as
// the article, without fetching the page first.
func TestShareLinkShowsAStoryTheFeedSentWhole(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	words := strings.Repeat("The ferry left the harbor at six. ", 40)
	set := func(body, html string) {
		t.Helper()
		if _, err := f.h.store.DB.Exec("UPDATE entries SET body=?,body_html=? WHERE id=?", body, html, f.story); err != nil {
			t.Fatal(err)
		}
	}
	tok := f.makeLink(t, 2, nil)
	path := fmt.Sprintf("/story/%d", f.story)
	const only = "comfy-share-full"
	for _, test := range []struct {
		name, body, html string
		whole            bool
	}{
		{"whole", words, "<h2>At the pier</h2><p>" + words + "</p><table><tr><td>Tide</td></tr></table><script>alert(1)</script>", true},
		{"cut off", words + "Continue reading", "<p>" + words + "</p>", false},
		{"short", "A short note.", "<h2>At the pier</h2><p>A short note.</p>", false},
		{"text only", words, "", false},
	} {
		set(test.body, test.html)
		body := visit(f.h, http.MethodGet, tok).Body.String()
		if strings.Contains(body, only) != test.whole || strings.Contains(body, "<script") {
			t.Errorf("%s: whole %v, want %v", test.name, !test.whole, test.whole)
		}
		if test.whole && (!strings.Contains(body, "At the pier</h2>") || !strings.Contains(body, "<td>Tide</td>") || strings.Count(body, "The ferry left") < 40) {
			t.Errorf("%s: the article lost its shape: %s", test.name, body)
		}
		// The form says the same thing a visitor will see.
		if warns := strings.Contains(f.h.request(2, "GET", path, nil).Body.String(), "only the feed"); warns == test.whole {
			t.Errorf("%s: the form warns %v", test.name, warns)
		}
	}
}

func TestSearchFindsAFetchedStoryNeverMarked(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	db := f.h.store.DB
	if _, err := db.Exec("DELETE FROM states WHERE entry_id=?", f.story); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO article_copies(user_id,entry_id,body,body_html,fetched) VALUES(2,?,'Unique capacitor measurements','',0)`, f.story); err != nil {
		t.Fatal(err)
	}
	for member, want := range map[int64]int{2: 1, 3: 0} {
		got, _, err := f.h.store.Entries(t.Context(), member, Filter{View: storySearchView, Query: "capacitor"})
		if err != nil || len(got) != want {
			t.Errorf("member %d found %d stories, want %d (%v)", member, len(got), want, err)
		}
	}
}

func TestAddSourceFindsTheFeedOfASite(t *testing.T) {
	t.Parallel()
	const feed = `<rss version="2.0"><channel><title>Found</title><link>https://site.example.org/</link></channel></rss>`
	const link = `<link rel="alternate" type="application/rss+xml" title="%s" href="%s">`
	pages := map[string]string{
		"https://one.example.org/":       fmt.Sprintf(link, "Posts", "/feed.xml"),
		"https://two.example.org/":       fmt.Sprintf(link, "Posts", "/posts.xml") + fmt.Sprintf(link, `Notes&quot;&gt;&lt;script&gt;`, "/notes.xml"),
		"https://none.example.org/about": "<p>No feed here</p>",
		"https://inside.example.org/":    fmt.Sprintf(link, "Router", "http://192.168.1.1/feed"),
		"https://feed.example.org/rss":   feed,
	}
	for _, test := range []struct {
		name, address, added, says string
		status                     int
	}{
		{"a site with one feed", "https://one.example.org/", "https://one.example.org/feed.xml", "", http.StatusSeeOther},
		{"a feed", "https://feed.example.org/rss", "https://feed.example.org/rss", "", http.StatusSeeOther},
		{"a site with two feeds", "https://two.example.org/", "", "Choose a feed", http.StatusOK},
		{"a page without one", "https://none.example.org/about", "", "not a feed", http.StatusBadRequest},
		{"a site that is down", "https://down.example.org/feed", "https://down.example.org/feed", "", http.StatusSeeOther},
		{"a feed on a private network", "https://inside.example.org/", "", "not a feed", http.StatusBadRequest},
		{"no web address", "javascript:alert(1)", "", "", http.StatusBadRequest},
	} {
		h := webHarness(t)
		h.app.Fetcher = &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body, ok := pages[r.URL.String()]
			if !ok {
				return nil, fmt.Errorf("no route to %s", r.URL.Host)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})}}
		w := h.request(2, "POST", "/sources", url.Values{"url": {test.address}, "find": {"1"}, "tags": {"boats"}})
		if w.Code != test.status || !strings.Contains(w.Body.String(), test.says) || strings.Contains(w.Body.String(), "><script>") {
			t.Errorf("%s: %d %s", test.name, w.Code, w.Body)
		}
		if test.status == http.StatusOK && (!strings.Contains(w.Body.String(), `name="tags" value="boats"`) || !strings.Contains(w.Body.String(), "https://two.example.org/notes.xml")) {
			t.Errorf("%s: the choice loses the tags or a feed: %s", test.name, w.Body)
		}
		var added string
		rows, err := h.store.DB.Query("SELECT f.url FROM feeds f JOIN subscriptions s ON s.feed_id=f.id WHERE s.user_id=2")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			if err := rows.Scan(&added); err != nil {
				t.Fatal(err)
			}
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if added != test.added {
			t.Errorf("%s: following %q, want %q", test.name, added, test.added)
		}
		h.app.Wait()
	}
}
