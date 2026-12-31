// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHabitProperty(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(37, 1)) //nolint:gosec // Repeatable test data.
	for range 2000 {
		liked, skipped, usual := random.IntN(60), random.IntN(60), random.Float64()
		by := habit(liked, skipped, usual)
		if math.IsNaN(by) || math.Abs(by) > habitMost {
			t.Fatalf("%d liked, %d skipped, usually %.2f: %v", liked, skipped, usual, by)
		}
		if liked+skipped < habitLeast && by != 0 {
			t.Fatalf("%d stories already say something: %v", liked+skipped, by)
		}
		if liked+skipped >= habitLeast && (habit(liked+1, skipped, usual) < by || habit(liked, skipped+1, usual) > by) {
			t.Fatalf("%d liked, %d skipped: liking lowers or skipping raises", liked, skipped)
		}
	}
	if habit(9, 0, 0.7) <= 0 || habit(3, 15, 0.7) >= 0 || habit(0, 40, 0.7) != -habitMost {
		t.Error(habit(9, 0, 0.7), habit(3, 15, 0.7), habit(0, 40, 0.7))
	}
	// One exception from someone who otherwise likes everything is not a verdict.
	if by := habit(4, 1, 1); by < -0.5 {
		t.Error("one skip in five counts for", by)
	}
}

// habitWorld has two sources, each with an unread story on one subject and
// earlier ones to have habits about.
func habitWorld(t *testing.T) (*harness, []Feed) {
	t.Helper()
	h := webHarness(t)
	h.app.Catalog = nil
	now := time.Now()
	var feeds []Feed
	for i, name := range []string{"north", "south"} {
		feed := recommendationSource(t, h.store, 2, name, false)
		if err := h.store.Subscribe(t.Context(), 3, []Feed{{URL: feed.URL}}, false); err != nil {
			t.Fatal(err)
		}
		recommendationStory(t, h.store, feed.ID, 0, []string{"Sailing around the northern islands", "Sailing lessons for beginners"}[i], now.Add(-time.Duration(3-i)*time.Hour))
		for n := range 8 {
			recommendationStory(t, h.store, feed.ID, 0, fmt.Sprintf("%s council meeting %d", name, n), now.Add(-time.Duration(48+n)*time.Hour))
		}
		feeds = append(feeds, feed)
	}
	for _, uid := range []int64{2, 3} {
		lookInterests(t, h, uid, "sailing")
	}
	return h, feeds
}

func lookOrder(t *testing.T, h *harness, uid int64) (lookView, []string) {
	t.Helper()
	v, err := h.app.lookStories(t.Context(), uid, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range v.Stories {
		if s.subject == "sailing" {
			out = append(out, s.Source)
		}
	}
	return v, out
}

func TestLookLearnsEachMembersSources(t *testing.T) {
	t.Parallel()
	h, feeds := habitWorld(t)
	before, first := lookOrder(t, h, 2)
	_, other := lookOrder(t, h, 3)
	if before.Habits || len(first) != 2 {
		t.Fatal(before.Habits, first)
	}
	id := func(title string) int64 {
		n, err := strconv.ParseInt(lookID(t, h, title), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Member 2 skips what the source on top has, and opens or saves the other's.
	top, low := "north", "south"
	if strings.Contains(first[0], "south") {
		top, low = low, top
	}
	for n := range 8 {
		if err := h.store.SetState(t.Context(), 2, id(fmt.Sprintf("%s council meeting %d", top, n)), "skipped", true); err != nil {
			t.Fatal(err)
		}
		liked := id(fmt.Sprintf("%s council meeting %d", low, n))
		if n%4 != 0 {
			tasteExec(t, h.store, "INSERT INTO story_visits(user_id,entry_id,opened) VALUES(2,?,?)", liked, time.Now().Unix())
		} else if err := h.store.SetState(t.Context(), 2, liked, "saved", true); err != nil {
			t.Fatal(err)
		}
	}
	after, second := lookOrder(t, h, 2)
	if !after.Habits || len(second) != 2 || second[0] != first[1] {
		t.Errorf("before %q, after %q", first, second)
	}
	if !strings.Contains(h.request(2, "GET", lookPath, nil).Body.String(), "ones you skip come lower") {
		t.Error("the page doesn't say what changed the order")
	}
	if v, same := lookOrder(t, h, 3); v.Habits || !slices.Equal(same, other) {
		t.Errorf("another member's habits changed the list: %q, then %q", other, same)
	}
	if strings.Contains(h.request(3, "GET", lookPath, nil).Body.String(), "ones you skip come lower") {
		t.Error("a member with no habits is told about them")
	}
	got, err := h.store.lookHabits(t.Context(), 2, time.Now())
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	for _, feed := range feeds {
		if up := got[feed.URL] > 0; up != strings.Contains(feed.URL, low) {
			t.Error(feed.URL, got[feed.URL])
		}
	}
	// Old stories say nothing about today's habits.
	if got, err := h.store.lookHabits(t.Context(), 2, time.Now().AddDate(0, 0, habitDays+5)); err != nil || len(got) != 0 {
		t.Error(got, err)
	}
}

func TestReadStoriesAreNoHabitAndChoicesAre(t *testing.T) {
	t.Parallel()
	h, _ := habitWorld(t)
	tasteExec(t, h.store, "INSERT INTO states(user_id,entry_id,read) SELECT 2,id,1 FROM entries WHERE title LIKE '%council%'")
	if got, err := h.store.lookHabits(t.Context(), 2, time.Now()); err != nil || len(got) != 0 {
		t.Error("stories marked as read count", got, err)
	}
	// Sources a member doesn't follow have only the choices made on the page.
	for i, kind := range []string{"skip", "less", "skip", "source", "skip", "less", "skip", "less", "skip"} {
		if got, err := h.store.lookHabits(t.Context(), 2, time.Now()); err != nil || len(got) != 0 {
			t.Error("too few skips count, or another choice does", i, got, err)
		}
		tasteExec(t, h.store, "INSERT INTO look_choices(user_id,kind,key,title,opening,source,source_key,created) VALUES(2,?,?,'','','',?,?)", kind, "https://away.example.net/"+strconv.Itoa(i), "https://away.example.net/feed", time.Now().Unix())
	}
	got, err := h.store.lookHabits(t.Context(), 2, time.Now())
	if err != nil || len(got) != 1 || got["https://away.example.net/feed"] >= 0 {
		t.Error(got, err)
	}
}

func TestChooseStoriesTakesTurnsAndKeepsRoomForMeaning(t *testing.T) {
	t.Parallel()
	var all []lookStory
	add := func(n int, subject string, meant bool, rank float64) {
		for i := range n {
			key := fmt.Sprint(subject, meant, i)
			s := lookStory{Key: key, SourceKey: key, subject: subject, meant: meant, rank: rank - float64(i)/100}
			s.ID = int64(len(all) + 1)
			all = append(all, s)
		}
	}
	add(20, "a", false, 9)
	add(20, "b", false, 8)
	add(20, "c", false, 7)
	add(20, "d", false, 6)
	add(1, "e", false, 1)
	add(5, "c", true, 3)
	add(5, "d", true, 2)
	got := map[string]int{}
	list := chooseStories(all)
	for _, s := range list {
		got[s.subject]++
		if s.meant {
			got["meant"]++
		}
	}
	// Each interest with a find by meaning gets one place for it.
	if len(list) != lookLimit || got["a"] != 3 || got["e"] != 1 || got["meant"] != 2 || got["c"] > 3 || got["d"] > 3 {
		t.Errorf("%d stories: %v", len(list), got)
	}
	add(5, "e", true, 1)
	add(5, "f", true, 1)
	meant := 0
	for _, s := range chooseStories(all) {
		if s.meant {
			meant++
		}
	}
	if meant < lookMeant || meant > lookMeant+1 {
		t.Error(meant, "found by meaning")
	}
}

func TestTurnsLeaveRoomForNewPlaces(t *testing.T) {
	t.Parallel()
	var all []lookStory
	for i := range 40 {
		key := strconv.Itoa(i)
		s := lookStory{Key: key, SourceKey: key, subject: []string{"a", "b", "c", "d"}[i%4], rank: 9}
		if s.ID = int64(i + 1); i >= 30 {
			s.ID, s.rank = 0, 1
		}
		all = append(all, s)
	}
	known := 0
	list := chooseStories(all)
	for _, s := range list {
		if s.ID != 0 {
			known++
		}
	}
	if len(list) != lookLimit || known != lookKnown {
		t.Errorf("%d stories, %d followed", len(list), known)
	}
}
