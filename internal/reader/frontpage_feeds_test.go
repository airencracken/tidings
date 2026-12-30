// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func frontFeedNamed(t *testing.T, source string) frontFeed {
	t.Helper()
	for _, feed := range frontFeeds {
		if feed.Source == source {
			return feed
		}
	}
	t.Fatalf("no front page %q", source)
	return frontFeed{}
}

func frontItem(title, link, body string) string {
	return "<item><title>" + title + "</title><link>" + link + "</link><guid>" + link + "</guid><description><![CDATA[" + body + "]]></description></item>"
}

func readFrontItems(t *testing.T, source string, items ...string) []frontStory {
	t.Helper()
	feed := frontFeedNamed(t, source)
	parsed, err := ParseFeed([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>x</title>`+strings.Join(items, "")+`</channel></rss>`), feed.URL, frontNow)
	if err != nil {
		t.Fatal(err)
	}
	return feed.stories(parsed.Entries, frontNow)
}

func TestFrontFeedsAreWellFormed(t *testing.T) {
	t.Parallel()
	name := regexp.MustCompile(`^[a-z]{1,20}$`)
	seen := map[string]bool{frontHN: true}
	s := testStore(t)
	for _, feed := range frontFeeds {
		u, err := url.Parse(feed.URL)
		if err != nil || u.Scheme != "https" || !name.MatchString(feed.Source) || seen[feed.Source] || feed.Name == "" || feed.story == nil {
			t.Errorf("bad front page %+v", feed)
		}
		if !frontPageSites[siteOf(feed.URL)] {
			t.Errorf("%s does not list the site of its own feed", feed.Source)
		}
		if frontName(feed.Source) != feed.Name || busyFrontPage(siteOf(feed.URL)) == feed.Few {
			t.Errorf("%s is not found by its name or site", feed.Source)
		}
		seen[feed.Source] = true
		if err := s.saveFrontStories(t.Context(), feed.Source, nil, []string{"2026-12-29"}, "", "", frontNow); err != nil {
			t.Errorf("the database refuses %s: %v", feed.Source, err)
		}
	}
	if _, ok := newFrontStory("reddit", "1", "Title", "https://a-example.org/", 1, frontNow); ok {
		t.Error("accepted a story from an unknown front page")
	}
}

func TestTildesStories(t *testing.T) {
	t.Parallel()
	body := func(id string, votes any) string {
		return fmt.Sprintf(`<p>Link URL: <a href="https://a-example.org/x">x</a></p><p>Comments URL: <a href="https://tildes.net/~comp.lang/%s/some_words">y</a></p><p>Votes: %v</p><p>Comments: 40</p>`, id, votes)
	}
	got := readFrontItems(t, "tildes",
		frontItem("Good", "https://a-example.org/good", body("1xiw", 10)),
		frontItem("Few votes", "https://a-example.org/few", body("1xix", 9)),
		frontItem("Negative", "https://a-example.org/neg", body("1xiy", -50)),
		frontItem("Huge", "https://a-example.org/huge", body("1xiz", "99999999999999999999")),
		frontItem("No votes line", "https://a-example.org/none", `<a href="https://tildes.net/~x/1xia/a">y</a>`),
		frontItem("Votes: 500", "https://a-example.org/title", `<a href="https://tildes.net/~x/1xib/a">y</a>`),
		frontItem("A question", "https://tildes.net/~talk/1xic/a", body("1xic", 80)),
		frontItem("Odd id", "https://a-example.org/odd", body("..%2f", 80)))
	if len(got) != 1 || got[0].Key != "1xiw" || got[0].Points != 10 || got[0].URL != "https://a-example.org/good" || got[0].Discussion() != "https://tild.es/1xiw" {
		t.Fatalf("read %+v", got)
	}
}

func TestLongreadsStoriesLinkToTheOriginal(t *testing.T) {
	t.Parallel()
	got := readFrontItems(t, "longreads",
		frontItem("Dragon Inn", "https://longreads.com/2026/12/29/a/", `<p><a href="https://shop-example.org/book">a book</a></p><p><a href="https://review-example.org/essay?id=4&amp;src=longreads">Read the story</a></p>`),
		frontItem("The Top 5", "https://longreads.com/2026/12/28/b/", `<a href="https://review-example.org/one">one</a>`),
		frontItem("Best of the year", "https://longreads.com/2026/12/28/e/", `<a href="https://a-example.org/?src=longreads">one</a> <a href="https://b-example.org/?src=longreads">two</a>`),
		frontItem("Private", "https://longreads.com/2026/12/28/c/", `<a href="http://127.0.0.1/?src=longreads">one</a>`),
		frontItem("Itself", "https://longreads.com/2026/12/28/d/", `<a href="https://longreads.com/join?src=longreads">one</a>`))
	if len(got) != 1 || got[0].URL != "https://review-example.org/essay?id=4" || got[0].Title != "Dragon Inn" || got[0].Discussion() != "" {
		t.Fatalf("read %+v", got)
	}
}

func TestLinkedStories(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"bear", "pinboard", "aldaily"} {
		got := readFrontItems(t, source,
			frontItem("One", "https://a-example.org/1?utm_source=x", ""), frontItem("No link", "", ""), frontItem("Script", "javascript:alert(1)", ""),
			frontItem("Comments", "https://news.ycombinator.com/item?id=1", ""), frontItem("Own page", frontFeedNamed(t, source).URL, ""))
		again := readFrontItems(t, source, frontItem("One, renamed", "https://a-example.org/1?utm_source=y", ""))
		if frontLinkKey("https://a-example.org/1?utm_source=x") != frontLinkKey("https://a-example.org/1") {
			t.Error("tracking changes a story's key")
		}
		if len(got) != 1 || len(again) != 1 || len(got[0].Key) != 20 || got[0].Key != again[0].Key {
			t.Errorf("%s: %+v then %+v", source, got, again)
		}
	}
}

// Each minute reads at most one feed, each feed is read when its
// turn comes round, and one that fails does not hold up the rest.
func TestFrontFeedsTakeTurns(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	asked := map[string]int{}
	total := 0
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		asked[r.URL.String()]++
		total++
		if r.URL.Host == "tildes.net" {
			return interestResponse(r, 503, "busy"), nil
		}
		return interestResponse(r, 200, `<?xml version="1.0"?><rss version="2.0"><channel><title>x</title></channel></rss>`), nil
	})
	for minute := range 20 {
		before := total
		_ = h.app.readNextFeed(t.Context(), frontNow.Add(time.Duration(minute)*time.Minute))
		if total > before+1 {
			t.Fatalf("minute %d made %d requests", minute, total-before)
		}
	}
	for _, feed := range frontFeeds {
		want := 1
		if feed.Source == "tildes" {
			want = 2 // Tried again after ten minutes.
		}
		if asked[feed.URL] != want {
			t.Errorf("%s was read %d times in 20 minutes, want %d", feed.Name, asked[feed.URL], want)
		}
	}
	for minute := 20; minute < 12*60; minute++ {
		_ = h.app.readNextFeed(t.Context(), frontNow.Add(time.Duration(minute)*time.Minute))
	}
	for _, feed := range frontFeeds {
		want := 2 // Every six hours.
		switch feed.Source {
		case "tildes":
			continue // Still failing.
		case frontLobsters:
			want = 12
		}
		if asked[feed.URL] != want {
			t.Errorf("%s was read %d times in twelve hours, want %d", feed.Name, asked[feed.URL], want)
		}
	}
}

// Following a short front page means having its stories already. Following
// a busy one does not.
func TestFollowingAFrontPageItself(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	now := time.Now()
	day := now.AddDate(0, 0, -1)
	frontAdd(t, h.store, frontHN, "1", day, "Something else", "https://else-example.org/", 300)
	frontAdd(t, h.store, "longreads", "aa", day, "A darkroom essay", "https://essay-example.org/", 0)
	frontAdd(t, h.store, "tildes", "bb", day, "A darkroom topic", "https://topic-example.org/", 20)
	for _, uid := range []int64{2, 3} {
		if err := h.store.saveInterest(t.Context(), uid, "darkroom"); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.store.Subscribe(t.Context(), 2, []Feed{{URL: "https://longreads.com/feed/", Title: "Longreads"}, {URL: "https://tildes.net/topics.rss", Title: "Tildes"}}, false); err != nil {
		t.Fatal(err)
	}
	mine, theirs := h.request(2, "GET", "/front-pages", nil).Body.String(), h.request(3, "GET", "/front-pages", nil).Body.String()
	if strings.Contains(mine, "A darkroom essay") || !strings.Contains(mine, "A darkroom topic") {
		t.Error("a Longreads reader is offered its stories again, or following Tildes hid it")
	}
	for _, want := range []string{"A darkroom essay", "From Longreads", "20 votes", "Tildes comments"} {
		if !strings.Contains(theirs, want) {
			t.Errorf("the shelf lacks %q", want)
		}
	}
	if strings.Contains(theirs, "Longreads comments") {
		t.Error("links to comments Longreads does not have")
	}
}

func TestEvidenceNamesEveryFrontPage(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	for month, source := range []string{"tildes", "longreads", frontHN, "longreads"} {
		frontAdd(t, s, source, fmt.Sprint(month+1), frontNow.AddDate(0, 0, -30*month-2), "Essay", fmt.Sprintf("https://essay-example.org/%d", month), 0)
	}
	sites, err := s.recurringSites(t.Context(), frontNow)
	if err != nil || len(sites) != 1 || !strings.HasPrefix(sites[0].Evidence(), "On Hacker News, Tildes or Longreads in 4 of the last ") {
		t.Fatalf("%+v %v", sites, err)
	}
}
