// SPDX-License-Identifier: AGPL-3.0-or-later

package topics

import (
	"encoding/base64"
	"fmt"
	"hash/crc32"
	"math"
	"strings"
	"sync"
)

// SenseSize is how many numbers a sense has.
const SenseSize = width

// Sense is what a story is about as a point: stories about like things lie in
// like directions, even when they share no words. Its length is 1, or 0 for a
// story that says nothing. The numbers mean nothing outside the net they came
// from.
type Sense [SenseSize]float32

// Sense is where the net places a story, before it judges any topic.
func (n *Net) Sense(title, body string) Sense {
	var sum [width]float32
	n.pass(clues(title, body), &sum, nil)
	return Sense(sum).unit()
}

func (s Sense) unit() Sense {
	total := 0.0
	for _, v := range s {
		total += float64(v) * float64(v)
	}
	if total == 0 {
		return Sense{}
	}
	scale := float32(1 / math.Sqrt(total))
	for i := range s {
		s[i] *= scale
	}
	return s
}

// Middle is the middle of several senses. It is shorter the less they agree.
func Middle(all []Sense) Sense {
	var out Sense
	for _, s := range all {
		for i, v := range s {
			out[i] += v / float32(len(all))
		}
	}
	return out
}

// Toward is how alike two senses are once the common middle is taken away,
// from -1 to 1.
func (s Sense) Toward(other, middle Sense) float64 {
	var dot, a, b float64
	for i := range s {
		x, y := float64(s[i]-middle[i]), float64(other[i]-middle[i])
		dot += x * y
		a += x * x
		b += y * y
	}
	if a == 0 || b == 0 {
		return 0
	}
	return dot / math.Sqrt(a*b)
}

// edition names the net that comes with this Tidings, so that senses kept from
// an older one are not compared with its own.
var edition = sync.OnceValue(func() string { return fmt.Sprintf("%08x", crc32.ChecksumIEEE(trained)) })

// String writes a sense in small form, one byte a number, after its net's
// edition.
func (s Sense) String() string {
	most := float32(0)
	for _, v := range s {
		most = max(most, float32(math.Abs(float64(v))))
	}
	if most == 0 {
		return ""
	}
	raw := make([]byte, SenseSize)
	for i, v := range s {
		raw[i] = byte(int8(math.Round(float64(v / most * 127))))
	}
	return edition() + ":" + base64.RawStdEncoding.EncodeToString(raw)
}

// ParseSense reads what String wrote. It says no to a sense from another net
// and to anything else it cannot read.
func ParseSense(text string) (Sense, bool) {
	from, data, ok := strings.Cut(text, ":")
	if !ok || from != edition() {
		return Sense{}, false
	}
	raw, err := base64.RawStdEncoding.DecodeString(data)
	if err != nil || len(raw) != SenseSize {
		return Sense{}, false
	}
	var s Sense
	for i, b := range raw {
		s[i] = float32(int8(b))
	}
	s = s.unit()
	return s, s != Sense{}
}
