// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"math/rand/v2"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// wholeDay is the room of a settled day.
var wholeDay = pickRoom{forYou: picksForYou, top: picksTop}

func plainReader() pickReader {
	return pickReader{space: catalogSpace(), has: map[string]bool{}, follows: map[string]bool{}, muted: func(frontStory) bool { return false }}
}

func frontTitle(key int, title, address string, points int) frontStory {
	f, _ := newFrontStory(frontHN, fmt.Sprint(key), title, address, points, frontNow)
	return f
}

func pickedKeys(picks []frontPick) string {
	var keys []string
	for _, p := range picks {
		mark := "^"
		if p.Reason != "" {
			mark = "*"
		}
		keys = append(keys, mark+p.Key)
	}
	return strings.Join(keys, " ")
}

func TestChoosePicks(t *testing.T) {
	t.Parallel()
	reader := plainReader()
	reader.topics = readingInterests([]string{"darkroom"})
	reader.taste = reader.space.weigh(termVector{"linux": .5, "kernel": .5})
	stories := []frontStory{
		frontTitle(1, "The most upvoted of all", "https://big-example.org/1", 3000),
		frontTitle(2, "A darkroom in a closet", "https://film-example.org/1", 120),
		frontTitle(3, "Linux kernel scheduling", "https://kernel-example.org/1", 200),
		frontTitle(4, "Second most upvoted", "https://big-example.org/2", 2000),
		frontTitle(5, "Third most upvoted", "https://big-example.org/3", 1500),
		frontTitle(6, "Another darkroom story from there", "https://film-example.org/2", 110),
		frontTitle(7, "Darkroom already read", "https://read-example.org/1", 400),
		frontTitle(8, "Darkroom from a source", "https://followed-example.org/1", 400),
		frontTitle(9, "Darkroom muted", "https://muted-example.org/1", 400),
	}
	reader.has["https://read-example.org/1"] = true
	reader.follows["followed-example.org"] = true
	reader.muted = func(f frontStory) bool { return f.Site == "muted-example.org" }
	picks := choosePicks(stories, reader, nil, wholeDay, frontNow)
	if got := pickedKeys(picks); got != "*3 *2 ^1 ^4" && got != "*2 *3 ^1 ^4" {
		t.Errorf("chose %q", got)
	}
	// A shared host is many people, so following one of them hides nothing.
	reader.follows["github.com"] = true
	if got := pickedKeys(choosePicks([]frontStory{frontTitle(1, "A darkroom timer", "https://github.com/a/timer", 150)}, reader, nil, wholeDay, frontNow)); got != "*1" {
		t.Errorf("chose %q", got)
	}
}

// One word shared by chance is not a match; a short headline that is about
// little else is.
func TestChoosePicksNeedsMoreThanAStrayWord(t *testing.T) {
	t.Parallel()
	reader := plainReader()
	like, sources := termVector{}, 0
	catalog, err := loadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range catalog {
		if item.Language == "English" && (item.Category == "Food" || item.Category == "Gardening") {
			sources++
			for stem, weight := range catalogProfiles()[item.URL].vector() {
				like[stem] += weight
			}
		}
	}
	for stem := range like {
		like[stem] /= float64(sources)
	}
	reader.taste = reader.space.weigh(like)
	got := choosePicks([]frontStory{frontTitle(1, "Office software used by Korean IT workers abroad", "https://a-example.org/", 117)}, reader, nil, wholeDay, frontNow)
	if pickedKeys(got) != "^1" {
		t.Errorf("a stray word matched: %+v", got)
	}
}

func TestChoosePicksProperties(t *testing.T) {
	t.Parallel()
	source := rand.New(rand.NewPCG(8, 1))
	words := strings.Fields("linux kernel darkroom film bread rust compiler garden space telescope music court election")
	for range 200 {
		reader := plainReader()
		reader.topics = readingInterests([]string{words[source.IntN(len(words))]})
		reader.taste = reader.space.weigh(termVector{words[source.IntN(len(words))]: 1, words[source.IntN(len(words))]: .5})
		var stories []frontStory
		for i := range source.IntN(60) {
			title := words[source.IntN(len(words))] + " " + words[source.IntN(len(words))] + " story"
			f := frontTitle(i+1, title, fmt.Sprintf("https://s%d-example.org/%d", source.IntN(9), source.IntN(40)), 100+source.IntN(900))
			stories = append(stories, f)
			if source.IntN(5) == 0 {
				reader.has[f.URL] = true
			}
		}
		picks := choosePicks(stories, reader, nil, wholeDay, frontNow)
		if !reflect.DeepEqual(picks, choosePicks(stories, reader, nil, wholeDay, frontNow)) {
			t.Fatal("the same day chose differently")
		}
		close, top := 0, 0
		addresses, sites := map[string]bool{}, map[string]bool{}
		for _, p := range picks {
			i := slices.IndexFunc(stories, func(f frontStory) bool { return f.Key == p.Key })
			if i < 0 || reader.has[stories[i].URL] || addresses[stories[i].URL] {
				t.Fatalf("chose a missing, known or repeated story: %+v", p)
			}
			addresses[stories[i].URL] = true
			if p.Reason == "" {
				top++
				continue
			}
			if top > 0 || sites[stories[i].Site] {
				t.Fatal("stories for the reader come first, one a site")
			}
			sites[stories[i].Site] = true
			close++
		}
		if close > picksForYou || top > picksTop {
			t.Fatalf("chose %d and %d", close, top)
		}
	}
}

func frontWeek(t *testing.T, h *harness, now time.Time) {
	t.Helper()
	for back := range 10 {
		day := now.AddDate(0, 0, -back)
		frontAdd(t, h.store, frontHN, fmt.Sprintf("%d1", back+1), day, fmt.Sprintf("Upvoted story %d", back), fmt.Sprintf("https://up%d-example.org/", back), 900)
		frontAdd(t, h.store, frontHN, fmt.Sprintf("%d2", back+1), day, fmt.Sprintf("A quiet darkroom %d", back), fmt.Sprintf("https://film%d-example.org/", back), 120)
	}
}

func TestFrontPagesShelfDoesNotReshuffle(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	now := time.Now()
	frontWeek(t, h, now)
	frontAdd(t, h.store, frontLobsters, "abc", now.AddDate(0, 0, -1), "Upvoted story 1", "https://up1-example.org/", 0)
	if err := h.store.saveInterest(t.Context(), 2, "darkroom"); err != nil {
		t.Fatal(err)
	}
	first := h.request(2, "GET", "/front-pages", nil)
	body := first.Body.String()
	if first.Code != 200 || strings.Count(body, `class="front-day"`) != picksDays || strings.Contains(body, "Upvoted story 0") {
		t.Fatalf("%d with %d days", first.Code, strings.Count(body, `class="front-day"`))
	}
	for _, want := range []string{"A quiet darkroom 1", "Matches “darkroom”", "Upvoted story 1", "900 points", "Hacker News comments", "Lobsters comments", `action="/save"`, `rel="noopener noreferrer"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the shelf lacks %q", want)
		}
	}
	// New points, new stories and new interests do not change a chosen day.
	before, err := h.app.frontPagesFor(t.Context(), 2, now)
	if err != nil {
		t.Fatal(err)
	}
	frontAdd(t, h.store, frontHN, "777", now.AddDate(0, 0, -1), "A late giant", "https://late-example.org/", 9000)
	if err := h.store.saveInterest(t.Context(), 2, "giant"); err != nil {
		t.Fatal(err)
	}
	after, err := h.app.frontPagesFor(t.Context(), 2, now)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Errorf("the shelf changed: %v\n%+v\n%+v", err, before[0], after[0])
	}
	// A word muted afterward still hides a chosen story, for that member.
	if err := h.store.addMutedKeyword(t.Context(), 2, "darkroom", false, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.request(2, "GET", "/front-pages", nil).Body.String(), "A quiet darkroom") {
		t.Error("a muted word is shown")
	}
	if !strings.Contains(h.request(3, "GET", "/front-pages", nil).Body.String(), "A quiet darkroom") {
		t.Error("one member's mute hid another's story")
	}
	if w := h.request(0, "GET", "/front-pages", nil); w.Code == 200 {
		t.Error("the shelf is public")
	}
}

func TestStoriesFromYourSourcesAreLeftOut(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	now := time.Now()
	frontWeek(t, h, now)
	// The Hacker News feed itself carries every story, and must not count.
	if err := h.store.Subscribe(t.Context(), 2, []Feed{{URL: "https://news.ycombinator.com/rss", Title: "Hacker News"}}, false); err != nil {
		t.Fatal(err)
	}
	own := recommendationSource(t, h.store, 2, "own", false)
	hn := frontCount(t, h.store, "SELECT id FROM feeds WHERE url='https://news.ycombinator.com/rss'")
	for i, x := range []struct {
		feed    int64
		address string
	}{{own.ID, "https://up1-example.org/?utm_source=feed"}, {int64(hn), "https://up2-example.org/"}} {
		tasteExec(t, h.store, "INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(?,?,?,?,'',?)", x.feed, fmt.Sprint("k", i), "Seen", x.address, now.Add(-time.Hour).Unix())
	}
	body := h.request(2, "GET", "/front-pages", nil).Body.String()
	if strings.Contains(body, "Upvoted story 1") || !strings.Contains(body, "Upvoted story 2") {
		t.Error("the shelf repeats a source's story, or the Hacker News feed emptied it")
	}
	if !strings.Contains(h.request(3, "GET", "/front-pages", nil).Body.String(), "Upvoted story 1") {
		t.Error("another member lost a story they do not have")
	}
}

// Two pages opened at once agree on one choice.
func TestPicksAreChosenOnce(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	results := make([]dayPicks, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			results[i], _ = s.keepPicks(t.Context(), 2, "2026-12-28", dayPicks{}, dayPicks{Picks: []frontPick{{Source: frontHN, Key: fmt.Sprint(i)}}})
		})
	}
	wg.Wait()
	for _, got := range results {
		if len(got.Picks) != 1 || !reflect.DeepEqual(got, results[0]) {
			t.Fatalf("two choices stand: %+v", results)
		}
	}
	if got, err := s.keepPicks(t.Context(), 3, "2026-12-28", dayPicks{}, dayPicks{Final: true}); err != nil || len(got.Picks) != 0 || !got.Final {
		t.Errorf("an empty day became %+v, %v", got, err)
	}
	// The page that saw the standing choice adds to it; one that saw an
	// older choice does not.
	add := func(before dayPicks, key string) dayPicks {
		got, err := s.keepPicks(t.Context(), 2, "2026-12-28", before, dayPicks{Picks: append([]frontPick{{Source: frontHN, Key: key}}, before.Picks...)})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	second := add(results[0], "second")
	if len(second.Picks) != 2 || !reflect.DeepEqual(add(results[0], "stale"), second) {
		t.Errorf("a page that saw an older choice replaced %+v", second)
	}
	tasteExec(t, s, "DELETE FROM users WHERE id=3")
	if n := frontCount(t, s, "SELECT count(*) FROM frontpage_picks WHERE user_id=3"); n != 0 {
		t.Error("a deleted member's choices were kept")
	}
}

func TestFrontPagesEscapeTitles(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	day := time.Now().AddDate(0, 0, -1).UTC().Format(dayLayout)
	tasteExec(t, h.store, "INSERT INTO frontpage_days VALUES('hn',?)", day)
	tasteExec(t, h.store, "INSERT INTO frontpage_stories VALUES('hn','1',?,?,?,?,500)", day, `"><img src=x onerror=alert(1)>`, `https://a-example.org/"onclick="x`, "a-example.org")
	body := h.request(2, "GET", "/front-pages", nil).Body.String()
	if strings.Contains(body, "<img src=x") || strings.Contains(body, `"onclick="x`) || !strings.Contains(body, "a-example.org") {
		t.Error("a title or address broke out of its place")
	}
	if w := h.request(2, "POST", "/front-pages", url.Values{}); w.Code == 200 {
		t.Error("the shelf accepts a form")
	}
}

// What was picked for a member hints at their reading, so it goes with
// their reading history and after about a week.
func TestPicksAreNotKeptForLong(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	keep := func(uid int64, back int) {
		if _, err := s.keepPicks(t.Context(), uid, frontDate(back), dayPicks{}, dayPicks{Final: true, Picks: []frontPick{{Source: frontHN, Key: "1", Reason: "Close to your reading: darkroom"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, back := range []int{1, picksDays, picksDays + 2, 30} {
		keep(2, back)
	}
	keep(3, 1)
	if err := s.saveFrontStories(t.Context(), frontHN, nil, nil, "", "", frontNow); err != nil {
		t.Fatal(err)
	}
	if n := frontCount(t, s, "SELECT count(*) FROM frontpage_picks WHERE user_id=2"); n != 2 {
		t.Errorf("%d days of picks kept, want the 2 the shelf can show", n)
	}
	if _, err := s.clearReadingHistory(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	if mine, theirs := frontCount(t, s, "SELECT count(*) FROM frontpage_picks WHERE user_id=2"), frontCount(t, s, "SELECT count(*) FROM frontpage_picks WHERE user_id=3"); mine != 0 || theirs != 1 {
		t.Errorf("clearing one member's history left %d of theirs and %d of another's", mine, theirs)
	}
	if err := s.SetReadingDashboard(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	if n := frontCount(t, s, "SELECT count(*) FROM frontpage_picks"); n != 0 {
		t.Error("turning reading history off kept what it was used for")
	}
}

// One shared word is enough from editors who choose a few stories a day,
// and not from a busy front page.
func TestChosenFrontPagesNeedLess(t *testing.T) {
	t.Parallel()
	reader := plainReader()
	reader.taste = reader.space.weigh(termVector{"neanderth": .1, "neanderthal": .1, "bread": .5, "oven": .5, "restaurant": .5, "poet": .4, "garden": .4, "cheese": .4})
	story := func(source string) []frontStory {
		f, ok := newFrontStory(source, "aa", "Most of the stories we tell about Neanderthals are confessions about ourselves", "https://essay-example.org/", 0, frontNow)
		if !ok {
			t.Fatal("not a story")
		}
		return []frontStory{f}
	}
	got := choosePicks(story("aldaily"), reader, nil, wholeDay, frontNow)
	if len(got) != 1 || !strings.HasSuffix(got[0].Reason, ": neanderthals") {
		t.Errorf("an edited page's story was not picked: %+v", got)
	}
	if got := choosePicks(story("pinboard"), reader, nil, wholeDay, frontNow); len(got) != 0 {
		t.Errorf("a busy page's story was picked on one word: %+v", got)
	}
}
