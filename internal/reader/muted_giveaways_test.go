// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

const (
	kiteWords = "The spar and the bridle hold the ripstop sail in the wind."
	kiteTitle = "A windy afternoon on the dunes"
)

// kiteWorld gives member 2 two sources with stories that name kites, others
// that don't, and one that only gives itself away.
func kiteWorld(t *testing.T, naming int) (*harness, [2]Feed, int64) {
	t.Helper()
	h := webHarness(t)
	s := h.store
	feeds := [2]Feed{siteFeed(t, s, 2, "one", false), siteFeed(t, s, 2, "two", false)}
	for i := range naming {
		sourceStory(t, s, feeds[i%2], nil, fmt.Sprintf("Kites, part %d", i), kiteWords+" Longreads newsletter.")
	}
	for i := range 80 {
		sourceStory(t, s, feeds[i%2], nil, fmt.Sprintf("Town council meeting %d", i), "The council met and talked about parking.")
	}
	hidden := sourceStory(t, s, feeds[0], nil, kiteTitle, kiteWords)
	if err := s.muteTopic(t.Context(), 2, "kites", "Kites"); err != nil {
		t.Fatal(err)
	}
	return h, feeds, hidden
}

func guessKites(t *testing.T, h *harness, uid int64) {
	t.Helper()
	if err := h.store.setMuteGuess(t.Context(), uid, "kites", true); err != nil {
		t.Fatal(err)
	}
	learnNow(t, h)
}

func learnNow(t *testing.T, h *harness) {
	t.Helper()
	if err := h.app.learnMutes(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
}

func onShelf(t *testing.T, s *Store, uid int64, f Filter, id int64) bool {
	t.Helper()
	for {
		list, more, err := s.Entries(t.Context(), uid, f)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(list, func(e Entry) bool { return e.ID == id }) {
			return true
		}
		if !more {
			return false
		}
		f.Page++
	}
}

func TestEachClue(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"Electric cars and the battery": "electric|car|electric car|battery", "": "", "The of and 2026 12": "",
		"Charging EVs fast": "charging|ev|charging ev|fast|ev fast", "a-b 3D printers": "3d|printer|3d printer",
		strings.Repeat("x", 41) + " kite": "kite",
	} {
		var got []string
		eachClue(text, func(clue []byte, _ bool) { got = append(got, string(clue)) })
		if strings.Join(got, "|") != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestLearnGiveaways(t *testing.T) {
	t.Parallel()
	counts := map[string]clueCount{"spar": {8, 8}, "sail": {10, 12}, "wind": {10, 900}, "rare": {2, 2}, "market": {4, 100}}
	if got := learnGiveaways(counts, 20, 9000); !slices.Equal(got, []string{"sail", "spar"}) {
		t.Errorf("%q", got)
	}
	if got := learnGiveaways(counts, giveawayNamed-1, 1000); got != nil {
		t.Errorf("learned %q from too few", got)
	}
	many := map[string]clueCount{}
	for i := range giveawaysKept + 50 {
		many["w"+strconv.Itoa(i)] = clueCount{20, 20}
	}
	if got := learnGiveaways(many, 20, 1000); len(got) != giveawaysKept {
		t.Errorf("kept %d", len(got))
	}
}

func TestGiveawaysCountAPhraseOnce(t *testing.T) {
	t.Parallel()
	rank := clueRanks([]string{"electric", "electric car", "car", "battery"})
	if got := giveawaysIn("Electric cars", "An electric car, electric cars, cars", rank); !slices.Equal(got, []string{"electric car"}) {
		t.Errorf("%q", got)
	}
	if got := giveawaysIn("Batteries", "Electric trams beat cars", rank); !slices.Equal(got, []string{"electric", "car", "battery"}) {
		t.Errorf("%q", got)
	}
	// More text never takes away what a story had, only folds words into phrases.
	check := func(title, body, more string) bool {
		a, b := giveawaysIn(title, body, rank), giveawaysIn(title, more, rank)
		return len(a) <= 3 && len(b) <= 3 && slices.IsSortedFunc(a, func(x, y string) int { return rank[x] - rank[y] })
	}
	if err := quick.Check(check, nil); err != nil {
		t.Error(err)
	}
}

func FuzzEachClue(f *testing.F) {
	for _, text := range []string{"Electric cars", "\xff\xfe a b", "日本語 の話", "((((", strings.Repeat("ab ", 3000), "İstanbul ISTANBUL"} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		n := 0
		eachClue(text, func(clue []byte, pair bool) {
			n++
			if len(clue) < 2 || len(clue) > 81 || strings.Contains(string(clue), " ") != pair {
				t.Errorf("%q", clue)
			}
		})
		if n > giveawayText {
			t.Errorf("%d clues", n)
		}
	})
}

// Everywhere a muted topic counts, so does what gives it away. Search and Saved
// keep the story.
func TestGiveawaysHideAStoryEverywhere(t *testing.T) {
	t.Parallel()
	h, feeds, id := kiteWorld(t, 12)
	s := h.store
	tasteExec(t, s, "INSERT INTO saved_interests(user_id,phrase) VALUES(2,'windy')")
	// On until the member asks for it.
	learnNow(t, h)
	if !onShelf(t, s, 2, Filter{View: "unread"}, id) {
		t.Fatal("hidden without asking")
	}
	guessKites(t, h, 2)
	shelves := []Filter{{View: "unread"}, {View: "all"}, {View: "unread", FeedID: feeds[0].ID}}
	for _, f := range shelves {
		if onShelf(t, s, 2, f, id) {
			t.Errorf("still on %+v", f)
		}
	}
	if !onShelf(t, s, 2, Filter{View: storySearchView, Query: "dunes"}, id) {
		t.Error("gone from Search")
	}
	if old, err := s.recommendations(t.Context(), 2, Filter{View: interestView}, time.Now()); err != nil || len(old) != 0 {
		t.Errorf("recommended: %v %v", old, err)
	}
	if look, err := h.app.lookStories(t.Context(), 2, time.Now(), 0); err != nil || slices.ContainsFunc(look.Stories, func(l lookStory) bool { return l.ID == id }) {
		t.Errorf("worth a look: %v", err)
	}
	form := h.request(2, "POST", "/account/reading-token", url.Values{"action": {"create"}, "current": {testPassword}})
	key := regexp.MustCompile(`value="(tds_[0-9a-f]{64})"`).FindStringSubmatch(form.Body.String())
	if len(key) != 2 {
		t.Fatal(form.Code)
	}
	api := shelfRequest(h, "GET", "https://read.example"+shelfAPI+"?shelf=unread", key[1], "192.0.2.1:1234")
	if api.Code != 200 || strings.Contains(api.Body.String(), "windy") || !strings.Contains(api.Body.String(), "Town council") {
		t.Errorf("the API: %d", api.Code)
	}
	for _, mutes := range []func() (bool, error){
		func() (bool, error) {
			m, err := s.lookMutes(t.Context(), 2)
			return err == nil && m(lookStory{Entry: Entry{Title: kiteTitle, Body: kiteWords}}) && !m(lookStory{Entry: Entry{Title: kiteTitle}}), err
		},
		func() (bool, error) {
			m, err := s.frontMutes(t.Context(), 2)
			return err == nil && m(frontStory{Title: "Spar, bridle and ripstop"}) && !m(frontStory{Title: "Spar and bridle"}), err
		},
	} {
		if ok, err := mutes(); !ok || err != nil {
			t.Errorf("stories from elsewhere: %v %v", ok, err)
		}
	}
	// A story the member saved is never hidden this way.
	tasteExec(t, s, "INSERT INTO states(user_id,entry_id,saved) VALUES(2,?,1)", id)
	if !onShelf(t, s, 2, Filter{View: "saved"}, id) || !onShelf(t, s, 2, Filter{View: "unread"}, id) {
		t.Error("a saved story is hidden")
	}
	if list, err := s.hiddenList(t.Context(), 2); err != nil || len(list.Hidden) != 0 {
		t.Errorf("listed as hidden: %+v %v", list, err)
	}
	tasteExec(t, s, "DELETE FROM states")
	// Turning it off brings the story back, and unmuting forgets it all.
	if err := s.setMuteGuess(t.Context(), 2, "kites", false); err != nil || !onShelf(t, s, 2, Filter{View: "unread"}, id) {
		t.Errorf("still hidden: %v", err)
	}
	guessKites(t, h, 2)
	tasteExec(t, s, "DELETE FROM muted_topics")
	var left int
	if err := s.DB.QueryRow("SELECT count(*) FROM muted_guesses").Scan(&left); err != nil || left != 0 {
		t.Errorf("%d left: %v", left, err)
	}
}

func TestGiveawaysNeedEnoughHeadlinesAndTwoSources(t *testing.T) {
	t.Parallel()
	h, _, id := kiteWorld(t, giveawayNamed-1)
	guessKites(t, h, 2)
	if !onShelf(t, h.store, 2, Filter{View: "unread"}, id) {
		t.Error("hidden with too few headlines")
	}
	if page := h.request(2, "GET", lookPath, nil).Body.String(); !strings.Contains(page, "Only 9 of your stories name this topic, and Tidings needs 10") {
		t.Error("the page doesn't say there are too few")
	}
	// What only one source says could be the words under all its stories.
	h, feeds, id := kiteWorld(t, 12)
	tasteExec(t, h.store, "UPDATE entries SET feed_id=? WHERE title LIKE 'Kites%'", feeds[0].ID)
	guessKites(t, h, 2)
	if !onShelf(t, h.store, 2, Filter{View: "unread"}, id) {
		t.Error("one source taught it")
	}
}

func TestNewStoriesAreJudgedAsTheyArrive(t *testing.T) {
	t.Parallel()
	h, feeds, _ := kiteWorld(t, 12)
	guessKites(t, h, 2)
	fetched := FetchResult{Feed: ParsedFeed{Title: "one", Entries: []Entry{
		{Key: "n1", Title: "Evening on the beach", URL: "https://one-example.org/n1", Body: kiteWords, Published: time.Now().Unix()},
		{Key: "n2", Title: "Evening at the library", URL: "https://one-example.org/n2", Body: "Quiet, with a spar.", Published: time.Now().Unix()},
	}}}
	if err := h.store.ApplyFetch(t.Context(), feeds[0], fetched); err != nil {
		t.Fatal(err)
	}
	var beach, library int64
	if err := h.store.DB.QueryRow("SELECT (SELECT id FROM entries WHERE key='n1'),(SELECT id FROM entries WHERE key='n2')").Scan(&beach, &library); err != nil {
		t.Fatal(err)
	}
	if onShelf(t, h.store, 2, Filter{View: "unread"}, beach) || !onShelf(t, h.store, 2, Filter{View: "unread"}, library) {
		t.Error("new stories were not judged")
	}
	// Stories that come in while the job runs are judged when it saves.
	mute := newTopicMute("kites", "[]", `["spar","bridle","ripstop"]`)
	if err := h.store.keepGuesses(t.Context(), 2, mute, []string{"spar", "bridle", "ripstop"}, 12, beach-1, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if onShelf(t, h.store, 2, Filter{View: "unread"}, beach) {
		t.Error("lost a story that came in meanwhile")
	}
}

func TestBringingAStoryBackSticks(t *testing.T) {
	t.Parallel()
	h, feeds, id := kiteWorld(t, 12)
	s := h.store
	twin := sourceStory(t, s, feeds[1], nil, "A windy afternoon by the sea", kiteWords)
	tasteExec(t, s, "INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", twin, id)
	guessKites(t, h, 2)
	page := h.request(2, "GET", hiddenPath, nil)
	if body := page.Body.String(); page.Code != 200 || !strings.Contains(body, kiteTitle) || !strings.Contains(body, "Seems to be about “Kites”. It mentions") || !strings.Contains(body, "“ripstop") || page.Header().Get("Cache-Control") != "private, no-store" {
		t.Errorf("%d %s", page.Code, body)
	}
	if look := h.request(2, "GET", lookPath, nil).Body.String(); !strings.Contains(look, "Also hiding 2 stories that seem to be about this") {
		t.Error("the count is wrong")
	}
	path := fmt.Sprintf("%s/%d", hiddenPath, id)
	if w := h.request(2, "POST", path+"/show", nil); w.Code != 303 || w.Header().Get("Location") != hiddenPath+"?notice=hidden-shown" {
		t.Fatal(w.Code)
	}
	for range 2 {
		if !onShelf(t, s, 2, Filter{View: "unread"}, id) {
			t.Fatal("it did not come back")
		}
		if list, err := s.hiddenList(t.Context(), 2); err != nil || len(list.Hidden) != 0 || len(list.Returned) != 2 {
			t.Errorf("%+v %v", list, err)
		}
		// Learning again, or turning it off and on, doesn't hide it again.
		if err := s.setMuteGuess(t.Context(), 2, "kites", false); err != nil {
			t.Fatal(err)
		}
		guessKites(t, h, 2)
	}
	if w := h.request(2, "POST", path+"/hide", nil); w.Code != 303 || onShelf(t, s, 2, Filter{View: "unread"}, id) {
		t.Errorf("not hidden again: %d", w.Code)
	}
}

// One member's choices and words never touch another's.
func TestGiveawaysStayWithTheirMember(t *testing.T) {
	t.Parallel()
	h, feeds, id := kiteWorld(t, 12)
	s := h.store
	if err := s.Subscribe(t.Context(), 3, []Feed{{URL: feeds[0].URL}}, false); err != nil {
		t.Fatal(err)
	}
	guessKites(t, h, 2)
	if !onShelf(t, s, 3, Filter{View: "unread"}, id) {
		t.Error("hidden from someone else")
	}
	if list, err := s.hiddenList(t.Context(), 3); err != nil || len(list.Hidden)+len(list.Returned) != 0 {
		t.Errorf("%+v %v", list, err)
	}
	for _, act := range []string{"show", "hide"} {
		if w := h.request(3, "POST", fmt.Sprintf("%s/%d/%s", hiddenPath, id, act), nil); w.Code != 404 {
			t.Errorf("%s: %d", act, w.Code)
		}
	}
	// Member 3 sees the topic in one source only, so member 2's other source
	// must not help them.
	if err := s.muteTopic(t.Context(), 3, "kites", "Kites"); err != nil {
		t.Fatal(err)
	}
	guessKites(t, h, 3)
	var words string
	var named int
	if err := s.DB.QueryRow("SELECT words,named FROM muted_topics WHERE user_id=3").Scan(&words, &named); err != nil || words != "[]" || named != 6 {
		t.Errorf("%s %d %v", words, named, err)
	}
	// Someone's imported stories teach only them.
	tasteExec(t, s, "UPDATE entries SET import_owner=2 WHERE feed_id=? AND title LIKE 'Kites%'", feeds[0].ID)
	tasteExec(t, s, "UPDATE muted_topics SET learned=0")
	learnNow(t, h)
	if err := s.DB.QueryRow("SELECT named FROM muted_topics WHERE user_id=3").Scan(&named); err != nil || named != 0 {
		t.Errorf("another member's imports counted: %d %v", named, err)
	}
}

func TestGiveawaysAreSavedWhole(t *testing.T) {
	t.Parallel()
	h, _, id := kiteWorld(t, 12)
	s := h.store
	guessKites(t, h, 2)
	tasteExec(t, s, "UPDATE muted_topics SET learned=1; CREATE TRIGGER stop BEFORE INSERT ON muted_guesses BEGIN SELECT RAISE(ABORT,'no'); END")
	if err := h.app.learnMutes(t.Context(), time.Now()); err == nil {
		t.Fatal("no error")
	}
	var learned, guesses int
	if err := s.DB.QueryRow("SELECT learned,(SELECT count(*) FROM muted_guesses) FROM muted_topics").Scan(&learned, &guesses); err != nil || learned != 1 || guesses != 1 || onShelf(t, s, 2, Filter{View: "unread"}, id) {
		t.Errorf("learned %d, %d guesses: %v", learned, guesses, err)
	}
	tasteExec(t, s, "DROP TRIGGER stop")
	// It was turned off while the job ran.
	if err := s.setMuteGuess(t.Context(), 2, "kites", false); err != nil {
		t.Fatal(err)
	}
	if err := s.keepGuesses(t.Context(), 2, newTopicMute("kites", "[]", "[]"), []string{"spar"}, 12, 0, map[int64][]string{id: {"a", "b", "c"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow("SELECT learned,(SELECT count(*) FROM muted_guesses) FROM muted_topics").Scan(&learned, &guesses); err != nil || learned != 0 || guesses != 0 {
		t.Errorf("after turning it off: %d %d %v", learned, guesses, err)
	}
}

func TestLearnsAgainOnlyWhenItIsTime(t *testing.T) {
	t.Parallel()
	h, _, _ := kiteWorld(t, 12)
	guessKites(t, h, 2)
	tasteExec(t, h.store, "UPDATE muted_topics SET named=1")
	named := func(now time.Time) int {
		if err := h.app.learnMutes(t.Context(), now); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := h.store.DB.QueryRow("SELECT named FROM muted_topics").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := named(time.Now()); n != 1 {
		t.Errorf("learned again at once: %d", n)
	}
	if n := named(time.Now().Add(giveawayAgain + time.Minute)); n != 12 {
		t.Errorf("did not learn again: %d", n)
	}
}

func TestMuteGuessRoutes(t *testing.T) {
	t.Parallel()
	h, _, id := kiteWorld(t, 12)
	show := fmt.Sprintf("%s/%d/show", hiddenPath, id)
	for _, c := range []struct {
		method, path string
		form         url.Values
		member       int
	}{
		{"GET", hiddenPath, nil, 200}, {"POST", hiddenPath, nil, 405}, {"GET", show, nil, 405}, {"POST", show, nil, 404},
		{"POST", hiddenPath + "/x/show", nil, 404}, {"POST", hiddenPath + "/-1/hide", nil, 404}, {"POST", hiddenPath + "/99999/show", nil, 404},
		{"POST", "/interests/mute/guess", nil, 400}, {"POST", "/interests/mute/guess", url.Values{"topic": {"Kites"}}, 400},
		{"POST", "/interests/mute/guess", url.Values{"topic": {"Kites"}, "guess": {"maybe"}}, 400},
		{"POST", "/interests/mute/guess", url.Values{"topic": {"Kites"}, "guess": {"on", "off"}}, 400},
		{"POST", "/interests/mute/guess", url.Values{"topic": {strings.Repeat("k", 300)}, "guess": {"on"}}, 400},
		{"POST", "/interests/mute/guess", url.Values{"topic": {"Boats"}, "guess": {"on"}}, 404},
		{"POST", "/interests/mute/guess", url.Values{"topic": {"Kites"}, "guess": {"on"}, "scope": {"household"}}, 403},
		{"POST", "/interests/mute/guess", url.Values{"topic": {"KITES"}, "guess": {"on"}}, 303},
		{"POST", "/interests/mute/guess", url.Values{"topic": {"Kites"}, "guess": {"off"}}, 303},
	} {
		if w := h.request(2, c.method, c.path, c.form); w.Code != c.member {
			t.Errorf("%s %s %v: %d, want %d", c.method, c.path, c.form, w.Code, c.member)
		}
		if w := h.request(0, c.method, c.path, nil); w.Code == 200 || w.Code == 404 {
			t.Errorf("%s %s: %d for nobody", c.method, c.path, w.Code)
		}
	}
	for _, path := range []string{show, "/interests/mute/guess"} {
		if w := h.request(2, "POST", path, url.Values{"csrf": {"wrong"}}); w.Code != 403 {
			t.Errorf("%s without its token: %d", path, w.Code)
		}
	}
	h.app.Wait()
}

func TestMuteWorkRunsInTheBackground(t *testing.T) {
	t.Parallel()
	h, _, id := kiteWorld(t, 12)
	if w := h.request(2, "POST", "/interests/mute/guess", url.Values{"topic": {"Kites"}, "guess": {"on"}}); w.Code != 303 {
		t.Fatal(w.Code)
	}
	h.app.Wait()
	if onShelf(t, h.store, 2, Filter{View: "unread"}, id) {
		t.Error("nothing was learned")
	}
	h.app.muteWork.Lock()
	h.app.StartMuteWork()
	h.app.Wait()
	h.app.muteWork.Unlock()
}

func TestMuteSchema(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := siteFeed(t, s, 2, "one", false)
	id := sourceStory(t, s, feed, nil, "A", "B")
	tasteExec(t, s, "INSERT INTO muted_topics(user_id,topic,phrase) VALUES(2,'kites','Kites')")
	var guess, learned int
	var also, words string
	if err := s.DB.QueryRow("SELECT guess,learned,also,words FROM muted_topics").Scan(&guess, &learned, &also, &words); err != nil || guess != 0 || learned != 0 || also != "[]" || words != "[]" {
		t.Errorf("a new mute starts as %d %d %s %s: %v", guess, learned, also, words, err)
	}
	for _, query := range []string{
		"UPDATE muted_topics SET guess=2", "UPDATE muted_topics SET also='{}'", "UPDATE muted_topics SET also='x'", "UPDATE muted_topics SET words=NULL", "UPDATE muted_topics SET words='{}'", "UPDATE muted_topics SET named=-1", "UPDATE muted_topics SET learned=-1",
		"INSERT INTO abbreviations VALUES(1,'A','a b','a b',1)", "INSERT INTO abbreviations VALUES(1,'ABCDEFGHI','a b','a b',1)", "INSERT INTO abbreviations VALUES(1,'AB','a','a b',1)", "INSERT INTO abbreviations VALUES(1,'AB','a b','a b',-1)", "INSERT INTO abbreviations VALUES(999,'AB','a b','a b',1)",
		"INSERT INTO known_abbreviations VALUES(99,'AB','a b','a b')", "INSERT INTO known_abbreviations VALUES(2,'AB','a b','" + strings.Repeat("a", 101) + "')",
		"INSERT INTO muted_guesses VALUES(2,'boats',1,'[]')", "INSERT INTO muted_guesses VALUES(2,'kites',1,'x')", "INSERT INTO muted_guesses VALUES(2,'kites',999,'[]')", "INSERT INTO muted_guesses VALUES(3,'kites',1,'[]')",
		"INSERT INTO muted_returns VALUES(2,999)", "INSERT INTO muted_returns VALUES(99,1)",
	} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Errorf("accepted %.60s", query)
		}
	}
	tasteExec(t, s, "INSERT INTO muted_guesses VALUES(2,'kites',?,'[]'); INSERT INTO muted_returns VALUES(2,?)", id, id)
	tasteExec(t, s, "DELETE FROM entries")
	var left int
	if err := s.DB.QueryRow("SELECT (SELECT count(*) FROM muted_guesses)+(SELECT count(*) FROM muted_returns)").Scan(&left); err != nil || left != 0 {
		t.Errorf("%d left behind: %v", left, err)
	}
}

func TestMuteMigrationFromSchema37(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	want := schemaDump(t, s.DB)
	tasteExec(t, s, `DROP TABLE abbreviations; DROP TABLE known_abbreviations; DROP TABLE muted_guesses; DROP TABLE muted_returns; DROP TABLE muted_topics;
CREATE TABLE muted_topics (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 topic TEXT NOT NULL CHECK(length(topic) BETWEEN 1 AND 200),
 phrase TEXT NOT NULL CHECK(length(phrase) BETWEEN 1 AND 200),
 PRIMARY KEY(user_id,topic)
);
INSERT INTO muted_topics VALUES(2,'sports','Sports'); CREATE TABLE muted_returns(broken); PRAGMA user_version=37`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// An upgrade that fails changes nothing.
	if broken, err := OpenStore(s.Directory); err == nil {
		_ = broken.Close()
		t.Fatal("the upgrade did not fail")
	}
	repair, err := sql.Open("sqlite", databaseURI(filepath.Join(s.Directory, "reader.db")))
	if err != nil {
		t.Fatal(err)
	}
	var version, columns, tables int
	if err := repair.QueryRow("SELECT (SELECT user_version FROM pragma_user_version),(SELECT count(*) FROM pragma_table_info('muted_topics')),(SELECT count(*) FROM sqlite_schema WHERE name='abbreviations')").Scan(&version, &columns, &tables); err != nil || version != 37 || columns != 3 || tables != 0 {
		t.Errorf("a failed upgrade left version %d, %d columns, %d tables: %v", version, columns, tables, err)
	}
	if _, err := repair.Exec("DROP TABLE muted_returns"); err != nil {
		t.Fatal(err)
	}
	_ = repair.Close()
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	got := schemaDump(t, upgraded.DB)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("upgraded schema differs:\n got %q\nwant %q", got, want)
	}
	if mutes, err := upgraded.mutedTopicList(t.Context(), 2); err != nil || len(mutes) != 1 || mutes[0].Phrase != "Sports" || mutes[0].Guess {
		t.Errorf("%+v %v", mutes, err)
	}
}
