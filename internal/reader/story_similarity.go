// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"math"
	"strings"
	"unicode"
)

// Words that say little about which story a headline tells. Rarity weights
// handle the rest on a busy shelf; this list keeps small shelves honest.
var headlineFillers = map[string]bool{
	"a": true, "an": true, "and": true, "as": true, "at": true, "by": true, "for": true, "from": true, "in": true, "is": true,
	"it": true, "of": true, "on": true, "or": true, "the": true, "to": true, "with": true, "into": true, "onto": true, "over": true,
	"after": true, "amid": true, "about": true, "against": true, "before": true, "but": true, "be": true, "been": true, "are": true,
	"was": true, "were": true, "has": true, "have": true, "had": true, "its": true, "his": true, "her": true, "their": true,
	"this": true, "that": true, "these": true, "those": true, "than": true, "more": true, "most": true, "up": true, "out": true,
	"what": true, "why": true, "how": true, "who": true, "when": true, "where": true, "which": true, "will": true, "would": true,
	"could": true, "should": true, "may": true, "might": true, "can": true, "say": true, "says": true, "said": true, "new": true,
	"watch": true, "live": true, "video": true, "update": true, "updates": true, "here": true, "s": true, "we": true, "you": true,
	"they": true, "he": true, "she": true, "our": true, "your": true, "just": true, "now": true, "via": true, "also": true,
	"no": true, "not": true, "never": true, "without": true,
}

// contractions spells out negations, so "won't" is "not" and leaves no
// stray "wo", and drops possessive endings.
var contractions = strings.NewReplacer(
	"won't", "will not", "won’t", "will not", "can't", "can not", "can’t", "can not",
	"shan't", "shall not", "shan’t", "shall not", "n't", " not", "n’t", " not", "'s", "", "’s", "")

// headlineStems splits a headline into lower-case word stems, so "kills",
// "killed" and "killing" count as one word, without fillers.
func headlineStems(title string) map[string]bool {
	title = strings.ToLower(title)
	title = contractions.Replace(title)
	stems := map[string]bool{}
	for _, word := range strings.FieldsFunc(title, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	}) {
		if len(word) < 2 || headlineFillers[word] {
			continue
		}
		stems[wordStem(word)] = true
	}
	return stems
}

// wordStem trims common English endings. It is deliberately rough: both
// headlines pass through it, so it only has to be consistent.
func wordStem(word string) string {
	if strings.IndexFunc(word, unicode.IsNumber) >= 0 || len(word) <= 3 {
		return word
	}
	switch {
	case strings.HasSuffix(word, "ies") && len(word) > 4:
		word = word[:len(word)-3] + "y"
	case strings.HasSuffix(word, "ing") && len(word) > 5:
		word = word[:len(word)-3]
	case strings.HasSuffix(word, "ed") && len(word) > 4:
		word = word[:len(word)-2]
	case strings.HasSuffix(word, "es") && len(word) > 4 && strings.ContainsAny(word[len(word)-3:len(word)-2], "sxzh"):
		word = word[:len(word)-2]
	case strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss") && !strings.HasSuffix(word, "us") && !strings.HasSuffix(word, "is"):
		word = word[:len(word)-1]
	}
	if len(word) > 4 && strings.HasSuffix(word, "e") {
		word = word[:len(word)-1]
	}
	return word
}

// stemRarity weighs stems by how few stories on the shelf use them: a name
// that appears in two headlines says far more than "Trump" or "court".
type stemRarity struct {
	stories float64
	counts  map[string]int
}

func newStemRarity(headlines []map[string]bool) stemRarity {
	r := stemRarity{stories: float64(len(headlines)), counts: map[string]int{}}
	for _, stems := range headlines {
		for stem := range stems {
			r.counts[stem]++
		}
	}
	return r
}

// weight is an inverse document frequency with a floor of imagined stories,
// so on a small shelf every word looks fairly common rather than rare.
func (r stemRarity) weight(stem string) float64 {
	const imagined = 200
	return math.Log((r.stories + imagined) / float64(r.counts[stem]+1))
}

// headlineSimilarity is the cosine of two headlines' weighted stems and the
// number of stems they share.
func (r stemRarity) headlineSimilarity(a, b map[string]bool) (float64, int) {
	var shared, left, right float64
	n := 0
	for stem := range a {
		w := r.weight(stem)
		left += w * w
		if b[stem] {
			shared += w * w
			n++
		}
	}
	for stem := range b {
		w := r.weight(stem)
		right += w * w
	}
	if left == 0 || right == 0 {
		return 0, 0
	}
	return shared / math.Sqrt(left*right), n
}

// storyRarity weighs headline and summary words separately, since a word
// that is rare in headlines may be common in summaries.
type storyRarity struct{ headlines, bodies stemRarity }

// summaryWords is how many distinct words a feed summary needs before it
// counts as evidence; shorter ones are mostly a byline or a teaser.
const summaryWords = 8

// storySimilarity is the cosine of two stories' weighted words, headline
// words counting twice as much as words from the feed's own summary.
// Members' fetched articles are never used, so grouping is the same for the
// whole household.
func (r storyRarity) storySimilarity(titleA, bodyA, titleB, bodyB map[string]bool) float64 {
	vector := func(title, body map[string]bool) map[string]float64 {
		v := make(map[string]float64, len(title)+len(body))
		for stem := range body {
			v[stem] = r.bodies.weight(stem)
		}
		for stem := range title {
			v[stem] += 2 * r.headlines.weight(stem)
		}
		return v
	}
	a, b := vector(titleA, bodyA), vector(titleB, bodyB)
	var dot, left, right float64
	for stem, x := range a {
		left += x * x
		dot += x * b[stem]
	}
	for _, y := range b {
		right += y * y
	}
	if left == 0 || right == 0 {
		return 0
	}
	return dot / math.Sqrt(left*right)
}
