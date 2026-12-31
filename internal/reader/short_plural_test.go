// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"strings"
	"testing"
)

func TestShortPluralsMeet(t *testing.T) {
	t.Parallel()
	finds := func(interest, title string) bool {
		return bestTopicMatch(readingInterests([]string{interest}), storyFields(title, nil, "", "")).Score > 0
	}
	mutes := func(topic, title string) bool { return topicMuted(title, nil, "", []string{topic}) }
	for _, pair := range [][2]string{{"EV", "EVs"}, {"PC", "PCs"}, {"GPU", "GPUs"}, {"CPU", "CPUs"}, {"car", "cars"}, {"dog", "dogs"}} {
		for _, p := range [][2]string{pair, {pair[1], pair[0]}} {
			title := "A look at " + p[1] + ", and what comes next"
			if !finds(p[0], title) || !mutes(p[0], title) {
				t.Errorf("%q does not meet %q", p[0], title)
			}
		}
	}
	for _, p := range [][2]string{{"new", "The news at noon"}, {"news", "A new bakery"}, {"mar", "Rovers on Mars"}, {"io", "An iOS update"}, {"it", "A city and its trams"}, {"bu", "A bus to the coast"}, {"gp", "GPS for walkers"}, {"EV", "An evening of song"}} {
		if finds(p[0], p[1]) || mutes(p[0], p[1]) {
			t.Errorf("%q meets %q", p[0], p[1])
		}
	}
}

func FuzzShortPlural(f *testing.F) {
	for _, word := range []string{"evs", "gpus", "news", "", "s", "ss", "日本s", "c++"} {
		f.Add(word)
	}
	f.Fuzz(func(t *testing.T, word string) {
		short, changed := shortPlural(word)
		if changed && short+"s" != word || !changed && short != word {
			t.Errorf("%q became %q", word, short)
		}
		if again, more := shortPlural(short); changed && more && !strings.HasSuffix(short, "s") {
			t.Errorf("%q folds twice, to %q", word, again)
		}
	})
}
