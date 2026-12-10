// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/quick"
	"time"

	"github.com/airencracken/comfylib/token"
)

const episodeAddress = "https://media.example.org/shows/ep-12.mp3"

// podcastFixture gives alice (2) a subscribed feed with one 45-minute
// episode and one plain story.
func podcastFixture(t *testing.T) (*harness, Feed, int64, int64) {
	t.Helper()
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "evening-radio", false)
	now := time.Now().Unix()
	applyRepeatStories(t, h.store, feed,
		Entry{Key: "ep-12", Title: "Episode 12: winter gardens", URL: "https://example.org/shows/12", Body: "Show notes.", Published: now, AudioURL: episodeAddress, AudioType: "audio/mpeg", AudioDuration: 45 * 60},
		Entry{Key: "notes", Title: "A plain story", URL: "https://example.org/notes", Body: "No audio here.", Published: now - 10})
	return h, feed, repeatID(t, h.store, feed, "ep-12"), repeatID(t, h.store, feed, "notes")
}

func TestParseFeedFindsEpisodes(t *testing.T) {
	t.Parallel()
	feed := `<?xml version="1.0"?><rss xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd" xmlns:media="http://search.yahoo.com/mrss/"><channel><title>Radio</title>
<item><title>RSS</title><link>https://example.org/1</link><enclosure url="https://cdn.example.org/a.mp3" type="audio/mpeg" length="100"/><itunes:duration>1:02:03</itunes:duration></item>
<item><title>Image first</title><link>https://example.org/2</link><enclosure url="https://cdn.example.org/cover.jpg" type="image/jpeg"/><media:content url="/audio/b.m4a" type="audio/x-m4a" medium="audio" duration="754"/></item>
<item><title>Video only</title><link>https://example.org/3</link><enclosure url="https://cdn.example.org/c.mp3" type="video/mp4"/><media:content url="https://cdn.example.org/c2.mp3" medium="video"/></item>
<item><title>Script</title><link>https://example.org/4</link><enclosure url="javascript:alert(1)" type="audio/mpeg"/></item>
<item><title>Untyped</title><link>https://example.org/5</link><enclosure url="https://cdn.example.org/d.ogg"/><itunes:duration>bogus</itunes:duration></item>
<item><title>Group</title><link>https://example.org/6</link><media:group><media:content url="https://cdn.example.org/e.opus" type="audio/ogg; codecs=opus"/></media:group><itunes:duration>95</itunes:duration></item>
</channel></rss>`
	parsed, err := ParseFeed([]byte(feed), "https://radio.example.org/feed.xml", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := []episode{
		{"https://cdn.example.org/a.mp3", "audio/mpeg", 3723},
		{"https://radio.example.org/audio/b.m4a", "audio/x-m4a", 754},
		{},
		{},
		{"https://cdn.example.org/d.ogg", "audio/ogg", 0},
		{"https://cdn.example.org/e.opus", "audio/ogg", 95},
	}
	if len(parsed.Entries) != len(want) {
		t.Fatalf("parsed %d entries", len(parsed.Entries))
	}
	for i, e := range parsed.Entries {
		if got := (episode{e.AudioURL, e.AudioType, e.AudioDuration}); got != want[i] {
			t.Errorf("%s: got %+v, want %+v", e.Title, got, want[i])
		}
	}
	atom := `<feed xmlns="http://www.w3.org/2005/Atom"><title>A</title><entry><title>Atom</title><id>1</id><link href="https://example.org/a"/><link rel="enclosure" type="audio/mpeg" href="https://cdn.example.org/atom.mp3"/></entry></feed>`
	parsed, err = ParseFeed([]byte(atom), "https://example.org/feed", time.Now())
	if err != nil || len(parsed.Entries) != 1 || parsed.Entries[0].AudioURL != "https://cdn.example.org/atom.mp3" {
		t.Fatalf("Atom enclosure not found: %+v %v", parsed.Entries, err)
	}
}

func TestEpisodeURLRejectsAdversarialAddresses(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"javascript:alert(1)", "JavaScript:alert(1)", " javascript:alert(1)", "data:audio/mpeg;base64,AAAA", "file:///etc/passwd",
		"ftp://example.org/a.mp3", "blob:https://example.org/x", "vbscript:x", "about:blank", "//",
		"https://user:pass@example.org/a.mp3", "https://example.org:8443/a.mp3", "http://localhost/a.mp3", "http://LOCALHOST./a.mp3",
		"http://printer.local/a.mp3", "http://media.localhost/a.mp3", "http://db.internal/a.mp3", "http://127.0.0.1/a.mp3", "http://10.0.0.5/a.mp3", "http://192.168.1.1/a.mp3",
		"http://169.254.169.254/latest", "http://[::1]/a.mp3", "http://[fd00::1]/a.mp3", "http://0.0.0.0/a.mp3", "http://nas/a.mp3",
		"https://example.org/a\r\nb.mp3", "https://example.org/\x00.mp3", "https://example.org\\@evil.org/a.mp3",
		"https://example.org/" + strings.Repeat("a", 2048) + ".mp3", "", "   ", "https://", "http:/example.org/a.mp3",
	} {
		if address, ok := episodeURL(raw, "https://feeds.example.org/feed.xml"); ok {
			t.Errorf("accepted %q as %q", raw, address)
		}
	}
	for raw, want := range map[string]string{
		"https://Media.Example.org/a.mp3#t=10": "https://media.example.org/a.mp3",
		"/a.mp3":                               "https://feeds.example.org/a.mp3",
		"http://93.184.215.14/a.mp3":           "http://93.184.215.14/a.mp3",
		"https://example.org:443/a.mp3?x=1":    "https://example.org:443/a.mp3?x=1",
	} {
		if got, ok := episodeURL(raw, "https://feeds.example.org/feed.xml"); !ok || got != want {
			t.Errorf("%q gave %q %v, want %q", raw, got, ok, want)
		}
	}
}

func TestEpisodeDuration(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]int64{
		"3600": 3600, "3600.9": 3600, "45:00": 2700, "1:02:03": 3723, "01:02:03": 3723, " 95 ": 95, "0": 0, "": 0,
		"-5": 0, "1:60": 0, "1:-1:00": 0, "1:1.5:00": 0, "NaN": 0, "Inf": 0, "1e3": 0, "1:2:3:4": 0, "abc": 0,
		"360001": 0, "100:00:01": 0, "::": 0, "+5": 0, strings.Repeat("9", 40): 0,
	} {
		if got := episodeDuration(raw); got != want {
			t.Errorf("%q gave %d, want %d", raw, got, want)
		}
	}
	roundTrip := func(seconds uint32) bool {
		s := int64(seconds%maxEpisodeSeconds) + 1
		return episodeDuration(clock(s)) == s && episodeDuration(fmt.Sprint(s)) == s
	}
	bounded := func(raw string) bool {
		d := episodeDuration(raw)
		return d >= 0 && d <= maxEpisodeSeconds
	}
	if err := quick.Check(roundTrip, nil); err != nil {
		t.Fatal(err)
	}
	if err := quick.Check(bounded, nil); err != nil {
		t.Fatal(err)
	}
}

func TestListeningInputParsing(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]int{"1": 100, "1x": 100, "0.5": 50, "1.25": 125, "2": 200, "1.75": 175} {
		if got, err := parseSpeed(raw); err != nil || got != want {
			t.Errorf("speed %q gave %d %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "0", "0.3", "1.1", "1.255", "2.5", "-1", "NaN", "Inf", "fast", "100"} {
		if _, err := parseSpeed(raw); err == nil {
			t.Errorf("speed %q accepted", raw)
		}
	}
	for _, raw := range []string{"", "-1", "-0.5", "NaN", "Inf", "-Inf", "ten", "1,5"} {
		if _, err := parseSeconds(raw); err == nil {
			t.Errorf("position %q accepted", raw)
		}
	}
	if got, err := parseSeconds("1e12"); err != nil || got != maxEpisodeSeconds {
		t.Fatal("huge position not bounded")
	}
	clamped := func(position, known, reported int64) bool {
		known = int64(math.Abs(float64(known % maxEpisodeSeconds)))
		p, d := clampPosition(position, known, reported)
		if p < 0 || p > maxEpisodeSeconds || d < 0 || d > maxEpisodeSeconds || d > 0 && p > d {
			return false
		}
		return known == 0 || d == known
	}
	if err := quick.Check(clamped, &quick.Config{MaxCount: 2000}); err != nil {
		t.Fatal(err)
	}
	if clock(3723) != "1:02:03" || clock(65) != "1:05" || clock(-3) != "0:00" || speedLabel(125) != "1.25x" {
		t.Fatal("formatting changed")
	}
}

func TestEpisodeThroughRouter(t *testing.T) {
	t.Parallel()
	h, _, episodeID, plain := podcastFixture(t)
	path := fmt.Sprintf("/story/%d", episodeID)
	w := h.request(2, http.MethodGet, path, nil)
	page := w.Body.String()
	for _, want := range []string{
		`<audio controls preload="none" data-listening="/story/` + fmt.Sprint(episodeID) + `/listening" data-position="0" data-speed="100"`,
		`<source src="` + episodeAddress + `" type="audio/mpeg">`,
		`Episode <span class="story-audio-length">45:00</span>`,
		`src="/static/listening.js"`,
		`<option value="1" selected>1x</option>`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("episode page lacks %q:\n%s", want, page)
		}
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != basePolicy+"; media-src https:" {
		t.Fatalf("episode policy: %q", csp)
	}
	for _, other := range []string{fmt.Sprintf("/story/%d", plain), "/", "/listening", "/account"} {
		w := h.request(2, http.MethodGet, other, nil)
		if csp := w.Header().Get("Content-Security-Policy"); csp != basePolicy || strings.Contains(w.Body.String(), "listening.js") {
			t.Fatalf("%s policy widened: %q", other, csp)
		}
	}
	// Saving a position, resuming it, and listing the episode.
	if w := h.request(2, http.MethodPost, path+"/listening", url.Values{"position": {"754.6"}, "duration": {"2700.2"}}); w.Code != http.StatusNoContent {
		t.Fatalf("position save returned %d", w.Code)
	}
	page = h.request(2, http.MethodGet, path, nil).Body.String()
	if !strings.Contains(page, `data-position="754"`) || !strings.Contains(page, "You stopped at 12:34.") {
		t.Fatal("story did not offer to resume")
	}
	shelf := h.request(2, http.MethodGet, "/listening", nil).Body.String()
	if !strings.Contains(shelf, "Episode 12: winter gardens") || !strings.Contains(shelf, "12:34 of 45:00") || !strings.Contains(shelf, `<progress max="2700" value="754"`) {
		t.Fatal("Listening shelf did not list the episode")
	}
	if !strings.Contains(h.request(2, http.MethodGet, path+"?return_to=%2Flistening", nil).Body.String(), "Back to Listening") {
		t.Fatal("story did not return to the Listening shelf")
	}
	// A position past the end is clamped; the last seconds finish the episode.
	if w := h.request(2, http.MethodPost, path+"/listening", url.Values{"position": {"99999"}, "duration": {"5"}}); w.Code != http.StatusNoContent {
		t.Fatal(w.Code)
	}
	if strings.Contains(h.request(2, http.MethodGet, "/listening", nil).Body.String(), "winter gardens") {
		t.Fatal("finished episode stayed on the Listening shelf")
	}
	// Bob shares nothing with alice: her position and shelf are hers alone.
	if w := h.request(2, http.MethodPost, path+"/listening", url.Values{"position": {"60"}}); w.Code != http.StatusNoContent {
		t.Fatal(w.Code)
	}
	if w := h.request(3, http.MethodGet, path, nil); w.Code != http.StatusNotFound {
		t.Fatal("unreadable episode opened")
	}
	if w := h.request(3, http.MethodPost, path+"/listening", url.Values{"position": {"60"}}); w.Code != http.StatusNotFound {
		t.Fatal("position saved on an unreadable story")
	}
	if strings.Contains(h.request(3, http.MethodGet, "/listening", nil).Body.String(), "winter gardens") {
		t.Fatal("another member's listening appeared")
	}
	var n int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM listening_positions WHERE user_id=3").Scan(&n); err != nil || n != 0 {
		t.Fatal("position stored for another member")
	}
	// Once alice sends it, bob can listen, but starts from the beginning.
	if err := h.store.shareStory(t.Context(), 2, episodeID, []int64{3}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if page := h.request(3, http.MethodGet, path, nil).Body.String(); !strings.Contains(page, `data-position="0"`) || strings.Contains(page, "You stopped at") {
		t.Fatal("bob saw alice's position")
	}
	if strings.Contains(h.request(3, http.MethodGet, "/listening", nil).Body.String(), "winter gardens") {
		t.Fatal("another member's listening appeared on a shared episode")
	}
}

func TestListeningRejectsAdversarialInput(t *testing.T) {
	t.Parallel()
	h, _, episodeID, plain := podcastFixture(t)
	path := fmt.Sprintf("/story/%d/listening", episodeID)
	cases := []struct {
		name string
		path string
		form url.Values
		code int
	}{
		{"missing position", path, url.Values{}, 400},
		{"negative", path, url.Values{"position": {"-4"}}, 400},
		{"not a number", path, url.Values{"position": {"NaN"}}, 400},
		{"infinite", path, url.Values{"position": {"Inf"}}, 400},
		{"words", path, url.Values{"position": {"<script>"}}, 400},
		{"two positions", path, url.Values{"position": {"5", "6"}}, 400},
		{"bad duration", path, url.Values{"position": {"5"}, "duration": {"-1"}}, 400},
		{"two durations", path, url.Values{"position": {"5"}, "duration": {"5", "6"}}, 400},
		{"no episode", fmt.Sprintf("/story/%d/listening", plain), url.Values{"position": {"5"}}, 400},
		{"missing story", "/story/999999/listening", url.Values{"position": {"5"}}, 404},
		{"bad story id", "/story/0/listening", url.Values{"position": {"5"}}, 404},
		{"forged token", path, url.Values{"position": {"5"}, "csrf": {"forged"}}, 403},
		{"speed missing", "/account/listening", url.Values{}, 400},
		{"speed outside the list", "/account/listening", url.Values{"speed": {"3"}}, 400},
		{"speed not a number", "/account/listening", url.Values{"speed": {"NaN"}}, 400},
		{"two speeds", "/account/listening", url.Values{"speed": {"1", "2"}}, 400},
		{"speed forged token", "/account/listening", url.Values{"speed": {"1"}, "csrf": {"forged"}}, 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if w := h.request(2, http.MethodPost, tc.path, tc.form); w.Code != tc.code {
				t.Fatalf("status %d, want %d", w.Code, tc.code)
			}
		})
	}
	var n int
	if err := h.store.DB.QueryRow("SELECT (SELECT count(*) FROM listening_positions)+(SELECT count(*) FROM listening_preferences)").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rejected input was stored: %d", n)
	}
	if w := h.request(0, http.MethodGet, "/listening", nil); w.Code != http.StatusSeeOther {
		t.Fatal("Listening was public")
	}
	if w := h.request(2, http.MethodGet, "/listening?page=-1", nil); w.Code != http.StatusBadRequest {
		t.Fatal("negative page accepted")
	}
	if w := h.request(2, http.MethodGet, path, nil); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET saved a position: %d", w.Code)
	}
}

func TestListeningSpeedIsPerMember(t *testing.T) {
	t.Parallel()
	h, _, episodeID, _ := podcastFixture(t)
	story := fmt.Sprintf("/story/%d", episodeID)
	w := h.request(2, http.MethodPost, "/account/listening", url.Values{"speed": {"1.5"}, "return_to": {story}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != story {
		t.Fatalf("speed form returned %d to %q", w.Code, w.Header().Get("Location"))
	}
	page := h.request(2, http.MethodGet, story, nil).Body.String()
	if !strings.Contains(page, `data-speed="150"`) || !strings.Contains(page, `<option value="1.5" selected>1.5x</option>`) {
		t.Fatal("speed not applied to the player")
	}
	// The script saves without leaving the page.
	r := httptest.NewRequest(http.MethodPost, "/account/listening", strings.NewReader(url.Values{"speed": {"0.75"}, "csrf": {token.SessionCSRF(h.tokens[2], "tidings:forms")}}.Encode()))
	r.RemoteAddr = "198.51.100.4:1234"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Mode", "cors")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: h.app.cookieName(), Value: h.tokens[2]})
	rec := httptest.NewRecorder()
	h.app.ServeHTTP(rec, r)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("script speed save returned %d", rec.Code)
	}
	if speed, err := h.store.listeningSpeed(t.Context(), 2); err != nil || speed != 75 {
		t.Fatal(speed, err)
	}
	if speed, err := h.store.listeningSpeed(t.Context(), 3); err != nil || speed != 100 {
		t.Fatal("another member's speed changed")
	}
}

func TestHTTPEpisodePolicyNamesOneHost(t *testing.T) {
	t.Parallel()
	if got, ok := storyPolicy("http://audio.example.org/a.mp3"); !ok || got != basePolicy+"; media-src http://audio.example.org https:" {
		t.Fatal(got)
	}
	if got, ok := storyPolicy(""); ok || got != basePolicy || strings.Contains(basePolicy, "media-src") {
		t.Fatal("pages without episodes allow media")
	}
	h, feed, episodeID, _ := podcastFixture(t)
	applyRepeatStories(t, h.store, feed, Entry{Key: "ep-12", Title: "Episode 12: winter gardens", URL: "https://example.org/shows/12", Body: "Show notes.", Published: time.Now().Unix(), AudioURL: "http://old.example.org/12.mp3", AudioType: "audio/mpeg"})
	w := h.request(2, http.MethodGet, fmt.Sprintf("/story/%d", episodeID), nil)
	if csp := w.Header().Get("Content-Security-Policy"); !strings.HasSuffix(csp, "; media-src http://old.example.org https:") {
		t.Fatalf("http episode policy: %q", csp)
	}
	// A refresh without the enclosure removes the player.
	applyRepeatStories(t, h.store, feed, Entry{Key: "ep-12", Title: "Episode 12: winter gardens", URL: "https://example.org/shows/12", Body: "Show notes.", Published: time.Now().Unix()})
	w = h.request(2, http.MethodGet, fmt.Sprintf("/story/%d", episodeID), nil)
	if strings.Contains(w.Body.String(), "<audio") || w.Header().Get("Content-Security-Policy") != basePolicy {
		t.Fatal("removed enclosure still played")
	}
}

func TestListeningShelfIsFiniteAndFollowsAccess(t *testing.T) {
	t.Parallel()
	h, feed, episodeID, _ := podcastFixture(t)
	var stories []Entry
	for i := range listeningPerPage + 1 {
		stories = append(stories, Entry{Key: fmt.Sprint("more-", i), Title: fmt.Sprint("Extra episode ", i), URL: fmt.Sprint("https://example.org/e/", i), Body: "x", Published: time.Now().Unix() - int64(i), AudioURL: episodeAddress, AudioDuration: 600})
	}
	applyRepeatStories(t, h.store, feed, stories...)
	for i := range listeningPerPage + 1 {
		if err := h.store.saveListening(t.Context(), 2, repeatID(t, h.store, feed, fmt.Sprint("more-", i)), 30, 0, time.Unix(int64(1000+i), 0)); err != nil {
			t.Fatal(err)
		}
	}
	first := h.request(2, http.MethodGet, "/listening", nil).Body.String()
	if strings.Count(first, `class="listening-row"`) != listeningPerPage || !strings.Contains(first, `href="/listening?page=1"`) {
		t.Fatal("first page not bounded")
	}
	second := h.request(2, http.MethodGet, "/listening?page=1", nil).Body.String()
	if strings.Count(second, `class="listening-row"`) != 1 || !strings.Contains(second, "Extra episode 0") {
		t.Fatal("second page wrong")
	}
	// Unsubscribing hides the episodes; the shelf never offers unreadable stories.
	if err := h.store.saveListening(t.Context(), 2, episodeID, 100, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("DELETE FROM subscriptions WHERE user_id=2"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.request(2, http.MethodGet, "/listening", nil).Body.String(), "listening-row") {
		t.Fatal("unreadable episodes stayed listed")
	}
}

func TestListeningSavesAreAtomicAndBounded(t *testing.T) {
	t.Parallel()
	h, feed, episodeID, _ := podcastFixture(t)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.store.saveListening(context.Background(), 2, episodeID, int64(100+i), 0, time.Now()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var n int
	var position int64
	if err := h.store.DB.QueryRow("SELECT count(*),max(position) FROM listening_positions WHERE user_id=2").Scan(&n, &position); err != nil || n != 1 || position < 100 || position > 119 {
		t.Fatalf("concurrent saves left %d rows at %d", n, position)
	}
	// Past the limit the oldest position goes, never a new one.
	if _, err := h.store.DB.Exec("DELETE FROM listening_positions"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec(fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d)
 INSERT INTO entries(feed_id,key,title,url,body,published,audio_url) SELECT %d,'bulk-'||i,'Bulk','https://example.org/b/'||i,'',1,'%s' FROM n`, maxListening, feed.ID, episodeAddress)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec(`INSERT INTO listening_positions(user_id,entry_id,position,updated) SELECT 2,id,10,id FROM entries WHERE key LIKE 'bulk-%'`); err != nil {
		t.Fatal(err)
	}
	if err := h.store.saveListening(t.Context(), 2, episodeID, 50, 0, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := h.store.DB.QueryRow("SELECT count(*),sum(entry_id=?) FROM listening_positions WHERE user_id=2", episodeID).Scan(&n, &kept); err != nil || n != maxListening || kept != 1 {
		t.Fatalf("limit not held: %d rows, newest kept %d", n, kept)
	}
}

func TestListeningExportAndRestore(t *testing.T) {
	t.Parallel()
	h, _, episodeID, _ := podcastFixture(t)
	if err := h.store.saveListening(t.Context(), 2, episodeID, 321, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.store.setListeningSpeed(t.Context(), 2, 125); err != nil {
		t.Fatal(err)
	}
	data, err := h.store.Export(t.Context(), User{ID: 2, Username: "alice"})
	if err != nil || len(data.Listening) != 1 || data.Listening[0].Position != 321 || data.Listening[0].Duration != 2700 || data.ListeningSpeed != 125 {
		t.Fatalf("export: %+v %d %v", data.Listening, data.ListeningSpeed, err)
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "audio_url") {
		t.Fatal("episode address leaked into the story export")
	}
	decoded, err := DecodeExport(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.store.RestorePersonal(t.Context(), User{ID: 3}, decoded); err != nil {
			t.Fatal(err)
		}
	}
	if speed, _ := h.store.listeningSpeed(t.Context(), 3); speed != 125 {
		t.Fatal("speed not restored")
	}
	var n int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM listening_positions WHERE user_id=3 AND position=321").Scan(&n); err != nil || n != 1 {
		t.Fatalf("restore attached %d positions", n)
	}
	for _, mutate := range []func(*Export){
		func(e *Export) { e.Listening[0].FeedID = 999999 },
		func(e *Export) { e.Listening[0].Position = -1 },
		func(e *Export) { e.Listening[0].Position = e.Listening[0].Duration + 1 },
		func(e *Export) { e.Listening[0].Duration = maxEpisodeSeconds + 1 },
		func(e *Export) { e.Listening[0].Key = "" },
		func(e *Export) { e.ListeningSpeed = 110 },
		func(e *Export) { e.ListeningSpeed = -100 },
	} {
		bad, _ := DecodeExport(encoded)
		mutate(&bad)
		if err := validateExport(bad); err == nil {
			t.Fatal("invalid listening import accepted")
		}
	}
	// Removing a member removes their positions and speed.
	if err := h.store.ManageMember(t.Context(), 1, 3, "remove", "bob", testPassword); err != nil {
		t.Fatal(err)
	}
	if err := h.store.DB.QueryRow("SELECT (SELECT count(*) FROM listening_positions WHERE user_id=3)+(SELECT count(*) FROM listening_preferences WHERE user_id=3)").Scan(&n); err != nil || n != 0 {
		t.Fatal("removed member's listening remained")
	}
}

func TestEpisodeMigrationFromSchema20(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := testSource(t, s, 2, "before-episodes", false)
	entry := entryID(t, s, feed)
	if _, err := s.DB.Exec(`DROP TABLE listening_positions; DROP TABLE listening_preferences;
 ALTER TABLE entries DROP COLUMN audio_url; ALTER TABLE entries DROP COLUMN audio_type; ALTER TABLE entries DROP COLUMN audio_duration; PRAGMA user_version=20`); err != nil {
		t.Fatal(err)
	}
	dir := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var version int
	var address string
	if err := upgraded.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchema {
		t.Fatal(version, err)
	}
	if err := upgraded.DB.QueryRow("SELECT audio_url FROM entries WHERE id=?", entry).Scan(&address); err != nil || address != "" {
		t.Fatal("existing stories did not get an empty episode", err)
	}
	for _, bad := range []string{
		fmt.Sprintf("UPDATE entries SET audio_url='%s' WHERE id=%d", strings.Repeat("a", 2049), entry),
		fmt.Sprintf("UPDATE entries SET audio_duration=-1 WHERE id=%d", entry),
		fmt.Sprintf("INSERT INTO listening_positions(user_id,entry_id,position,duration,updated) VALUES(2,%d,50,10,1)", entry),
		fmt.Sprintf("INSERT INTO listening_positions(user_id,entry_id,position,updated) VALUES(2,%d,-1,1)", entry),
		"INSERT INTO listening_positions(user_id,entry_id,position,updated) VALUES(2,999999,1,1)",
		"INSERT INTO listening_preferences(user_id,speed) VALUES(2,110)",
	} {
		if _, err := upgraded.DB.Exec(bad); err == nil {
			t.Fatalf("schema accepted %s", bad)
		}
	}
}

func TestRestoredStoryKeepsListeningWhenPublisherReturns(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "restored-episode", false)
	restored := recommendationStory(t, s, feed.ID, 2, "Restored episode", time.Now())
	if _, err := s.DB.Exec("UPDATE entries SET original_key='canon',url='https://example.org/story/canon' WHERE id=?", restored); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO listening_positions(user_id,entry_id,position,updated) VALUES(2,?,77,1)", restored); err != nil {
		t.Fatal(err)
	}
	applyRepeatStories(t, s, feed, repeatStory("canon", "Restored episode", time.Now().Unix()))
	var n int
	if err := s.DB.QueryRow("SELECT count(*) FROM listening_positions WHERE entry_id=? AND position=77", repeatID(t, s, feed, "canon")).Scan(&n); err != nil || n != 1 {
		t.Fatal("position did not move to the publisher's entry")
	}
}

func TestEpisodeURLProperty(t *testing.T) {
	t.Parallel()
	schemes := []string{"https", "http", "javascript", "data", "file", "ftp", "HTTPS", "jav&#x61;script", ""}
	hosts := []string{"example.org", "127.0.0.1", "localhost", "10.1.2.3", "[::1]", "cdn.example.net", "user@example.org", "example.org:8080", "a"}
	property := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 3))
		raw := schemes[r.IntN(len(schemes))] + "://" + hosts[r.IntN(len(hosts))] + "/" + fmt.Sprint(r.IntN(100)) + ".mp3"
		address, ok := episodeURL(raw, "https://feeds.example.org/")
		if !ok {
			return address == ""
		}
		u, err := url.Parse(address)
		return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.User == nil && (u.Port() == "" || u.Port() == "80" || u.Port() == "443") &&
			strings.Contains(u.Hostname(), ".") && !strings.HasPrefix(u.Hostname(), "127.") && !strings.HasPrefix(u.Hostname(), "10.")
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 1000}); err != nil {
		t.Fatal(err)
	}
}
