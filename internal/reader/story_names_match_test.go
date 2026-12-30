// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"testing"
	"time"

	"github.com/airencracken/tidings/internal/names"
)

// namedCandidate has a headline and summary made of numbered words, so that
// two of them share exactly the words asked for.
func namedCandidate(feed int64, publisher string, headline, summary [2]int, who ...string) repeatCandidate {
	words := func(kind string, r [2]int) map[string]bool {
		out := map[string]bool{}
		for i := r[0]; i < r[1]; i++ {
			out[fmt.Sprint(kind, i)] = true
		}
		return out
	}
	found := map[string]bool{}
	for _, name := range who {
		found[name] = true
	}
	return repeatCandidate{id: feed, feed: feed, published: 1000, publisher: publisher, stems: words("h", headline), bodyStems: words("b", summary),
		headlineNames: func() map[string]bool { return found }}
}

func TestPublishersSharingAHeadlineName(t *testing.T) {
	t.Parallel()
	rarity := storyRarity{headlines: newStemRarity(nil), bodies: newStemRarity(nil)}
	first := namedCandidate(1, "one.example", [2]int{0, 6}, [2]int{0, 10}, "acme", "zed")
	for _, test := range []struct {
		name  string
		other repeatCandidate
		loose bool
		want  bool
	}{
		{"same name, four words", namedCandidate(2, "two.example", [2]int{2, 8}, [2]int{20, 30}, "acme"), false, true},
		{"another name", namedCandidate(2, "two.example", [2]int{2, 8}, [2]int{20, 30}, "other"), false, false},
		{"no name", namedCandidate(2, "two.example", [2]int{2, 8}, [2]int{20, 30}), false, false},
		{"another feed of one publisher", namedCandidate(2, "one.example", [2]int{2, 8}, [2]int{20, 30}, "acme"), false, false},
		{"three words, as similar", namedCandidate(2, "two.example", [2]int{3, 9}, [2]int{6, 16}, "acme"), false, false},
		{"four words, less similar", namedCandidate(2, "two.example", [2]int{2, 12}, [2]int{20, 30}, "acme"), false, false},
		{"similar enough without a name", namedCandidate(2, "one.example", [2]int{1, 7}, [2]int{5, 15}), false, true},
	} {
		if got := rareWordMatch(first, test.other, rarity, test.loose); got != test.want {
			t.Errorf("%s: %v", test.name, got)
		}
		if got := rareWordMatch(test.other, first, rarity, test.loose); got != test.want {
			t.Errorf("%s, the other way: %v", test.name, got)
		}
	}
	// Names are optional evidence, and a denial still sets stories apart.
	other := namedCandidate(2, "two.example", [2]int{2, 8}, [2]int{20, 30}, "acme")
	other.headlineNames = nil
	if rareWordMatch(first, other, rarity, false) {
		t.Error("matched without names")
	}
	other = namedCandidate(2, "two.example", [2]int{2, 8}, [2]int{20, 30}, "acme")
	other.qualifiers = map[string]bool{"not": true}
	if rareWordMatch(first, other, rarity, false) {
		t.Error("a denial matched")
	}
}

func TestNamesInHeadline(t *testing.T) {
	t.Parallel()
	body := "The company said on Monday that Nintendo will open a new studio in Osaka next year."
	if got := namesInHeadline("Nintendo will open a studio in Osaka", body)(); !got["nintendo"] || got["osaka"] {
		t.Errorf("%v", got)
	}
	if got := namesInHeadline("A new studio opens next year", body)(); len(got) != 0 {
		t.Errorf("a name only the summary has: %v", got)
	}
}

var nintendoStories = []groupingStory{
	{"wire", "studio", "Nintendo to build animation studio near Kyoto for games and films", "The company said on Monday that Nintendo will open a new studio next year. It plans to hire two hundred artists and expects films to follow the games.", 3 * time.Hour},
	{"daily", "studio2", "Nintendo will build film and animation studio, hiring hundreds", "Executives at Nintendo told investors about cartoons, theme parks and hiring. The maker of the Switch wants its characters on more screens.", 2 * time.Hour},
}

// Feeds bring stories in one at a time, and an upgrade looks at them again.
func TestStoriesGroupByHeadlineName(t *testing.T) {
	t.Parallel()
	s, ids := groupingFixture(t, nintendoStories...)
	if storyGroupOf(t, s, ids["studio2"]) != storyGroupOf(t, s, ids["studio"]) {
		t.Fatal("two publishers' reports are apart")
	}
	tasteExec(t, s, "DELETE FROM story_variants; DROP TABLE followed_names; DROP TABLE story_splits; PRAGMA user_version=35")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	if storyGroupOf(t, upgraded, ids["studio2"]) != storyGroupOf(t, upgraded, ids["studio"]) {
		t.Error("the upgrade did not look at stories again")
	}
}

func TestNewYearIsNoName(t *testing.T) {
	t.Parallel()
	net, err := names.Default()
	if err != nil {
		t.Fatal(err)
	}
	text := "Where to watch New Year's Eve fireworks. Crowds gather on New Year’s Eve before the New Year ceasefire begins."
	for _, n := range names.Settle(net.InStory(text), text, nil) {
		if _, show := names.Decide(n.Key, n.Uses, nil); show && (n.Key == "eve" || n.Key == "year") {
			t.Errorf("%s is shown as a name", n.Key)
		}
	}
	for _, key := range []string{"year", "eve"} {
		if _, show := names.Decide(key, []names.Chances{{0, 0, 0, 0, 1}}, nil); show {
			t.Errorf("%s is shown when the net is sure", key)
		}
	}
}
