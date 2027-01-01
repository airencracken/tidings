// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var frontNow = time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)

func frontDate(back int) string { return frontNow.AddDate(0, 0, -back).Format(dayLayout) }

type hnHit struct {
	ID     string `json:"objectID"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Points int    `json:"points"`
	Posted int64  `json:"created_at_i"`
}

// frontServer stands in for Hacker News' search, Lobsters' feed and every
// other site.
type frontServer struct {
	mu    sync.Mutex
	asked []*url.URL
	hits  func(from, to int64) []hnHit
	least []string
	fails bool
	feed  string
	sites map[string]string
}

var hnWindow = regexp.MustCompile(`^created_at_i>=(\d+),created_at_i<(\d+),points>=(\d+)$`)

func (f *frontServer) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, r.URL)
	reply := func(status int, kind, body string) (*http.Response, error) {
		resp := interestResponse(r, status, body)
		resp.Header = http.Header{"Content-Type": {kind}}
		return resp, nil
	}
	switch {
	case f.fails:
		return reply(503, "text/plain", "busy")
	case r.URL.Host == "hn.algolia.com":
		m := hnWindow.FindStringSubmatch(r.URL.Query().Get("numericFilters"))
		if m == nil {
			return reply(400, "text/plain", "bad filter")
		}
		from, _ := strconv.ParseInt(m[1], 10, 64)
		to, _ := strconv.ParseInt(m[2], 10, 64)
		f.least = append(f.least, m[3])
		body, _ := json.Marshal(map[string]any{"hits": append([]hnHit{}, f.hits(from, to)...)})
		return reply(200, "application/json", string(body))
	case r.URL.Host == "lobste.rs":
		return reply(200, "application/rss+xml", f.feed)
	}
	if body, ok := f.sites[r.URL.String()]; ok {
		if strings.HasPrefix(body, "<?xml") {
			return reply(200, "application/rss+xml", body)
		}
		return reply(200, "text/html", body)
	}
	return reply(404, "text/plain", "")
}

func (f *frontServer) count(host string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, u := range f.asked {
		if u.Host == host {
			n++
		}
	}
	return n
}

func frontHarness(t *testing.T) (*harness, *frontServer) {
	t.Helper()
	h := webHarness(t)
	if err := h.store.SetFrontPages(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	server := &frontServer{hits: func(int64, int64) []hnHit { return nil }, feed: `<?xml version="1.0"?><rss version="2.0"><channel><title>Lobsters</title></channel></rss>`, sites: map[string]string{}}
	h.app.Fetcher.Client.Transport = server
	return h, server
}

// frontAdd stores a front page story back days before frontNow, on the
// calendar of now.
func frontAdd(t *testing.T, s *Store, source, key string, day time.Time, title, address string, points int) {
	t.Helper()
	f, ok := newFrontStory(source, key, title, address, points, day)
	if !ok {
		t.Fatalf("not a story: %q %q", title, address)
	}
	if err := s.saveFrontStories(t.Context(), source, []frontStory{f}, []string{f.Day}, "", "", day); err != nil {
		t.Fatal(err)
	}
}

func frontCount(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(query, err)
	}
	return n
}

func TestNewFrontStoryAdversarialInput(t *testing.T) {
	t.Parallel()
	for _, bad := range []struct{ key, title, address string }{
		{"", "A title", "https://a-example.org/x"}, {"../../x", "A title", "https://a-example.org/x"}, {strings.Repeat("1", 21), "A title", "https://a-example.org/x"},
		{"1", "", "https://a-example.org/x"}, {"1", " \x00 ", "https://a-example.org/x"}, {"1", "A title", ""}, {"1", "A title", "javascript:alert(1)"},
		{"1", "A title", "http://127.0.0.1/admin"}, {"1", "A title", "https://user:pass@a-example.org/"}, {"1", "A title", "//a-example.org"},
		{"1", "Ask HN: a question", "https://news.ycombinator.com/item?id=1"},
	} {
		if f, ok := newFrontStory(frontHN, bad.key, bad.title, bad.address, 200, frontNow); ok {
			t.Errorf("accepted %q as %+v", bad, f)
		}
	}
	f, ok := newFrontStory(frontHN, "42", "<b>Bold</b> "+strings.Repeat("é", 500), "https://WWW.Example.org/a?utm_source=hn&id=3", -5, frontNow)
	if !ok || strings.Contains(f.Title, "<b>") || len([]rune(f.Title)) > 300 || f.Site != "example.org" || f.Points != 0 || strings.Contains(f.URL, "utm_source") || !strings.Contains(f.URL, "id=3") {
		t.Errorf("cleaned to %+v, %v", f, ok)
	}
	if f.Discussion() != "https://news.ycombinator.com/item?id=42" {
		t.Error(f.Discussion())
	}
}

func TestLobstersStories(t *testing.T) {
	t.Parallel()
	feed, err := ParseFeed([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>Lobsters</title>
<item><title>Tiny FPGA</title><link>https://boards-example.org/fpga</link><guid>https://lobste.rs/s/my0gqz</guid><pubDate>Mon, 28 Dec 2026 19:08:58 -0600</pubDate><description>&lt;p&gt;&lt;a href="https://lobste.rs/s/my0gqz/tiny_fpga"&gt;Comments&lt;/a&gt;&lt;/p&gt;</description></item>
<item><title>A question</title><link>https://lobste.rs/s/abc123/a_question</link><guid>https://lobste.rs/s/abc123</guid><description>&lt;a href="https://lobste.rs/s/abc123/a_question"&gt;Comments&lt;/a&gt;</description></item>
<item><title>No comments link</title><link>https://boards-example.org/none</link><guid>x</guid><description>&lt;a href="https://evil-example.org/s/abc"&gt;Comments&lt;/a&gt;</description></item>
</channel></rss>`), frontFeeds[0].URL, frontNow)
	if err != nil {
		t.Fatal(err)
	}
	got := frontFeeds[0].stories(feed.Entries, frontNow)
	if len(got) != 1 || got[0].Key != "my0gqz" || got[0].Site != "boards-example.org" || got[0].Day != "2026-12-29" || got[0].Discussion() != "https://lobste.rs/s/my0gqz" {
		t.Fatalf("read %+v", got)
	}
}

// Whatever has been read, the next request covers a run of at most a week
// of finished days not yet read, and asking until none are missing reads
// each day of the year exactly once.
func TestMissingDaysProperty(t *testing.T) {
	t.Parallel()
	source := rand.New(rand.NewPCG(3, 9))
	for range 60 {
		now := frontNow.Add(time.Duration(source.IntN(48*60)) * time.Minute)
		have := map[string]bool{}
		for back := range frontHistory {
			if source.IntN(3) > 0 {
				have[now.AddDate(0, 0, -back).Format(dayLayout)] = true
			}
		}
		before := len(have)
		for range frontHistory + 1 {
			first, last, ok := missingDays(have, now)
			if !ok {
				break
			}
			if last.Before(first) || last.Sub(first) > (frontSpan-1)*24*time.Hour {
				t.Fatalf("asked for %s to %s", first, last)
			}
			if now.Sub(last.AddDate(0, 0, 1)) < frontSettles {
				t.Fatalf("at %s asked for %s, which has not settled", now, last)
			}
			for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
				if have[d.Format(dayLayout)] {
					t.Fatalf("asked for %s again", d)
				}
				have[d.Format(dayLayout)] = true
			}
		}
		if _, _, ok := missingDays(have, now); ok || len(have) < before || len(have) < frontHistory {
			t.Fatalf("%d days read; more missing: %v", len(have), ok)
		}
	}
}

func TestReadingHackerNewsFillsTheYearThenAsksHourly(t *testing.T) {
	t.Parallel()
	h, server := frontHarness(t)
	server.hits = func(from, to int64) []hnHit {
		var hits []hnHit
		for at := from; at < to; at += 86400 {
			id := strconv.FormatInt(at/86400, 10)
			hits = append(hits, hnHit{id, "Story " + id, "https://site" + id + "-example.org/", 150, at + 60},
				hnHit{"9" + id, "Low", "https://low-example.org/" + id, 20, at + 60}, hnHit{"8" + id, "Outside", "https://outside-example.org/" + id, 500, to + 5})
		}
		return hits
	}
	for range 80 {
		if err := h.app.readHN(t.Context(), frontNow); err != nil {
			t.Fatal(err)
		}
	}
	if n := server.count("hn.algolia.com"); n != 53 {
		t.Errorf("%d requests, want one for today and 52 for the year", n)
	}
	if n := frontCount(t, h.store, "SELECT count(*) FROM frontpage_stories"); n != frontHistory+1 {
		t.Errorf("%d stories kept, want one a day", n)
	}
	if n := frontCount(t, h.store, "SELECT count(*) FROM frontpage_stories WHERE day=?", frontDate(0)); n != 1 {
		t.Error("did not read today")
	}
	if have, err := h.store.frontDays(t.Context(), frontHN); err != nil || have[frontDate(0)] || !have[frontDate(1)] {
		t.Errorf("today was marked complete, or yesterday was not: %v", err)
	}
	for step := range 24 * 6 {
		if err := h.app.readHN(t.Context(), frontNow.Add(time.Duration(step)*10*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if n := server.count("hn.algolia.com"); n != 53+23+1 {
		t.Errorf("%d requests after another day, want 23 more for the open days and one for the day that settled", n)
	}
	q := server.asked[0].Query()
	if len(q) != 5 || q.Get("tags") != "story" {
		t.Errorf("sent more than the search needs: %v", q)
	}
}

// When a week holds more stories than one answer, the newest day is asked
// for alone rather than marking days complete that are not.
func TestReadingHackerNewsNarrowsAFullAnswer(t *testing.T) {
	t.Parallel()
	h, server := frontHarness(t)
	server.hits = func(from, to int64) []hnHit {
		hits := make([]hnHit, 0, frontAnswers)
		n := 10
		if to-from > 86400 {
			n = frontAnswers
		}
		for i := range n {
			hits = append(hits, hnHit{strconv.Itoa(i + 1), "Story", fmt.Sprintf("https://s%d-example.org/", i), 150, to - 60})
		}
		return hits
	}
	for range 2 { // The first reads today.
		if err := h.app.readHN(t.Context(), frontNow); err != nil {
			t.Fatal(err)
		}
	}
	have, err := h.store.frontDays(t.Context(), frontHN)
	if err != nil || len(have) != 1 || !have[frontDate(1)] {
		t.Fatalf("complete days %v, %v", have, err)
	}
}

func TestFrontPageFailuresBackOffAndKeepWhatWasRead(t *testing.T) {
	t.Parallel()
	h, server := frontHarness(t)
	frontAdd(t, h.store, frontHN, "1", frontNow.AddDate(0, 0, -9), "Kept", "https://kept-example.org/", 200)
	server.fails = true
	if h.app.readHN(t.Context(), frontNow) == nil || h.app.readNextFeed(t.Context(), frontNow) == nil {
		t.Fatal("a failure was not reported")
	}
	// Today and the past are asked for apart, so the past fails once too.
	if h.app.readHN(t.Context(), frontNow) == nil {
		t.Fatal("a failure was not reported")
	}
	for minute := range 9 {
		at := frontNow.Add(time.Duration(minute) * time.Minute)
		if err := h.app.readHN(t.Context(), at); err != nil {
			t.Fatal(err)
		}
		// Each minute tries the next feed, so these fail too.
		_ = h.app.readNextFeed(t.Context(), at)
	}
	if hn, lobsters := server.count("hn.algolia.com"), server.count("lobste.rs"); hn != 2 || lobsters != 1 {
		t.Fatalf("asked %d and %d times within ten minutes of failing", hn, lobsters)
	}
	server.fails = false
	for range 2 {
		if err := h.app.readHN(t.Context(), frontNow.Add(11*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if n := frontCount(t, h.store, "SELECT count(*) FROM frontpage_stories WHERE title='Kept'"); n != 1 {
		t.Error("a failure lost a story")
	}
	if n := frontCount(t, h.store, "SELECT sum(failures) FROM frontpage_sources WHERE source LIKE 'hn%'"); n != 0 {
		t.Error("still counted as failing")
	}
	for _, state := range []frontSourceState{{Failures: 1 << 40, Checked: frontNow.Unix()}} {
		if !state.waits(frontNow.Add(11*time.Hour)) || state.waits(frontNow.Add(13*time.Hour)) {
			t.Error("the longest wait is not twelve hours")
		}
	}
}

func TestReadingHackerNewsRefusesAnAnswerWithoutStories(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", "{}", `{"hits":null}`, `[]`, `{"hits":[{"objectID":7}]}`, "<html>"} {
		h, _ := frontHarness(t)
		h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) { return interestResponse(r, 200, body), nil })
		for range 2 {
			if err := h.app.readHN(t.Context(), frontNow); err == nil {
				t.Errorf("%q was read as an answer", body)
			}
		}
		if n := frontCount(t, h.store, "SELECT count(*) FROM frontpage_days"); n != 0 {
			t.Errorf("%q marked %d days complete", body, n)
		}
	}
}

// A failed write leaves neither stories nor a day marked complete.
func TestSavingFrontStoriesIsAtomic(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	tasteExec(t, s, `CREATE TRIGGER front_refuse BEFORE INSERT ON frontpage_days BEGIN SELECT RAISE(ABORT,'refused'); END`)
	f, _ := newFrontStory(frontHN, "1", "Title", "https://a-example.org/", 200, frontNow)
	if err := s.saveFrontStories(t.Context(), frontHN, []frontStory{f}, []string{f.Day}, "", "", frontNow); err == nil {
		t.Fatal("the refused write succeeded")
	}
	for _, table := range []string{"frontpage_stories", "frontpage_days", "frontpage_sources"} {
		if n := frontCount(t, s, "SELECT count(*) FROM "+table); n != 0 {
			t.Errorf("%s holds %d rows of a failed write", table, n)
		}
	}
}

func TestLobstersStoriesKeepTheirFirstDayAndOldOnesGo(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	frontAdd(t, s, frontLobsters, "old1", frontNow.AddDate(0, 0, -frontHistory-20), "Old", "https://old-example.org/", 0)
	frontAdd(t, s, frontLobsters, "abc", frontNow.AddDate(0, 0, -1), "First title", "https://a-example.org/", 0)
	frontAdd(t, s, frontLobsters, "abc", frontNow, "Better title", "https://a-example.org/", 0)
	var day, title string
	if err := s.DB.QueryRow("SELECT day,title FROM frontpage_stories WHERE key='abc'").Scan(&day, &title); err != nil || day != frontDate(1) || title != "Better title" {
		t.Errorf("%s %s %v", day, title, err)
	}
	if n := frontCount(t, s, "SELECT count(*) FROM frontpage_stories WHERE key='old1'"); n != 0 {
		t.Error("a story older than the history was kept")
	}
}

func TestFrontPagesOffContactsNobody(t *testing.T) {
	t.Parallel()
	h, server := frontHarness(t)
	if err := h.store.SetFrontPages(t.Context(), 2, false); err == nil {
		t.Fatal("a member turned the front pages off")
	}
	if err := h.store.SetFrontPages(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	h.app.StartFrontPages(frontNow)
	h.app.wg.Wait()
	if len(server.asked) != 0 {
		t.Fatalf("contacted %v", server.asked)
	}
	for _, path := range []string{"/front-pages", "/discover/recurring"} {
		if w := h.request(2, "GET", path, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Front pages are turned off") {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if strings.Contains(h.request(2, "GET", "/", nil).Body.String(), `href="/front-pages"`) {
		t.Error("the shelf is still linked")
	}
	if err := h.store.SetFrontPages(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	h.app.StartFrontPages(frontNow)
	h.app.wg.Wait()
	if server.count("hn.algolia.com") != 1 || server.count("lobste.rs") != 1 {
		t.Errorf("contacted %v", server.asked)
	}
	if !strings.Contains(h.request(2, "GET", "/", nil).Body.String(), `href="/front-pages"`) {
		t.Error("the shelf is not linked")
	}
}

func TestFrontPageSchemaRejectsBadRows(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	for _, statement := range []string{
		"INSERT INTO frontpage_stories VALUES('Not a name','1','2026-01-01','t','https://a-example.org','a-example.org',1)",
		"INSERT INTO frontpage_stories VALUES('hn','../1','2026-01-01','t','https://a-example.org','a-example.org',1)",
		"INSERT INTO frontpage_stories VALUES('hn','1','yesterday','t','https://a-example.org','a-example.org',1)",
		"INSERT INTO frontpage_stories VALUES('hn','1','2026-01-01','','https://a-example.org','a-example.org',1)",
		"INSERT INTO frontpage_stories VALUES('hn','1','2026-01-01','t','https://a-example.org','a-example.org',-1)",
		"INSERT INTO frontpage_days VALUES('hn','1')",
		"INSERT INTO frontpage_picks VALUES(2,'2026-01-01','not json')",
		"INSERT INTO frontpage_picks VALUES(999,'2026-01-01','[]')",
		"INSERT INTO frontpage_sites(site,checked,profile) VALUES('a-example.org',1,'not json')",
		"UPDATE instance_options SET frontpages=2",
	} {
		if _, err := s.DB.Exec(statement); err == nil {
			t.Errorf("accepted %s", statement)
		}
	}
}

func TestFrontPagesMigrationFromSchema32(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	want := schemaDump(t, s.DB)
	tasteExec(t, s, `DROP TABLE frontpage_hidden; DROP TABLE frontpage_picks; DROP TABLE frontpage_sites; DROP TABLE frontpage_stories; DROP TABLE frontpage_days; DROP TABLE frontpage_sources;
 ALTER TABLE instance_options DROP COLUMN frontpages; ALTER TABLE instance_options DROP COLUMN wander_refresh; ALTER TABLE instance_options DROP COLUMN link_places; DROP TABLE small_web_checks; DROP TABLE name_fixes; DROP TABLE topic_fixes; DROP TABLE guessed_topics; DROP TABLE followed_names; DROP TABLE story_splits; PRAGMA user_version=32`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	if got := schemaDump(t, upgraded.DB); !slices.Equal(got, want) {
		t.Errorf("upgraded schema differs:\n got %q\nwant %q", got, want)
	}
	if on, err := upgraded.FrontPagesEnabled(t.Context()); err != nil || on {
		t.Errorf("front pages after an upgrade: %v %v", on, err)
	}
}

func TestAdminFrontPagesSwitch(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	admin := h.request(1, "GET", "/admin", nil).Body.String()
	for _, want := range []string{`id="front-pages"`, "0 days of Hacker News read, and 0 recurring sites found with a feed.", "hn.algolia.com", `action="/admin/front-pages"`} {
		if !strings.Contains(admin, want) {
			t.Errorf("admin page lacks %q", want)
		}
	}
	tasteExec(t, h.store, "INSERT INTO frontpage_sources(source,checked,failures) VALUES('lobsters',1,3)")
	if !strings.Contains(h.request(1, "GET", "/admin", nil).Body.String(), "Lobsters has not answered") {
		t.Error("the owner is not told Lobsters is failing")
	}
	tasteExec(t, h.store, "INSERT INTO frontpage_sources(source,checked,failures) VALUES('hn',1,3),('hntoday',1,3)")
	if got, err := h.store.frontStatus(t.Context()); err != nil || !slices.Equal(got.Failing, []string{"Hacker News", "Lobsters"}) {
		t.Errorf("failing: %v %v", got.Failing, err)
	}
	if w := h.request(2, "POST", "/admin/front-pages", url.Values{}); w.Code != http.StatusForbidden {
		t.Errorf("a member changed the switch: %d", w.Code)
	}
	if w := h.request(1, "POST", "/admin/front-pages", url.Values{"csrf": {"bogus"}}); w.Code != http.StatusForbidden {
		t.Errorf("a forged form changed the switch: %d", w.Code)
	}
	for _, bad := range []url.Values{{"enabled": {"yes"}}, {"enabled": {"true", "true"}}} {
		if w := h.request(1, "POST", "/admin/front-pages", bad); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", bad, w.Code)
		}
	}
	for _, on := range []bool{false, true} {
		form := url.Values{}
		if on {
			form.Set("enabled", "true")
		}
		if w := h.request(1, "POST", "/admin/front-pages", form); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin?notice=front-pages#front-pages" {
			t.Fatalf("%v: %d %s", on, w.Code, w.Header().Get("Location"))
		}
		if got, err := h.store.FrontPagesEnabled(t.Context()); err != nil || got != on {
			t.Errorf("switch is %v, want %v: %v", got, on, err)
		}
	}
}

// Front pages contact other sites, so only the owner's own choice starts
// them: not a new server, and not an upgrade.
func TestFrontPagesStartOff(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	server := &frontServer{hits: func(int64, int64) []hnHit { return nil }}
	h.app.Fetcher.Client.Transport = server
	h.app.StartFrontPages(frontNow)
	h.app.wg.Wait()
	if len(server.asked) != 0 {
		t.Fatalf("a new server contacted %v", server.asked)
	}
	admin := h.request(1, "GET", "/admin", nil).Body.String()
	for _, feed := range frontFeeds {
		if !strings.Contains(admin, hostOf(feed.URL)) {
			t.Errorf("the owner is not told that %s would be contacted", hostOf(feed.URL))
		}
	}
	if strings.Contains(admin, "of Hacker News read") {
		t.Error("the switch reports progress while off")
	}
	const link = `href="/admin#front-pages"`
	for _, path := range []string{"/discover", "/front-pages", "/discover/recurring"} {
		if !strings.Contains(h.request(1, "GET", path, nil).Body.String(), link) {
			t.Errorf("%s does not tell the owner where to turn them on", path)
		}
		if strings.Contains(h.request(2, "GET", path, nil).Body.String(), link) {
			t.Errorf("%s sends a member to a page only the owner can open", path)
		}
	}
	if err := h.store.SetFrontPages(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.request(1, "GET", "/discover", nil).Body.String(), link) {
		t.Error("Discover still asks the owner to turn them on")
	}
}
