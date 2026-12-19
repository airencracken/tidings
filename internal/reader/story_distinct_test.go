package reader

import (
	"strings"
	"testing"
	"time"
)

func headlineCandidate(feed, published int64, title string) repeatCandidate {
	c := repeatCandidate{feed: feed, published: published, title: title}
	c.terms, c.qualifiers = storyTerms(title)
	c.stems = headlineStems(title)
	return c
}

func TestDistinctStoriesStayApart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		label, a, b string
		want        bool
	}{
		{"different weekdays", "NYT Connections hints and answers for Thursday", "NYT Connections hints and answers for Friday", true},
		{"different months", "Best new albums of October", "Best new albums of November", true},
		{"same weekday", "Storm hits coast on Friday", "Coast braces as storm hits Friday", false},
		{"one date only", "Storm hits coast", "Storm hits coast on Friday", false},
		{"reversed roles", "Arsenal beat Chelsea to go top of the Premier League", "Chelsea beat Arsenal in the Women's Super League", true},
		{"reversed lawsuit", "Apple sues Samsung over phone design", "Samsung sues Apple over phone design", true},
		{"same roles", "Arsenal beat Chelsea to go top", "Arsenal beat Chelsea in London derby", false},
		{"verb at the edge", "Beat Chelsea", "Chelsea beat", false},
		{"may is a verb", "Court may rule in favor of city", "Court may rule against city", false},
		{"no role verb", "Arsenal and Chelsea draw", "Chelsea and Arsenal draw", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := distinctStories(headlineCandidate(1, 1, tc.a), headlineCandidate(2, 0, tc.b)); got != tc.want {
				t.Fatalf("distinctStories = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestContractedNegationKeepsStoriesApart(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{
		{"Fed won't cut interest rates in March, Powell signals", "Fed will cut interest rates in March, Powell signals"},
		{"Court can't block the new harbor ferry plan", "Court can block the new harbor ferry plan"},
		{"Mayor doesn’t back electric ferry service plan", "Mayor does back electric ferry service plan"},
	} {
		_, negated := storyTerms(pair[0])
		_, plain := storyTerms(pair[1])
		if !negated["not"] || plain["not"] {
			t.Fatalf("%q: negation not read: %v / %v", pair[0], negated, plain)
		}
		if ok, _ := compatibleQualifiers(negated, plain); ok {
			t.Fatalf("%q matched its opposite", pair[0])
		}
		rarity := storyRarity{headlines: newStemRarity(nil), bodies: newStemRarity(nil)}
		if sameStory(headlineCandidate(1, 2, pair[0]), headlineCandidate(2, 1, pair[1]), rarity) {
			t.Fatalf("%q grouped with its opposite", pair[0])
		}
	}
	words := headlineWords("Harbor's ferry won't run")
	if strings.Join(words, " ") != "harbor ferry will not run" {
		t.Fatalf("headline words: %v", words)
	}
}

func TestSeriesLabelComparesTheNews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ title, label, rest string }{
		{"Morning briefing: Ukraine talks, storm warnings", "morning briefing", "Ukraine talks, storm warnings"},
		{"A very long headline with many words: and more", "", "A very long headline with many words: and more"},
		{"Trailing colon:", "", "Trailing colon:"},
		{"No label here", "", "No label here"},
	} {
		label, rest := seriesLabel(tc.title)
		if label != tc.label || rest != tc.rest {
			t.Fatalf("%q: got %q / %q", tc.title, label, rest)
		}
	}
	a := headlineCandidate(1, 2, "Morning briefing: Ukraine talks stall, storm warnings for the coast")
	b := headlineCandidate(1, 1, "Morning briefing: budget vote delayed, storm warnings for the coast")
	sa, sb := withoutSeriesLabel(a, b)
	if sa.terms["morning"] || sb.terms["briefing"] || !sa.terms["ukraine"] {
		t.Fatalf("label not removed: %v %v", sa.terms, sb.terms)
	}
	// Different sources keep the whole headline.
	other := headlineCandidate(2, 1, b.title)
	if _, ob := withoutSeriesLabel(a, other); !ob.terms["morning"] {
		t.Fatal("label removed across sources")
	}
}

// Through the store: pairs that used to stack now stay apart, and a real
// repeat still stacks.
func TestShelfKeepsLookalikeStoriesApart(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	a := testSource(t, s, 2, "daily-desk", false)
	b := testSource(t, s, 2, "sports-desk", false)
	now := time.Now().Unix()
	day := int64(20 * 3600)
	applyRepeatStories(t, s, a,
		repeatStory("conn-thu", "NYT Connections hints and answers for Thursday", now-day),
		repeatStory("brief-1", "Morning briefing: Ukraine talks stall, storm warnings for the coast", now-day),
		repeatStory("fed-1", "Fed won't cut interest rates in March, Powell signals", now-day),
	)
	applyRepeatStories(t, s, a,
		repeatStory("conn-fri", "NYT Connections hints and answers for Friday", now),
		repeatStory("brief-2", "Morning briefing: budget vote delayed, storm warnings for the coast", now),
	)
	fed := repeatStory("fed-2", "Fed will cut interest rates in March, Powell signals", now)
	fed.URL = "https://sports.example.net/fed"
	arsenal := repeatStory("ars-1", "Arsenal beat Chelsea to go top of the Premier League table", now-day)
	arsenal.URL = "https://sports.example.net/ars-1"
	chelsea := repeatStory("ars-2", "Chelsea beat Arsenal to go top of the Super League table", now)
	chelsea.URL = "https://sports.example.net/ars-2"
	repeat := repeatStory("ferry", ferryHeadline, now)
	repeat.URL = "https://sports.example.net/ferry"
	applyRepeatStories(t, s, b, fed, arsenal, chelsea, repeat)
	applyRepeatStories(t, s, a, repeatStory("ferry-a", ferryHeadline, now-60))

	grouped := func(x, y int64) bool {
		var n int
		if err := s.DB.QueryRow(`SELECT count(*) FROM story_variants v WHERE (v.entry_id=? AND v.anchor_id=?) OR (v.entry_id=? AND v.anchor_id=?)
 OR EXISTS(SELECT 1 FROM story_variants p JOIN story_variants q ON p.anchor_id=q.anchor_id WHERE p.entry_id=? AND q.entry_id=?)`, x, y, y, x, x, y).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	for _, pair := range [][3]any{
		{a, "conn-thu", "conn-fri"}, {a, "brief-1", "brief-2"},
	} {
		f := pair[0].(Feed)
		if grouped(repeatID(t, s, f, pair[1].(string)), repeatID(t, s, f, pair[2].(string))) {
			t.Fatalf("%s stacked with %s", pair[1], pair[2])
		}
	}
	if grouped(repeatID(t, s, a, "fed-1"), repeatID(t, s, b, "fed-2")) {
		t.Fatal("won't cut stacked with will cut")
	}
	if grouped(repeatID(t, s, b, "ars-1"), repeatID(t, s, b, "ars-2")) {
		t.Fatal("reversed result stacked")
	}
	if !grouped(repeatID(t, s, a, "ferry-a"), repeatID(t, s, b, "ferry")) {
		t.Fatal("a real repeat no longer stacks")
	}
}

// Property: distinctStories is symmetric, and a headline is never distinct
// from itself.
func TestDistinctStoriesSymmetric(t *testing.T) {
	t.Parallel()
	parts := []string{"Arsenal", "beat", "Chelsea", "on", "Friday", "Thursday", "sues", "Apple", "Samsung", "in", "October", "not", "won't", "the"}
	for i := range 400 {
		x, y := "", ""
		for j := range 2 + i%6 {
			x += parts[(i*7+j*3)%len(parts)] + " "
			y += parts[(i*5+j*11+1)%len(parts)] + " "
		}
		a, b := headlineCandidate(1, 1, x), headlineCandidate(2, 1, y)
		if distinctStories(a, b) != distinctStories(b, a) {
			t.Fatalf("asymmetric: %q vs %q", x, y)
		}
		if distinctStories(a, a) {
			t.Fatalf("distinct from itself: %q", x)
		}
	}
}

// A story that matches a group member must also be near the group's first
// story; that looser test refuses distinct stories too.
func TestNearStoryRefusesDistinctStories(t *testing.T) {
	t.Parallel()
	rarity := storyRarity{headlines: newStemRarity(nil), bodies: newStemRarity(nil)}
	anchor := headlineCandidate(1, 1, "Arsenal beat Chelsea to go top of the Premier League table")
	joiner := headlineCandidate(2, 2, "Chelsea beat Arsenal to go top of the Premier League table")
	if nearStory(joiner, anchor, rarity) {
		t.Fatal("a reversed result was near the group's first story")
	}
	same := headlineCandidate(2, 2, "Arsenal beat Chelsea to go top of the Premier League table again")
	if !nearStory(same, anchor, rarity) {
		t.Fatal("a close retelling was not near")
	}
}
