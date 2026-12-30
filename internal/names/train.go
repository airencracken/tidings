// SPDX-License-Identifier: AGPL-3.0-or-later

package names

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"unicode/utf8"
)

// Marked is a sentence with the names someone, or a larger model, marked.
type Marked struct {
	Text  string
	Names []Mark
	// Only means nothing is known about the other names in the sentence, as
	// when a reader fixed a single one.
	Only bool
}

// Mark is a name at byte offsets in the sentence.
type Mark struct {
	Start, End int
	Kind       Kind
	// Sure is how sure the marker was, from 0 to 1.
	Sure float32
}

// Example is one mention to learn from.
type Example struct {
	which, rest []uint32
	Kind        Kind
	weight      float32
}

// Count learns how often each word is written in lower case.
func Count(sentences []Marked) map[string]uint8 {
	lower, all := map[string]int{}, map[string]int{}
	for _, s := range sentences {
		for i, t := range tokens(s.Text) {
			w := bare(t.text)
			if i == 0 || !isWord(w) || len(w) > 60 {
				continue
			}
			low := strings.ToLower(w)
			all[low]++
			if low == w {
				lower[low]++
			}
		}
	}
	out := map[string]uint8{}
	for w, n := range all {
		if n >= 5 && len(w) < 256 {
			out[w] = uint8(10 * lower[w] / n)
		}
	}
	return out
}

// New makes an untrained net that knows these words.
func New(common map[string]uint8, random *rand.Rand) *Net {
	n := newNet()
	n.common = common
	for i := range n.table {
		n.table[i] = float32(random.NormFloat64() * .05)
	}
	for _, layer := range []struct {
		w    []float32
		size int
	}{{n.first, width}, {n.second, hidden}} {
		for i := range layer.w {
			if i%(layer.size+1) < layer.size {
				layer.w[i] = float32(random.NormFloat64() / math.Sqrt(float64(layer.size)))
			}
		}
	}
	return n
}

// Examples pairs the names Find sees with the marks.
func (n *Net) Examples(sentences []Marked) []Example {
	var out []Example
	for _, s := range sentences {
		for _, m := range Find(s.Text, n.Commonness) {
			if s.Only && !slices.ContainsFunc(s.Names, func(mark Mark) bool { return mark.Start < m.End && mark.End > m.Start }) {
				continue
			}
			kind, weight, ok := settle(m, s.Names)
			if !ok {
				continue
			}
			which, rest := n.clues(m)
			out = append(out, Example{which, rest, kind, weight})
		}
	}
	return out
}

// settle decides what a mention is from the marks. ok is false when they
// disagree about where the name ends or are unsure.
func settle(m Mention, marks []Mark) (kind Kind, weight float32, ok bool) {
	end := m.Start + len(m.Name)
	for _, mark := range marks {
		if mark.End <= m.Start || mark.Start >= m.End {
			continue
		}
		switch {
		case mark.End != end && mark.End != m.End:
			// Part of a longer name is no name. Anything else is unclear.
			return None, .5, mark.Start <= m.Start && mark.End > m.End
		case mark.Start < m.Start && strings.Count(m.Name, " ") == 0 && utf8.RuneCountInString(m.Name) < 3:
			return None, .5, true
		case mark.Sure < .5:
			return None, 0, false
		}
		return mark.Kind, mark.Sure, true
	}
	return None, 1, true
}

// Train learns from the examples, going through them all rounds times.
func (n *Net) Train(examples []Example, rounds int, random *rand.Rand) {
	const start = .05
	tableSeen, firstSeen, secondSeen := make([]float32, len(n.table)), make([]float32, len(n.first)), make([]float32, len(n.second))
	// Each number moves less the more it has moved before.
	step := func(value, seen *float32, slope, rate float32) {
		*seen += slope * slope
		*value -= rate * slope / float32(math.Sqrt(float64(*seen)+1e-6))
	}
	order := make([]int, len(examples))
	for i := range order {
		order[i] = i
	}
	var sum, back [width]float32
	var mid, midBack [hidden]float32
	var out [kinds]float32
	clues := make([]uint32, 0, 80)
	for round := range rounds {
		rate := float32(start * (1 - float64(round)/float64(rounds)))
		random.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		for _, i := range order {
			e := examples[i]
			clues = clues[:0]
			if random.Float64() > .5 {
				clues = append(clues, e.which...)
			}
			for _, c := range e.rest {
				if random.Float64() > .15 {
					clues = append(clues, c)
				}
			}
			n.pass(clues, &sum, &mid, &out)
			midBack, back = [hidden]float32{}, [width]float32{}
			for k := range kinds {
				slope := out[k]
				if k == e.Kind {
					slope--
				}
				slope *= e.weight
				row := int(k) * (hidden + 1)
				for j, v := range mid {
					if v > 0 {
						midBack[j] += slope * n.second[row+j]
						step(&n.second[row+j], &secondSeen[row+j], slope*v, rate)
					}
				}
				step(&n.second[row+hidden], &secondSeen[row+hidden], slope, rate)
			}
			for j, slope := range midBack {
				if mid[j] <= 0 {
					continue
				}
				row := j * (width + 1)
				for i, s := range sum {
					if s > 0 {
						back[i] += slope * n.first[row+i]
						step(&n.first[row+i], &firstSeen[row+i], slope*s, rate)
					}
				}
				step(&n.first[row+width], &firstSeen[row+width], slope, rate)
			}
			for _, c := range clues {
				row := int(c) * width
				for i, slope := range back {
					if slope != 0 {
						step(&n.table[row+i], &tableSeen[row+i], slope, rate)
					}
				}
			}
		}
	}
}

// Check says how often the net agrees with examples it did not learn from:
// about the exact kind, and about whether the words are a name at all.
func (n *Net) Check(examples []Example) (exact, name float64, count int) {
	var sum [width]float32
	var mid [hidden]float32
	var out [kinds]float32
	for _, e := range examples {
		n.pass(append(append([]uint32{}, e.which...), e.rest...), &sum, &mid, &out)
		best := None
		for k := range kinds {
			if out[k] > out[best] {
				best = k
			}
		}
		if best == e.Kind {
			exact++
		}
		if (best == None) == (e.Kind == None) {
			name++
		}
	}
	total := float64(max(1, len(examples)))
	return exact / total, name / total, len(examples)
}
