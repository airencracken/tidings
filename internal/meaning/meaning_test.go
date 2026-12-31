// SPDX-License-Identifier: AGPL-3.0-or-later

package meaning

import (
	"bytes"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/quick"
	"unicode/utf8"

	"github.com/airencracken/comfylib/smallnet"
)

func trainedNet(t testing.TB) *Net {
	t.Helper()
	n, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A phrase is near stories on it that share none of its words, and not near
// others.
func TestPhrasesAreNearTheirStories(t *testing.T) {
	t.Parallel()
	n := trainedNet(t)
	phrase := n.Sense("bread baking", "")
	on := n.Sense("The baker’s guide to sourdough", "Flour, yeast and salt make a dough. Let the loaves rise until golden.")
	off := n.Sense("City council raises parking fees", "Residents spoke for two hours.")
	if a, b := phrase.Near(on), phrase.Near(off); a < 0.4 || b > 0.1 {
		t.Errorf("on the subject %.2f, off it %.2f", a, b)
	}
}

// These are what the program the net was trained and tested with gives. If they
// change, the cutoffs that were measured with it no longer hold.
func TestSensesMatchTheTrainedNet(t *testing.T) {
	t.Parallel()
	n := trainedNet(t)
	for _, c := range []struct {
		phrase, title, body string
		want                float64
	}{
		{"rust programming", "A faster compiler for a small language", "The new release borrows ideas from Rust and checks memory at build time.", 0.444},
		{"bread baking", "Why your sourdough is flat", "A warm kitchen, more water and a longer rise help the dough.", 0.317},
		{"renewable energy", "Offshore wind farm opens early", "Its turbines will power 400,000 homes. C++ and naïve façade words are read too.", 0.376},
		{"jazz", "City council votes on parking fees", "Residents spoke for two hours.", -0.015},
	} {
		if got := n.Sense(c.phrase, "").Near(n.Sense(c.title, c.body)); math.Abs(got-c.want) > 0.01 {
			t.Errorf("%q and %q: %.3f, want %.3f", c.phrase, c.title, got, c.want)
		}
	}
}

func TestNearIsAMeasure(t *testing.T) {
	t.Parallel()
	n := trainedNet(t)
	if err := quick.Check(func(a, b, c string) bool {
		x, y := n.Sense(a, b), n.Sense(c, a)
		return x.Near(y) == y.Near(x) && math.Abs(x.Near(y)) <= 1.0001 && x == n.Sense(a, b) && (!x.Known() || math.Abs(x.Near(x)-1) < 1e-4)
	}, &quick.Config{MaxCount: 300}); err != nil {
		t.Error(err)
	}
	for _, empty := range []string{"", "the of and", "... !?", strings.Repeat("x", maxWord+1)} {
		if s := n.Sense(empty, ""); s.Known() || s.Near(n.Sense("astronomy", "")) != 0 {
			t.Errorf("%q says something", empty)
		}
	}
}

func TestOnlyTheOpeningIsRead(t *testing.T) {
	t.Parallel()
	n := trainedNet(t)
	body := strings.Repeat("harbor ", opening/7)
	if n.Sense("News", body) != n.Sense("News", body+strings.Repeat(" volcano", 100)) {
		t.Error("read past the opening")
	}
	// The cut can fall inside a letter.
	if got := n.Sense("", strings.Repeat("é", opening)); got.Known() {
		t.Error("a cut letter became a word")
	}
}

func smallNet(rows [kinds]uint32) []byte {
	out := []byte(Header)
	total := 0
	for _, n := range rows {
		out = append(out, byte(n), byte(n>>8), byte(n>>16), byte(n>>24))
		total += int(n)
	}
	out = append(out, make([]byte, 4*Size)...)
	one := make([]float32, total*Size)
	for i := range one {
		one[i] = float32(i%7) - 3
	}
	return smallnet.AppendTable(out, one, Size)
}

func TestDamagedFilesAreRefused(t *testing.T) {
	t.Parallel()
	good := smallNet([kinds]uint32{3, 2, 4})
	n, err := Read(good)
	if err != nil {
		t.Fatal(err)
	}
	if !n.Sense("a story about boats", "Boats sail.").Known() {
		t.Error("a small net reads nothing")
	}
	if _, err := Read(smallNet([kinds]uint32{3, 0, 4})); err != nil {
		t.Error("a net can do without pairs", err)
	}
	for name, data := range map[string][]byte{
		"empty": nil, "header alone": []byte(Header), "another header": bytes.Replace(good, []byte("net 1"), []byte("net 2"), 1),
		"cut": good[:len(good)-1], "longer": append(bytes.Clone(good), 0),
		"huge": bytes.Replace(good, []byte{3, 0, 0, 0}, []byte{0xff, 0xff, 0xff, 0xff}, 1),
	} {
		if _, err := Read(data); err == nil {
			t.Errorf("read a file that is %s", name)
		}
	}
	for range 300 {
		bad := bytes.Clone(good[:rand.IntN(len(good))])
		if _, err := Read(bad); err == nil {
			t.Fatal("read part of a file")
		}
	}
}

func FuzzSense(f *testing.F) {
	f.Add("A title", "and a body with C++ and naïve words")
	f.Add("\xff\xfe", "\x00")
	f.Fuzz(func(t *testing.T, title, body string) {
		s := trainedNet(t).Sense(title, body)
		if near := s.Near(s); s.Known() && math.Abs(near-1) > 1e-4 || math.IsNaN(near) {
			t.Errorf("%v", near)
		}
		_ = utf8.ValidString(title)
	})
}

func BenchmarkSense(b *testing.B) {
	n := trainedNet(b)
	body := strings.Repeat("The observatory saw a comet pass the harbor lights. ", 14)
	b.ReportAllocs()
	for b.Loop() {
		n.Sense("A comet over the harbor", body)
	}
}
