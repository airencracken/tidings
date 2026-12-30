// SPDX-License-Identifier: AGPL-3.0-or-later

// Package topics says what a story is about, from a fixed list of topics. A
// small neural network reads the words of the headline and the opening.
// Everything runs on this server.
package topics

import (
	_ "embed"
	"hash/crc32"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

//go:embed topics.txt
var list string

// Names are the topics, in the order the net knows them.
var Names = strings.Split(strings.TrimSpace(list), "\n")

const (
	buckets = 1 << 16
	width   = 48
	// opening is how much of a story is read, in bytes.
	opening = 1200
	// titleTimes is how much more a word in the headline counts.
	titleTimes = 3
)

// Net judges topics. Each clue has a row in the table, the rows are averaged,
// and each topic weighs the average.
type Net struct {
	table []float32 // buckets rows of width
	out   []float32 // a row of width+1 for each topic, the last for a constant
}

type clue struct {
	row    uint32
	weight float32
}

func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '+' && r != '#' })
}

// clues are the words and pairs of words in a story.
func clues(title, body string) []clue {
	if len(body) > opening {
		body = strings.ToValidUTF8(body[:opening], "")
	}
	var out []clue
	for i, part := range []string{title, body} {
		weight := float32(1)
		if i == 0 {
			weight = titleTimes
		}
		before := ""
		for _, w := range words(part) {
			if utf8.RuneCountInString(w) > 30 {
				before = ""
				continue
			}
			out = append(out, clue{crc32.ChecksumIEEE([]byte(w)) % buckets, weight})
			if before != "" {
				out = append(out, clue{crc32.ChecksumIEEE([]byte(before+" "+w)) % buckets, weight})
			}
			before = w
		}
	}
	return out
}

func (n *Net) pass(clues []clue, sum *[width]float32, out []float32) {
	*sum = [width]float32{}
	total := float32(0)
	for _, c := range clues {
		row := n.table[int(c.row)*width : int(c.row)*width+width]
		for i, v := range row {
			sum[i] += v * c.weight
		}
		total += c.weight
	}
	if total > 0 {
		for i := range sum {
			sum[i] /= total
		}
	}
	for t := range out {
		row := n.out[t*(width+1) : (t+1)*(width+1)]
		v := row[width]
		for i, x := range sum {
			v += x * row[i]
		}
		out[t] = float32(1 / (1 + math.Exp(-float64(v))))
	}
}

// Judge is how likely each topic is, in the order of Names.
func (n *Net) Judge(title, body string) []float32 {
	var sum [width]float32
	out := make([]float32, len(Names))
	n.pass(clues(title, body), &sum, out)
	return out
}

// Example is a story with how sure its teacher was of each topic.
type Example struct {
	Title, Body string
	Topics      []float32
}

// New is a net that knows nothing yet.
func New(random *rand.Rand) *Net {
	n := &Net{table: make([]float32, buckets*width), out: make([]float32, len(Names)*(width+1))}
	for i := range n.table {
		n.table[i] = float32(random.NormFloat64() * .1)
	}
	for t := range Names {
		n.out[t*(width+1)+width] = -3
	}
	return n
}

// Train learns from the examples, going through them all rounds times.
func (n *Net) Train(examples []Example, rounds int, random *rand.Rand) {
	const start = .15
	tableSeen, outSeen := make([]float32, len(n.table)), make([]float32, len(n.out))
	step := func(value, seen *float32, slope, rate float32) {
		*seen += slope * slope
		*value -= rate * slope / float32(math.Sqrt(float64(*seen)+1e-6))
	}
	read := make([][]clue, len(examples))
	order := make([]int, len(examples))
	for i, e := range examples {
		read[i], order[i] = clues(e.Title, e.Body), i
	}
	var sum, back [width]float32
	out := make([]float32, len(Names))
	var some []clue
	for round := range rounds {
		rate := float32(start * (1 - float64(round)/float64(rounds)))
		random.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		for _, i := range order {
			// Leave out some words each time, so that no single one decides.
			some = some[:0]
			total := float32(0)
			for _, c := range read[i] {
				if random.Float64() > .3 {
					some = append(some, c)
					total += c.weight
				}
			}
			if len(some) == 0 {
				continue
			}
			n.pass(some, &sum, out)
			back = [width]float32{}
			for t, v := range out {
				slope := v - examples[i].Topics[t]
				row, seen := n.out[t*(width+1):(t+1)*(width+1)], outSeen[t*(width+1):(t+1)*(width+1)]
				for k := range sum {
					back[k] += slope * row[k]
					step(&row[k], &seen[k], slope*sum[k], rate)
				}
				step(&row[width], &seen[width], slope, rate)
			}
			for _, c := range some {
				at := int(c.row) * width
				for k, v := range back {
					step(&n.table[at+k], &tableSeen[at+k], v*c.weight/total, rate)
				}
			}
		}
	}
}

// Best are the topics likelier than least, the likeliest first, at most most.
func Best(chances []float32, least float32, most int) []string {
	var at []int
	for i, v := range chances {
		if v >= least {
			at = append(at, i)
		}
	}
	slices.SortStableFunc(at, func(a, b int) int {
		if chances[a] > chances[b] {
			return -1
		}
		if chances[a] < chances[b] {
			return 1
		}
		return 0
	})
	var out []string
	for _, i := range at[:min(most, len(at))] {
		out = append(out, Names[i])
	}
	return out
}
