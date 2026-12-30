// SPDX-License-Identifier: AGPL-3.0-or-later

// Package topics says what a story is about, from a fixed list of topics. A
// small neural network reads the words of the headline and the opening.
// Everything runs on this server.
package topics

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

//go:embed topics.txt
var list string

// Names are the topics, in the order the net knows them.
var Names = strings.Split(strings.TrimSpace(list), "\n")

// playful are words of video and board games that match reports do not use.
var playful = regexp.MustCompile(`(?i)\b(video ?games?|gaming|gamers?|game awards|gameplay|esports|nintendo|playstation|xbox|sega|atari|arcade|consoles?|zelda|pok[eé]mon|board games?|tabletop|minecraft|fortnite|grand theft auto|indie games?)\b`)

var sports, games = slices.Index(Names, "Sports"), slices.Index(Names, "Games")

const (
	buckets = 1 << 16
	width   = 50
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

// filler are words that say nothing about a topic.
var filler = func() map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq("a about after all also am an and any are as at be been before being but by can could did do does down for from get got had has have he her here him his how i if in into is it its just like ll make many may me more most much my new no not now of off on one only or other our out over re s said say says she should so some such t than that the their them then there these they this those through to too up us use ve very was way we were what when where which while who why will with would you your d m") {
		out[w] = true
	}
	return out
}()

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
			if utf8.RuneCountInString(w) > 30 || filler[w] {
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

// scale lets more words count for more, but not in full.
func scale(total float32) float32 { return float32(math.Sqrt(float64(total))) }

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
			sum[i] /= scale(total)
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

// The net is kept as whole numbers from -127 to 127. Each row, and each topic,
// has its own scale in front, four bytes of a float.

// Pack writes the net in its small form.
func (n *Net) Pack() []byte {
	var out []byte
	pack := func(values []float32, row int) {
		for part := range slices.Chunk(values, row) {
			top := float32(0)
			for _, v := range part {
				top = max(top, float32(math.Abs(float64(v))))
			}
			out = binary.LittleEndian.AppendUint32(out, math.Float32bits(top/127))
			for _, v := range part {
				if top == 0 {
					out = append(out, 0)
					continue
				}
				out = append(out, byte(int8(math.Round(float64(v/top*127)))))
			}
		}
	}
	pack(n.table, width)
	pack(n.out, width+1)
	return out
}

// Unpack reads a net that Pack wrote.
func Unpack(data []byte) (*Net, error) {
	if want := buckets*(4+width) + len(Names)*(4+width+1); len(data) != want {
		return nil, fmt.Errorf("topic net is %d bytes, not %d", len(data), want)
	}
	n := &Net{table: make([]float32, 0, buckets*width), out: make([]float32, 0, len(Names)*(width+1))}
	unpack := func(to *[]float32, rows, row int) error {
		for range rows {
			scale := math.Float32frombits(binary.LittleEndian.Uint32(data))
			if !(scale >= 0 && scale < 1e6) {
				return errors.New("topic net has a wrong scale")
			}
			for _, b := range data[4 : 4+row] {
				*to = append(*to, float32(int8(b))*scale)
			}
			data = data[4+row:]
		}
		return nil
	}
	if err := unpack(&n.table, buckets, width); err != nil {
		return nil, err
	}
	return n, unpack(&n.out, len(Names), width+1)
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
		n.table[i] = float32(random.NormFloat64() * .02)
	}
	for t := range Names {
		n.out[t*(width+1)+width] = -3
	}
	return n
}

// Start gives the words what other people's text says they mean, one row of
// numbers for each. The commonest words come first, and keep a shared row.
func (n *Net) Start(words []string, meanings [][]float32, size float32) {
	taken := map[uint32]bool{}
	for i, w := range words {
		row := crc32.ChecksumIEEE([]byte(w)) % buckets
		if taken[row] || len(meanings[i]) != width {
			continue
		}
		taken[row] = true
		for k, v := range meanings[i] {
			n.table[int(row)*width+k] = v * size
		}
	}
}

// Train learns from the examples, going through them all rounds times.
func (n *Net) Train(examples []Example, rounds int, random *rand.Rand) {
	const start = .05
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
					step(&n.table[at+k], &tableSeen[at+k], v*c.weight/scale(total), rate)
				}
			}
		}
	}
}

// Version names the net that comes with Tidings. Raise it with every new one,
// so that Tidings goes over its stories again.
const Version = 1

// enough is how many words that mean something a story needs. With fewer the
// net would only guess what is common.
const enough = 4

// Judged says which topics a story has, and which of them are sure enough to
// hide it on.
func (n *Net) Judged(title, body string) (likely, sure []string) {
	kept := 0
	for _, part := range []string{title, body[:min(len(body), opening)]} {
		for _, w := range words(part) {
			if !filler[w] {
				kept++
			}
		}
	}
	if kept < enough {
		return nil, nil
	}
	chances := n.Judge(title, body)
	// Reports of a match call it a game, and the net takes that for the other
	// kind. Words that only the other kind has settle it.
	if chances[sports] >= .4 && chances[games] >= .4 {
		if playful.MatchString(title + " " + body[:min(len(body), opening)]) {
			chances[sports] = 0
		} else {
			chances[games] = 0
		}
	}
	return Best(chances, .5, 3), Best(chances, .9, 3)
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
