// SPDX-License-Identifier: AGPL-3.0-or-later

package names

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	buckets = 1 << 16
	width   = 32
	hidden  = 48
)

// Net judges mentions. Each clue about a mention picks a row of numbers from
// a table; their sum goes through two small layers and comes out as how
// likely each kind is.
type Net struct {
	table  []float32 // buckets rows of width
	first  []float32 // hidden rows of width+1, the last for a constant
	second []float32 // kinds rows of hidden+1
	common map[string]uint8
}

// Commonness is how often a word is written in lower case, from 0 to 1. A
// word never seen is probably a name.
func (n *Net) Commonness(word string) float64 {
	if c, ok := n.common[word]; ok {
		return float64(c) / 10
	}
	return .3
}

func bucket(clue string) uint32 { return crc32.ChecksumIEEE([]byte(clue)) % buckets }

// shape shows a word's pattern of capitals and digits: Xx, X or X-0.
func shape(w string) string {
	var out []rune
	for _, r := range w {
		switch {
		case unicode.IsUpper(r):
			r = 'X'
		case unicode.IsLetter(r):
			r = 'x'
		case unicode.IsNumber(r):
			r = '0'
		}
		if len(out) == 0 || out[len(out)-1] != r {
			out = append(out, r)
		}
	}
	return string(out[:min(len(out), 6)])
}

func at(words []string, i int) string {
	if i < 0 {
		i += len(words)
	}
	if i < 0 || i >= len(words) {
		return "~"
	}
	return strings.ToLower(bare(words[i]))
}

// clues are what the net sees of a mention: which words it is, and
// everything else. Training hides the first part at times, so the net also
// learns to judge names it has never seen.
func (n *Net) clues(m Mention) (which, rest []uint32) {
	add := func(list *[]uint32, clue string) { *list = append(*list, bucket(clue)) }
	var low []string
	upper := true
	for _, w := range m.words {
		low = append(low, strings.ToLower(bare(w)))
		upper = upper && strings.ToUpper(bare(w)) == bare(w)
	}
	first, last := low[0], low[len(low)-1]
	add(&which, "n="+strings.Join(low, " "))
	for _, w := range low {
		add(&which, "w="+w)
	}
	add(&rest, "f="+first)
	add(&rest, "z="+last)
	add(&rest, "len"+strconv.Itoa(min(len(low), 4)))
	add(&rest, "sh="+shape(bare(m.words[len(m.words)-1])))
	add(&rest, "sf="+shape(bare(m.words[0])))
	add(&rest, "s"+strconv.FormatBool(m.sentenceStart))
	add(&rest, "poss"+strconv.FormatBool(possessive(m.words[len(m.words)-1])))
	add(&rest, "up"+strconv.FormatBool(upper))
	for i, w := range []string{last, first} {
		r := []rune(w)
		side := strconv.Itoa(i)
		for _, k := range []int{2, 3, 4} {
			add(&rest, "e"+side+string(r[max(0, len(r)-k):]))
		}
		add(&rest, "b"+side+string(r[:min(len(r), 3)]))
		add(&rest, "c"+side+strconv.Itoa(int(10*n.Commonness(w))))
	}
	add(&rest, "cl"+strconv.Itoa(min(len([]rune(last)), 9)))
	l1, l2, r1, r2 := at(m.left, -1), at(m.left, -2), at(m.right, 0), at(m.right, 1)
	for _, clue := range []string{"p1=" + l1, "p2=" + l2 + " " + l1, "q2=" + l2, "n1=" + r1, "n2=" + r1 + " " + r2, "m2=" + r2, "b=" + l1 + "_" + r1} {
		add(&rest, clue)
	}
	for _, w := range m.left {
		add(&rest, "l="+strings.ToLower(bare(w)))
	}
	for _, w := range m.right {
		add(&rest, "r="+strings.ToLower(bare(w)))
	}
	return which, rest
}

// pass runs the net on the clues, filling the layers for training.
func (n *Net) pass(clues []uint32, sum *[width]float32, mid *[hidden]float32, out *[kinds]float32) {
	*sum = [width]float32{}
	for _, c := range clues {
		row := n.table[int(c)*width : int(c)*width+width]
		for i, v := range row {
			sum[i] += v
		}
	}
	for j := range hidden {
		row := n.first[j*(width+1) : (j+1)*(width+1)]
		v := row[width]
		for i, s := range sum {
			if s > 0 {
				v += row[i] * s
			}
		}
		mid[j] = max(0, v)
	}
	top := float32(math.Inf(-1))
	for k := range kinds {
		row := n.second[int(k)*(hidden+1) : (int(k)+1)*(hidden+1)]
		v := row[hidden]
		for j, m := range mid {
			v += row[j] * m
		}
		out[k] = v
		top = max(top, v)
	}
	total := float32(0)
	for k := range out {
		out[k] = float32(math.Exp(float64(out[k] - top)))
		total += out[k]
	}
	for k := range out {
		out[k] /= total
	}
}

// Chances is how likely each kind is, by Kind.
type Chances [kinds]float32

// Judge weighs up one mention.
func (n *Net) Judge(m Mention) Chances {
	which, rest := n.clues(m)
	var sum [width]float32
	var mid [hidden]float32
	var out [kinds]float32
	n.pass(append(which, rest...), &sum, &mid, &out)
	return Chances(out)
}

// Together combines what several mentions of one name suggest.
func Together(all []Chances) Chances {
	var logs [kinds]float64
	for _, c := range all {
		for k, v := range c {
			logs[k] += math.Log(float64(max(v, 1e-6))) / float64(len(all))
		}
	}
	top := slices.Max(logs[:])
	var out Chances
	total := 0.0
	for _, v := range logs {
		total += math.Exp(v - top)
	}
	for k, v := range logs {
		out[k] = float32(math.Exp(v-top) / total)
	}
	return out
}

// Best is the likeliest kind of a real name, and how likely it is among the
// four, whether or not the words are a name.
func (c Chances) Best() (Kind, float32) {
	best := slices.MaxFunc([]Kind{Person, Organization, Place, Thing}, func(a, b Kind) int { return cmp.Compare(c[a], c[b]) })
	return best, c[best] / max(1e-6, 1-c[None])
}

const magic = "tidings names 1\n"

// Write saves the net. The table keeps one byte a number and a scale for each
// column, which costs next to no accuracy.
func (n *Net) Write(w io.Writer) error {
	z, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	b.WriteString(magic)
	scale := make([]float32, width)
	for i, v := range n.table {
		scale[i%width] = max(scale[i%width], float32(math.Abs(float64(v)))/127)
	}
	small := make([]int8, len(n.table))
	for i, v := range n.table {
		if s := scale[i%width]; s > 0 {
			small[i] = int8(math.Round(float64(v / s)))
		}
	}
	for _, part := range []any{scale, small, n.first, n.second, uint32(len(n.common))} {
		if err := binary.Write(&b, binary.LittleEndian, part); err != nil {
			return err
		}
	}
	words := make([]string, 0, len(n.common))
	for word := range n.common {
		words = append(words, word)
	}
	slices.Sort(words)
	for _, word := range words {
		b.WriteByte(n.common[word])
		b.WriteByte(byte(len(word)))
		b.WriteString(word)
	}
	if _, err := z.Write(b.Bytes()); err != nil {
		return err
	}
	return z.Close()
}

const mostWords = 1 << 18

// Read loads a net that Write saved.
func Read(r io.Reader) (*Net, error) {
	z, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("read names net: %w", err)
	}
	head := make([]byte, len(magic))
	if _, err := io.ReadFull(z, head); err != nil || string(head) != magic {
		return nil, errors.New("read names net: not a names net this version knows")
	}
	n := newNet()
	scale, small := make([]float32, width), make([]int8, len(n.table))
	var count uint32
	for _, part := range []any{scale, small, n.first, n.second, &count} {
		if err := binary.Read(z, binary.LittleEndian, part); err != nil {
			return nil, fmt.Errorf("read names net: %w", err)
		}
	}
	for i, v := range small {
		n.table[i] = float32(v) * scale[i%width]
	}
	if count > mostWords {
		return nil, errors.New("read names net: too many words")
	}
	var size [2]byte
	for range count {
		if _, err := io.ReadFull(z, size[:]); err != nil {
			return nil, fmt.Errorf("read names net: %w", err)
		}
		word := make([]byte, size[1])
		if _, err := io.ReadFull(z, word); err != nil {
			return nil, fmt.Errorf("read names net: %w", err)
		}
		n.common[string(word)] = min(size[0], 10)
	}
	return n, nil
}

func newNet() *Net {
	return &Net{table: make([]float32, buckets*width), first: make([]float32, hidden*(width+1)), second: make([]float32, int(kinds)*(hidden+1)), common: map[string]uint8{}}
}
