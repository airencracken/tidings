// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// profileFeed is an RSS document with the given headlines, newest first,
// an hour apart before at.
func profileFeed(at time.Time, prefix string, titles ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><rss version="2.0"><channel><title>Directory source</title>`)
	for i, title := range titles {
		fmt.Fprintf(&b, `<item><title>%s</title><link>https://source.example.org/%s/%d</link><guid>%s-%d</guid><description>Notes on %s</description><pubDate>%s</pubDate></item>`,
			html.EscapeString(title), prefix, i, prefix, i, html.EscapeString(title), at.Add(-time.Duration(i+1)*time.Hour).UTC().Format(time.RFC1123Z))
	}
	b.WriteString(`</channel></rss>`)
	return b.String()
}

type profileServer struct {
	mu      sync.Mutex
	asked   []string
	headers []http.Header
	reply   func(r *http.Request) (int, string)
}

func (p *profileServer) RoundTrip(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	p.asked = append(p.asked, r.URL.String())
	p.headers = append(p.headers, r.Header.Clone())
	reply := p.reply
	p.mu.Unlock()
	status, body := reply(r)
	resp := interestResponse(r, status, body)
	resp.Header = http.Header{"Content-Type": {"application/rss+xml"}, "Etag": {`"v1"`}}
	return resp, nil
}

func (p *profileServer) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.asked)
}

// profileHarness is a web harness with a one-source directory in an
// enabled category and a stand-in publisher.
func profileHarness(t *testing.T) (*harness, *profileServer, string) {
	t.Helper()
	h := webHarness(t)
	const source = "https://source.example.org/feed"
	tasteExec(t, h.store, "INSERT INTO catalog_categories(name) VALUES('Tech') ON CONFLICT DO NOTHING")
	h.app.Catalog = []Suggestion{{Title: "Directory source", URL: source, Category: "Tech", Language: "English", Description: "A source."}}
	server := &profileServer{reply: func(*http.Request) (int, string) { return 500, "" }}
	h.app.Fetcher.Client.Transport = server
	return h, server, source
}

func storedProfile(t *testing.T, h *harness, url string) (TopicProfile, int64, int) {
	t.Helper()
	var data string
	var checked int64
	var failures int
	if err := h.store.DB.QueryRow("SELECT profile,checked,failures FROM catalog_profiles WHERE url=?", url).Scan(&data, &checked, &failures); err != nil {
		t.Fatal(err)
	}
	var p TopicProfile
	if data != "" {
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			t.Fatal(err)
		}
	}
	return p, checked, failures
}

func keptStories(t *testing.T, h *harness, url string) int {
	t.Helper()
	var n int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM catalog_profile_stories WHERE url=?", url).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestProfileDueSpreadsChecksOverTheWeek(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if !profileDue("https://a.example/feed", 0, now) {
		t.Error("a source never checked is not due")
	}
	spread := map[bool]int{}
	for i := range 500 {
		url := fmt.Sprintf("https://s%d.example/feed", i)
		if profileDue(url, now.Add(-(profileEvery-12*time.Hour)+time.Minute).Unix(), now) {
			t.Fatalf("%s due before six and a half days", url)
		}
		if !profileDue(url, now.Add(-profileEvery-12*time.Hour).Unix(), now) {
			t.Fatalf("%s not due after seven and a half days", url)
		}
		spread[profileDue(url, now.Add(-profileEvery).Unix(), now)]++
	}
	if spread[true] < 100 || spread[false] < 100 {
		t.Errorf("checks bunch together at exactly a week: %v", spread)
	}
	for sources, want := range map[int]int{0: 1, 1: 1, 983: 1, 10080: 1, 10081: 2, 50000: 5} {
		if got := profilesPerCheck(sources); got != want {
			t.Errorf("profilesPerCheck(%d) = %d, want %d", sources, got, want)
		}
	}
}

func TestProfileRefreshGathersStoriesAcrossChecks(t *testing.T) {
	t.Parallel()
	h, server, source := profileHarness(t)
	now := time.Now()
	var first []string
	for i := range 10 {
		first = append(first, fmt.Sprintf("Darkroom chemistry lesson %d", i))
	}
	server.reply = func(*http.Request) (int, string) { return 200, profileFeed(now, "a", first...) }
	if n, err := h.app.refreshProfiles(t.Context(), now); err != nil || n != 1 {
		t.Fatalf("first check: %d %v", n, err)
	}
	p, checked, _ := storedProfile(t, h, source)
	if checked != now.Unix() || p.Stories != 10 || len(p.Headlines) != profileHeadlines {
		t.Fatalf("first profile %+v checked %d", p, checked)
	}
	// Not due again until about a week later.
	if n, err := h.app.refreshProfiles(t.Context(), now.Add(time.Hour)); err != nil || n != 0 || server.count() != 1 {
		t.Fatalf("checked again within the week: %d %v %d", n, err, server.count())
	}
	// A week later the feed lists ten newer stories; the profile keeps all 20.
	later := now.Add(profileEvery + 13*time.Hour)
	var second []string
	for i := range 10 {
		second = append(second, fmt.Sprintf("Film lenses review %d", i))
	}
	server.reply = func(*http.Request) (int, string) { return 200, profileFeed(later, "b", second...) }
	if n, err := h.app.refreshProfiles(t.Context(), later); err != nil || n != 1 {
		t.Fatalf("second check: %d %v", n, err)
	}
	if p, _, _ = storedProfile(t, h, source); p.Stories != 20 || keptStories(t, h, source) != 20 {
		t.Fatalf("the profile did not gather stories across checks: %d stories, %d kept", p.Stories, keptStories(t, h, source))
	}
	words := map[string]bool{}
	for _, term := range p.Terms {
		words[term.Word] = true
	}
	if !words["darkroom"] || !words["lenses"] {
		t.Errorf("profile terms %v lack words from both checks", words)
	}
	if !strings.HasPrefix(p.Headlines[0], "Film lenses review") {
		t.Errorf("headlines %q are not the newest", p.Headlines)
	}
	// The second check sent back the publisher's validator.
	if got := server.headers[len(server.headers)-1].Get("If-None-Match"); got != `"v1"` {
		t.Errorf("If-None-Match %q", got)
	}
}

func TestProfileRefreshKeepsTheNewestStories(t *testing.T) {
	t.Parallel()
	h, _, source := profileHarness(t)
	now := time.Now()
	tasteExec(t, h.store, "INSERT INTO catalog_profiles(url) VALUES(?)", source)
	var entries []Entry
	for i := range profileKept + 15 {
		entries = append(entries, Entry{Key: fmt.Sprint("k", i), Title: fmt.Sprint("Story ", i), Published: now.Add(-time.Duration(i) * time.Hour).Unix()})
	}
	entries = append(entries, Entry{Key: "ancient", Title: "Ancient story", Published: now.Add(-profileKeptFor - time.Hour).Unix()})
	if err := h.store.saveProfileStories(t.Context(), source, entries, "", "", now); err != nil {
		t.Fatal(err)
	}
	if n := keptStories(t, h, source); n != profileKept {
		t.Fatalf("kept %d stories, want %d", n, profileKept)
	}
	var oldest string
	if err := h.store.DB.QueryRow("SELECT title FROM catalog_profile_stories WHERE url=? ORDER BY published LIMIT 1", source).Scan(&oldest); err != nil || oldest != fmt.Sprint("Story ", profileKept-1) {
		t.Fatalf("oldest kept %q %v", oldest, err)
	}
	// Only stories too old to count: the existing profile stays.
	before, _, _ := storedProfile(t, h, source)
	tasteExec(t, h.store, "UPDATE catalog_profile_stories SET published=? WHERE url=?", now.Add(-profileKeptFor-2*time.Hour).Unix(), source)
	if err := h.store.saveProfileStories(t.Context(), source, nil, "", "", now); err != nil {
		t.Fatal(err)
	}
	if after, _, _ := storedProfile(t, h, source); after.Stories != before.Stories || keptStories(t, h, source) != 0 {
		t.Errorf("an emptied source lost its last profile: %+v", after)
	}
}

func TestProfileRefreshUnchangedAndFailedChecks(t *testing.T) {
	t.Parallel()
	h, server, source := profileHarness(t)
	now := time.Now()
	server.reply = func(*http.Request) (int, string) { return 200, profileFeed(now, "a", "Darkroom notes", "Film notes") }
	if _, err := h.app.refreshProfiles(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	first, _, _ := storedProfile(t, h, source)
	week := now.Add(profileEvery + 13*time.Hour)
	server.reply = func(*http.Request) (int, string) { return http.StatusNotModified, "" }
	if n, err := h.app.refreshProfiles(t.Context(), week); err != nil || n != 0 {
		t.Fatalf("not modified: %d %v", n, err)
	}
	if p, checked, failures := storedProfile(t, h, source); checked != week.Unix() || failures != 0 || p.Stories != first.Stories {
		t.Fatalf("not modified changed the profile or missed the check: %+v %d %d", p, checked, failures)
	}
	twoWeeks := week.Add(profileEvery + 13*time.Hour)
	server.reply = func(*http.Request) (int, string) { return http.StatusForbidden, "denied" }
	if n, err := h.app.refreshProfiles(t.Context(), twoWeeks); err != nil || n != 0 {
		t.Fatalf("refused: %d %v", n, err)
	}
	p, checked, failures := storedProfile(t, h, source)
	if checked != twoWeeks.Unix() || failures != 1 || p.Stories != first.Stories {
		t.Fatalf("a refusal lost the profile or was retried at once: %+v %d %d", p, checked, failures)
	}
	if n, _ := h.app.refreshProfiles(t.Context(), twoWeeks.Add(time.Minute)); n != 0 || server.count() != 3 {
		t.Error("a refused source was retried within the week")
	}
}

func TestProfileRefreshHonorsOwnerAndCategories(t *testing.T) {
	t.Parallel()
	h, server, source := profileHarness(t)
	now := time.Now()
	server.reply = func(*http.Request) (int, string) { return 200, profileFeed(now, "a", "Darkroom notes") }
	if on, err := h.store.CatalogRefreshEnabled(t.Context()); err != nil || !on {
		t.Fatalf("directory profiles are not kept up to date by default: %v %v", on, err)
	}
	if err := h.store.SetCatalogRefresh(t.Context(), 2, false); err == nil {
		t.Fatal("a member turned the checks off")
	}
	if err := h.store.SetCatalogRefresh(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	if n, err := h.app.refreshProfiles(t.Context(), now); err != nil || n != 0 || server.count() != 0 {
		t.Fatalf("checked with the switch off: %d %v %d", n, err, server.count())
	}
	if err := h.store.SetCatalogRefresh(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	tasteExec(t, h.store, "DELETE FROM catalog_categories WHERE name='Tech'")
	if n, err := h.app.refreshProfiles(t.Context(), now); err != nil || n != 0 || server.count() != 0 {
		t.Fatalf("checked a category members cannot see: %d %v", n, err)
	}
	tasteExec(t, h.store, "INSERT INTO catalog_categories(name) VALUES('Tech')")
	if n, err := h.app.refreshProfiles(t.Context(), now); err != nil || n != 1 || server.count() != 1 || server.asked[0] != source {
		t.Fatalf("did not check an enabled source: %d %v %v", n, err, server.asked)
	}
}

func TestProfileRefreshUsesFollowedStoriesWithoutFetching(t *testing.T) {
	t.Parallel()
	h, server, source := profileHarness(t)
	now := time.Now()
	feed := recommendationSource(t, h.store, 2, "followed", false)
	tasteExec(t, h.store, "UPDATE feeds SET url=? WHERE id=?", source, feed.ID)
	for i := range 6 {
		recommendationStory(t, h.store, feed.ID, 0, fmt.Sprintf("Darkroom chemistry lesson %d", i), now.Add(-time.Duration(i+1)*time.Hour))
	}
	recommendationStory(t, h.store, feed.ID, 3, "Private beekeeping import", now.Add(-time.Minute))
	if n, err := h.app.refreshProfiles(t.Context(), now); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if server.count() != 0 {
		t.Fatal("fetched a source whose stories are already here")
	}
	p, _, _ := storedProfile(t, h, source)
	if p.Stories != 6 || strings.Contains(strings.Join(p.Headlines, " "), "beekeeping") {
		t.Fatalf("followed profile %+v includes a private import or misses stories", p)
	}
}

// Discover ranks with this server's profiles, over the shipped snapshot,
// and picks up a refresh without a restart.
func TestDiscoverUsesServerProfiles(t *testing.T) {
	t.Parallel()
	h, server, _ := profileHarness(t)
	now := time.Now()
	page := func() string {
		w := h.request(2, "GET", "/discover?q=Directory+source&language=English", nil)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	if strings.Contains(page(), "Fresh darkroom headline") {
		t.Fatal("a headline before any check")
	}
	server.reply = func(*http.Request) (int, string) {
		return 200, profileFeed(now, "a", "Fresh darkroom headline", "Another one")
	}
	if _, err := h.app.refreshProfiles(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	body := page()
	if !strings.Contains(body, "Fresh darkroom headline") || !strings.Contains(body, "As of "+now.UTC().Format("January 2, 2006")) {
		t.Fatal("Discover did not use the refreshed profile")
	}
	set, err := h.app.profiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(set.profiles) < len(catalogProfiles()) {
		t.Error("server profiles replaced the shipped snapshot instead of adding to it")
	}
}

func TestSaveProfileStoriesIsAtomic(t *testing.T) {
	t.Parallel()
	h, _, source := profileHarness(t)
	now := time.Now()
	tasteExec(t, h.store, "INSERT INTO catalog_profiles(url) VALUES(?)", source)
	tasteExec(t, h.store, `CREATE TRIGGER profile_refuse BEFORE UPDATE ON catalog_profiles BEGIN SELECT RAISE(ABORT,'refused'); END`)
	err := h.store.saveProfileStories(t.Context(), source, []Entry{{Key: "a", Title: "A story", Published: now.Unix()}}, `"e"`, "", now)
	if err == nil {
		t.Fatal("the failing update went unnoticed")
	}
	if keptStories(t, h, source) != 0 {
		t.Fatal("stories were kept without their profile")
	}
}

func TestSaveProfileStoriesAdversarialEntries(t *testing.T) {
	t.Parallel()
	h, _, source := profileHarness(t)
	now := time.Now()
	tasteExec(t, h.store, "INSERT INTO catalog_profiles(url) VALUES(?)", source)
	entries := []Entry{
		{Key: "", URL: "", Title: "", Published: now.Unix()},
		{Key: strings.Repeat("k", 5000), Title: strings.Repeat("ẞ", 5000), Body: strings.Repeat("<b>x</b>", 5000), Published: now.Unix()},
		{Key: "future", Title: "From the future", Published: now.Add(72 * time.Hour).Unix()},
		{Key: "script", Title: "<script>alert(1)</script>Real title", Published: now.Unix()},
		{Key: "nul", Title: "a\x00b", Published: now.Unix()},
	}
	if err := h.store.saveProfileStories(t.Context(), source, entries, strings.Repeat("e", 5000), strings.Repeat("m", 500), now); err != nil {
		t.Fatal(err)
	}
	var future int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM catalog_profile_stories WHERE key='future'").Scan(&future); err != nil || future != 0 {
		t.Error("kept a story dated days ahead")
	}
	p, _, _ := storedProfile(t, h, source)
	for _, headline := range p.Headlines {
		if strings.Contains(headline, "<script") {
			t.Errorf("headline kept markup: %q", headline)
		}
	}
}

func TestCatalogProfileSchemaRejectsBadRows(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	for _, statement := range []string{
		"INSERT INTO catalog_profiles(url) VALUES('')",
		"INSERT INTO catalog_profiles(url,profile) VALUES('https://a.example','not json')",
		"INSERT INTO catalog_profiles(url,checked) VALUES('https://a.example',-1)",
		"INSERT INTO catalog_profile_stories(url,key,title,body,published) VALUES('https://missing.example','k','t','',1)",
		"UPDATE instance_options SET catalog_refresh=2",
	} {
		if _, err := s.DB.Exec(statement); err == nil {
			t.Errorf("accepted %s", statement)
		}
	}
}

func TestAdminDiscoveryProfilesSwitch(t *testing.T) {
	t.Parallel()
	h, _, _ := profileHarness(t)
	admin := h.request(1, "GET", "/admin", nil).Body.String()
	for _, want := range []string{`id="discovery-profiles"`, "0 of 1 directory sources profiled on this server.", `name="enabled" value="true" checked`, `action="/admin/discovery"`} {
		if !strings.Contains(admin, want) {
			t.Errorf("admin page lacks %q", want)
		}
	}
	if w := h.request(2, "POST", "/admin/discovery", url.Values{}); w.Code != http.StatusForbidden {
		t.Errorf("a member changed the switch: %d", w.Code)
	}
	if w := h.request(1, "POST", "/admin/discovery", url.Values{"csrf": {"bogus"}}); w.Code != http.StatusForbidden {
		t.Errorf("a forged form changed the switch: %d", w.Code)
	}
	for _, bad := range []url.Values{{"enabled": {"yes"}}, {"enabled": {"true", "true"}}} {
		if w := h.request(1, "POST", "/admin/discovery", bad); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", bad, w.Code)
		}
	}
	w := h.request(1, "POST", "/admin/discovery", url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin?notice=discovery-profiles#discovery-profiles" {
		t.Fatalf("turning off: %d %s", w.Code, w.Header().Get("Location"))
	}
	if on, _ := h.store.CatalogRefreshEnabled(t.Context()); on {
		t.Fatal("still on")
	}
	if strings.Contains(h.request(1, "GET", "/admin", nil).Body.String(), `name="enabled" value="true" checked><span>Keep directory`) {
		t.Error("the admin page shows the switch on")
	}
	if w := h.request(1, "POST", "/admin/discovery", url.Values{"enabled": {"true"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if on, _ := h.store.CatalogRefreshEnabled(t.Context()); !on {
		t.Fatal("not back on")
	}
}

// Checks run one at a time: a tick that comes while one is running skips.
func TestStartProfileRefreshRunsOneAtATime(t *testing.T) {
	t.Parallel()
	h, server, _ := profileHarness(t)
	release := make(chan struct{})
	server.reply = func(*http.Request) (int, string) {
		<-release
		return 200, profileFeed(time.Now(), "a", "Darkroom notes")
	}
	now := time.Now()
	h.app.StartProfileRefresh(now)
	deadline := time.Now().Add(5 * time.Second)
	for server.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	h.app.StartProfileRefresh(now)
	h.app.StartProfileRefresh(now)
	close(release)
	h.app.wg.Wait()
	if server.count() != 1 {
		t.Fatalf("%d checks ran for one due source", server.count())
	}
}
