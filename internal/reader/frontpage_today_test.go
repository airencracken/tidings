// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// openNow is an hour at which only today is open.
var openNow = time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)

func todayHit(id int, title string, points int, age time.Duration) hnHit {
	return hnHit{fmt.Sprint(id), title, fmt.Sprintf("https://s%d-example.org/", id), points, openNow.Add(-age).Unix()}
}

// While a day is open a story counts at 100 points or when it is climbing,
// and one that counted keeps its points up to date after it slows.
func TestTodayCountsWhatIsClimbing(t *testing.T) {
	t.Parallel()
	h, server := frontHarness(t)
	hits := []hnHit{
		todayHit(1, "Well known", 100, 14*time.Hour),
		todayHit(2, "Climbing", 40, 2*time.Hour),
		todayHit(3, "Slow", 99, 14*time.Hour),
		todayHit(4, "Quiet", 39, time.Hour),
	}
	server.hits = func(from, to int64) []hnHit {
		if from != openNow.Truncate(24*time.Hour).Unix() || to != from+86400 {
			t.Errorf("asked for %d to %d", from, to)
		}
		return hits
	}
	kept := func() string {
		var got string
		if err := h.store.DB.QueryRow("SELECT group_concat(key||':'||points,' ') FROM (SELECT * FROM frontpage_stories ORDER BY key)").Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if asked, err := h.app.readHNToday(t.Context(), openNow); err != nil || !asked {
		t.Fatal(asked, err)
	}
	if got := kept(); got != "1:100 2:40" || server.least[0] != "40" {
		t.Errorf("kept %q, asked for %s points", got, server.least[0])
	}
	if asked, err := h.app.readHNToday(t.Context(), openNow.Add(59*time.Minute)); err != nil || asked {
		t.Errorf("asked again within the hour: %v %v", asked, err)
	}
	hits[1].Points = 45
	if _, err := h.app.readHNToday(t.Context(), openNow.Add(8*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := kept(); got != "1:100 2:45" {
		t.Errorf("after it slowed: %q", got)
	}
}

// Until noon the day before is open too.
func TestOpenSince(t *testing.T) {
	t.Parallel()
	day := openNow.Truncate(24 * time.Hour)
	for hour, want := range map[int]time.Time{0: day.AddDate(0, 0, -1), 11: day.AddDate(0, 0, -1), 12: day, 23: day} {
		if got := openSince(day.Add(time.Duration(hour) * time.Hour)); !got.Equal(want) {
			t.Errorf("at %d:00 open since %s", hour, got)
		}
	}
}

func TestRoomOpensThroughTheDay(t *testing.T) {
	t.Parallel()
	day := openNow.Truncate(24 * time.Hour)
	for hour, want := range map[int]int{-1: 1, 0: 1, 2: 1, 3: 2, 12: 5, 21: 8, 35: 8} {
		if got := roomAt(day, day.Add(time.Duration(hour)*time.Hour), false); got.forYou != want || got.top != 0 {
			t.Errorf("hour %d: %+v, want %d", hour, got, want)
		}
	}
	if got := roomAt(day, day.Add(37*time.Hour), true); got != wholeDay {
		t.Errorf("a settled day has room %+v", got)
	}
}

// One story that fits very well and climbs fast takes the next place early,
// and only one.
func TestAnOutstandingStoryDoesNotWait(t *testing.T) {
	t.Parallel()
	reader := plainReader()
	reader.topics = readingInterests([]string{"darkroom"})
	story := func(key, points int) frontStory {
		f := frontTitle(key, "A darkroom", fmt.Sprintf("https://s%d-example.org/", key), points)
		f.Posted = openNow.Add(-2 * time.Hour)
		return f
	}
	room := pickRoom{forYou: 1, early: true}
	had := choosePicks([]frontStory{story(1, 80)}, reader, nil, room, openNow)
	if pickedKeys(had) != "*1" {
		t.Fatalf("chose %q", pickedKeys(had))
	}
	if got := choosePicks([]frontStory{story(1, 80), story(2, 50)}, reader, had, room, openNow); len(got) != 0 {
		t.Errorf("a slow story did not wait: %q", pickedKeys(got))
	}
	fast := []frontStory{story(1, 80), story(2, 70), story(3, 65)}
	got := choosePicks(fast, reader, had, room, openNow)
	if pickedKeys(got) != "*2" {
		t.Errorf("chose %q, want the fastest one", pickedKeys(got))
	}
	if more := choosePicks(fast, reader, append(got, had...), room, openNow); len(more) != 0 {
		t.Errorf("a second story came early: %q", pickedKeys(more))
	}
	room.early = false
	if got := choosePicks(fast, reader, had, room, openNow); len(got) != 0 {
		t.Errorf("the day went over its limit: %q", pickedKeys(got))
	}
}

// A story on the shelf is not picked again, even from a host many people
// share, where one story does not rule out the next.
func TestAPickedStoryIsNotPickedAgain(t *testing.T) {
	t.Parallel()
	reader := plainReader()
	reader.topics = readingInterests([]string{"darkroom"})
	stories := []frontStory{frontTitle(1, "A darkroom timer", "https://github.com/a/timer", 200), frontTitle(2, "A darkroom clock", "https://github.com/b/clock", 100)}
	had := choosePicks(stories, reader, nil, pickRoom{forYou: 1}, openNow)
	if got := pickedKeys(had) + " then " + pickedKeys(choosePicks(stories, reader, had, wholeDay, openNow)); got != "*1 then *2" {
		t.Errorf("chose %s", got)
	}
}

// One busy subject does not fill the day, counting what is there already.
func TestOneSubjectDoesNotFillTheDay(t *testing.T) {
	t.Parallel()
	reader := plainReader()
	reader.topics = readingInterests([]string{"darkroom", "kernel"})
	var stories []frontStory
	for i := range 6 {
		stories = append(stories, frontTitle(i+1, "A darkroom", fmt.Sprintf("https://s%d-example.org/", i), 900-i))
	}
	stories = append(stories, frontTitle(9, "A kernel", "https://k-example.org/", 100))
	had := choosePicks(stories, reader, nil, pickRoom{forYou: 2}, openNow)
	if got := pickedKeys(had) + " then " + pickedKeys(choosePicks(stories, reader, had, pickRoom{forYou: picksForYou}, openNow)); got != "*1 *2 then *3 *9" {
		t.Errorf("chose %s", got)
	}
}

// The young and quick come before the old and slow of equal fit.
func TestPaceSettlesTies(t *testing.T) {
	t.Parallel()
	reader := plainReader()
	reader.topics = readingInterests([]string{"darkroom"})
	old := frontTitle(1, "A darkroom", "https://old-example.org/", 110)
	old.Posted = openNow.Add(-14 * time.Hour)
	young := frontTitle(2, "A darkroom", "https://young-example.org/", 80)
	young.Posted = openNow.Add(-2 * time.Hour)
	if got := pickedKeys(choosePicks([]frontStory{old, young}, reader, nil, pickRoom{forYou: 1}, openNow)); got != "*2" {
		t.Errorf("chose %q", got)
	}
	if got := (frontStory{Points: 50}).pace(openNow); got != 0 {
		t.Errorf("an unknown age has pace %v", got)
	}
	if got := (frontStory{Points: 50, Posted: openNow.Add(time.Minute)}).pace(openNow); got != 50 {
		t.Errorf("a story minutes old has pace %v", got)
	}
}

func shelfKeys(day frontDay) []string {
	var keys []string
	for _, s := range slices.Concat(day.ForYou, day.Top) {
		keys = append(keys, s.Source+s.Key)
	}
	return keys
}

// Whatever arrives and however often the member looks, a day only grows at
// the top, never past its room, and no story is shown twice.
func TestTheShelfOnlyGrows(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	for _, interest := range []string{"darkroom", "kernel", "garden"} {
		if err := h.store.saveInterest(t.Context(), 2, interest); err != nil {
			t.Fatal(err)
		}
	}
	random := rand.New(rand.NewPCG(12, 30))
	start := openNow.Truncate(24 * time.Hour)
	before := map[string][]string{}
	id := 0
	for at := start; at.Before(start.Add(50 * time.Hour)); at = at.Add(time.Duration(5+random.IntN(90)) * time.Minute) {
		for range random.IntN(4) {
			id++
			title := []string{"A darkroom", "A kernel", "A garden", "Something else"}[random.IntN(4)]
			f, _ := newFrontStory(frontHN, fmt.Sprint(id), title, fmt.Sprintf("https://s%d-example.org/", random.IntN(60)), 40+random.IntN(400), at)
			if err := h.store.saveFrontStories(t.Context(), frontHNToday, []frontStory{f}, nil, "", "", at); err != nil {
				t.Fatal(err)
			}
		}
		if settled := openSince(at).AddDate(0, 0, -1); !settled.Before(start) {
			if err := h.store.saveFrontStories(t.Context(), frontHN, nil, []string{settled.Format(dayLayout)}, "", "", at); err != nil {
				t.Fatal(err)
			}
		}
		days, err := h.app.frontPagesFor(t.Context(), 2, at)
		if err != nil {
			t.Fatal(err)
		}
		addresses := map[string]bool{}
		for _, day := range days {
			when, _ := time.Parse(dayLayout, day.Day)
			if room := roomAt(when, at, !day.Open); len(day.ForYou) > room.forYou || len(day.Top) > room.top {
				t.Fatalf("%s at %s holds %d and %d", day.Day, at, len(day.ForYou), len(day.Top))
			}
			for _, s := range slices.Concat(day.ForYou, day.Top) {
				if addresses[s.URL] {
					t.Fatalf("%s is shown twice", s.URL)
				}
				addresses[s.URL] = true
			}
			var mine []string
			for _, s := range day.ForYou {
				mine = append(mine, s.Key)
			}
			if had := before[day.Day]; len(mine) < len(had) || !slices.Equal(mine[len(mine)-len(had):], had) {
				t.Fatalf("%s at %s went from %v to %v", day.Day, at, had, mine)
			}
			before[day.Day] = mine
		}
	}
	if len(before) < 3 || len(before[start.Format(dayLayout)]) != picksForYou {
		t.Errorf("the days ended as %v", before)
	}
}

// When a day settles, late stories fill the room left and the most upvoted
// join. After that the day is final.
func TestASettledDayGetsOneLastLook(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	if err := h.store.saveInterest(t.Context(), 2, "darkroom"); err != nil {
		t.Fatal(err)
	}
	add := func(key, title string, points int) {
		f, _ := newFrontStory(frontHN, key, title, "https://s"+key+"-example.org/", points, openNow)
		if err := h.store.saveFrontStories(t.Context(), frontHNToday, []frontStory{f}, nil, "", "", openNow); err != nil {
			t.Fatal(err)
		}
	}
	look := func(at time.Time) frontDay {
		days, err := h.app.frontPagesFor(t.Context(), 2, at)
		if err != nil || len(days) != 1 {
			t.Fatalf("%d days, %v", len(days), err)
		}
		return days[0]
	}
	add("1", "A darkroom", 120)
	add("2", "Most upvoted", 900)
	first := look(openNow)
	if got := shelfKeys(first); !slices.Equal(got, []string{"hn1"}) || !first.Open || first.Label() != "Today so far" || first.ForYou[0].Added != 0 {
		t.Fatalf("at first: %+v", first)
	}
	add("3", "Another darkroom", 130)
	if got := shelfKeys(look(openNow.Add(picksLook - time.Minute))); len(got) != 1 {
		t.Errorf("looked again too soon: %v", got)
	}
	if second := look(openNow.Add(picksLook)); !slices.Equal(shelfKeys(second), []string{"hn3", "hn1"}) || second.ForYou[0].Added != openNow.Add(picksLook).Unix() {
		t.Errorf("after ten minutes: %+v", second)
	}
	later := openNow.AddDate(0, 0, 1)
	// The last reading is late: the day keeps what it had.
	if got := look(later); len(shelfKeys(got)) != 2 || got.Open {
		t.Errorf("before the last reading: %+v", got)
	}
	add("4", "A late darkroom", 300)
	if err := h.store.saveFrontStories(t.Context(), frontHN, nil, []string{openNow.Format(dayLayout)}, "", "", later); err != nil {
		t.Fatal(err)
	}
	final := look(later)
	if got := shelfKeys(final); !slices.Equal(got, []string{"hn4", "hn3", "hn1", "hn2"}) || final.Label() != "Tuesday, December 29" {
		t.Errorf("settled as %v, %s", got, final.Label())
	}
	add("5", "One more darkroom", 300)
	if got := shelfKeys(look(later.Add(time.Hour))); len(got) != 4 {
		t.Errorf("a final day changed: %v", got)
	}
}

// Tidings 0.32 stored a finished day as a plain list.
func TestPicksFromAnOlderVersionStand(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	day := openNow.AddDate(0, 0, -2)
	frontAdd(t, h.store, frontHN, "1", day, "Kept", "https://a-example.org/", 200)
	frontAdd(t, h.store, frontHN, "2", day, "Larger", "https://b-example.org/", 900)
	tasteExec(t, h.store, "INSERT INTO frontpage_picks VALUES(2,?,?)", day.Format(dayLayout), `[{"source":"hn","key":"1"}]`)
	days, err := h.app.frontPagesFor(t.Context(), 2, openNow)
	if err != nil || len(days) != 1 || !slices.Equal(shelfKeys(days[0]), []string{"hn1"}) {
		t.Errorf("%+v %v", days, err)
	}
	for _, bad := range []string{"", "7", `"x"`, `{"picks":7}`, "[7]", "{"} {
		if _, err := readDayPicks(bad); err == nil {
			t.Errorf("%q was read as a choice", bad)
		}
	}
}

func TestNewStoriesAreMarkedInWords(t *testing.T) {
	t.Parallel()
	h, _ := frontHarness(t)
	now := time.Now()
	today := now.UTC().Format(dayLayout)
	for key, age := range map[string]time.Duration{"1": time.Minute, "2": 3*time.Hour + time.Minute} {
		frontAdd(t, h.store, frontLobsters, key, now, "Story "+key, "https://s"+key+"-example.org/", 0)
		tasteExec(t, h.store, `INSERT INTO frontpage_picks VALUES(2,?,json_object('final',json('false'),'looked',?,'picks',json_array(json_object('source','lobsters','key',?,'reason','Close','added',?))))
 ON CONFLICT DO UPDATE SET picks=json_insert(picks,'$.picks[#]',json_extract(excluded.picks,'$.picks[0]'))`, today, now.Unix(), key, now.Add(-age).Unix())
	}
	body := h.request(2, "GET", "/front-pages", nil).Body.String()
	for _, want := range []string{"Today so far", "<strong>New</strong> · s1-example.org", "Added 3 hours ago", "The most upvoted stories join"} {
		if !strings.Contains(body, want) {
			t.Errorf("the shelf lacks %q", want)
		}
	}
	if strings.Count(body, "<strong>New</strong>") != 1 || strings.Count(body, "Added ") != 1 {
		t.Error("an older story is marked new, or a new one says when it was added")
	}
	for age, want := range map[time.Duration]string{time.Minute: "Added within the hour", 61 * time.Minute: "Added an hour ago", 26 * time.Hour: "Added 26 hours ago"} {
		if got := frontAdded(now.Add(-age).Unix()); got != want {
			t.Errorf("%v: %q", age, got)
		}
	}
	if frontAdded(0) != "" || frontNew(0) {
		t.Error("a story from the first visit says when it was added")
	}
}
