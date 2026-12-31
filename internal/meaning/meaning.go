// SPDX-License-Identifier: AGPL-3.0-or-later

// Package meaning places stories and short phrases by what they are about, so
// that a phrase lies near the stories on it even when they share no words. A
// small net does it, on this server.
package meaning

import (
	_ "embed"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/airencracken/comfylib/smallnet"
)

// Header starts a net file.
const Header = "tidings meaning net 1\n"

const (
	// Size is how many numbers a sense has.
	Size = 128
	// opening is how much of a story's text the net reads, in bytes.
	opening = 700
	// headline is how much more a headline's words count.
	headline = 3
	maxRows  = 1 << 20
	maxWord  = 30
)

// kinds are the parts of the table: words, pairs of words, and pieces of
// longer words.
const kinds = 3

// Net is a table with a row for every word, pair and piece. Many share one. A
// net can do without one kind; the one that comes with Tidings has no pairs.
type Net struct {
	rows   [kinds]uint32
	table  smallnet.Table
	middle []float32
}

// Read reads a net file. The net keeps using data, which must not change.
func Read(data []byte) (*Net, error) {
	n := &Net{}
	r := smallnet.NewReader(data, Header)
	total := 0
	for i := range n.rows {
		n.rows[i] = r.Uint32()
		if n.rows[i] > maxRows {
			return nil, errors.Join(errors.New("read the meaning net: wrong size"), r.Err())
		}
		total += int(n.rows[i])
	}
	n.middle = r.Floats(Size)
	n.table = r.Table(total, Size)
	if err := r.Finish(); err != nil {
		return nil, fmt.Errorf("read the meaning net: %w", err)
	}
	return n, nil
}

//go:embed net.bin
var trained []byte

// Default is the net that comes with Tidings, loaded on first use.
var Default = sync.OnceValues(func() (*Net, error) { return Read(trained) })

// Sense is what a text is about, as a direction. The zero value is for a text
// that says nothing the net can read, and is near nothing.
type Sense struct {
	at [Size]int8
	// size is the length of at.
	size float32
}

// Known says whether the net could read anything.
func (s Sense) Known() bool { return s.size > 0 }

// Near is how close two texts are in meaning, from -1 to 1. Texts picked at
// random are at about 0.
func (s Sense) Near(other Sense) float64 {
	if s.size == 0 || other.size == 0 {
		return 0
	}
	dot := int32(0)
	for i, v := range s.at {
		dot += int32(v) * int32(other.at[i])
	}
	return float64(dot) / (float64(s.size) * float64(other.size))
}

// Sense places a story, or a phrase given as a title alone.
func (n *Net) Sense(title, body string) Sense {
	var sum, row [Size]float32
	total := float32(0)
	add := func(kind int, clue string, weight float32) {
		if n.rows[kind] == 0 {
			return
		}
		// A clue has the same row on every machine: the net was trained so.
		at := int(crc32.ChecksumIEEE([]byte(clue)) & (1<<30 - 1) % n.rows[kind])
		for _, before := range n.rows[:kind] {
			at += int(before)
		}
		n.table.Row(at, row[:])
		for i, v := range row {
			sum[i] += v * weight
		}
		total += weight
	}
	if len(body) > opening {
		body = strings.ToValidUTF8(body[:opening], "")
	}
	clues(title, headline, add)
	clues(body, 1, add)
	if total == 0 {
		return Sense{}
	}
	most := float32(0)
	root := float32(math.Sqrt(float64(total)))
	for i := range sum {
		sum[i] = sum[i]/root - n.middle[i]
		most = max(most, float32(math.Abs(float64(sum[i]))))
	}
	if most == 0 {
		return Sense{}
	}
	var s Sense
	size := 0.0
	for i, v := range sum {
		s.at[i] = int8(math.Round(float64(v / most * math.MaxInt8)))
		size += float64(s.at[i]) * float64(s.at[i])
	}
	s.size = float32(math.Sqrt(size))
	return s
}

const (
	word = iota
	pair
	piece
)

// clues calls add for each word that says something, each pair of them side by
// side, and the pieces of longer words, which together count as one.
func clues(text string, weight float32, add func(kind int, clue string, weight float32)) {
	before := ""
	for w := range strings.FieldsFuncSeq(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '+' && r != '#'
	}) {
		if filler[w] || utf8.RuneCountInString(w) > maxWord {
			before = ""
			continue
		}
		add(word, w, weight)
		if before != "" {
			add(pair, before+" "+w, weight)
		}
		before = w
		if r := []rune("<" + w + ">"); len(r) > 6 {
			n := len(r) - 4
			for i := range n {
				add(piece, string(r[i:i+5]), weight/float32(n))
			}
		}
	}
}

// filler are words that say nothing about a subject. The net was trained
// without them, so changing the list needs a new net.
var filler = func() map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(`a about after all also am an and any are as at be been before being but by can could
did do does down for from get got had has have he her here him his how i if in into is it its just like ll make many may
me more most much my no not now of off on one only or other our out over re s said say says she should so some such t than
that the their them then there these they this those through to too up us use ve very was way we were what when where which
while who why will with would you your d m`) {
		out[w] = true
	}
	return out
}()
