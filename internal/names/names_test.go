// SPDX-License-Identifier: AGPL-3.0-or-later

package names

import (
	"bytes"
	"compress/gzip"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// common stands in for what a trained net knows about ordinary words.
func common(w string) float64 {
	if slices.Contains(strings.Fields("bear officials police apple health"), w) {
		return .9
	}
	return .1
}

func TestFind(t *testing.T) {
	t.Parallel()
	for _, x := range []struct{ text, want string }{
		{"Prime Minister Takaichi Sanae met Nintendo in Kyoto.", "Prime Minister Takaichi Sanae|Nintendo|Kyoto"},
		{"He joined the Bank of Japan and the University of Tokyo.", "Bank of Japan|University of Tokyo"},
		{"Elon Musk's rockets and Kyoto’s temples", "Elon Musk|Kyoto"},
		{"Apple Tim Cook spoke.", "Tim Cook"},
		{"Officials said Osaka is ready.", "Osaka"},
		{"Bear shot dead in Gunma", "Gunma"},
		{"I'm sure Don't Look Up won't", "Look Up"},
		{"Conan O'Brien and Siobhán O’Neill", "Conan O'Brien|Siobhán O’Neill"},
		{"New York City and New Zealand", "New York City|New Zealand"},
		{"New rules for Sega", "Sega"},
		{"The Japanese and Chinese AI-powered tools", ""},
		{"Maruyama Ōkyo paints; AT&T calls.", "Maruyama Ōkyo|AT&T"},
		{"see Alpha Beta Gamma Delta Epsilon Zeta Eta Theta", ""},
		{"buy IR LEDs, PCBs or GPUs from Texas Instruments and Mars", "Texas Instruments|Mars"},
		{"", ""},
	} {
		var got []string
		for _, m := range Find(x.text, common) {
			got = append(got, m.Name)
		}
		if strings.Join(got, "|") != x.want {
			t.Errorf("%q: %q, want %q", x.text, got, x.want)
		}
	}
}

// Whatever a publisher sends, offsets stay inside the text, in order, on
// whole characters.
func TestFindProperties(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(4, 4))
	parts := []string{"New", "York", "of", "de", "&", "'s", "’s", ".", "“", "É", "日本", "Tokyo", "I'm", "\x00", "\xff", " ", " ", " ", "-", "A", "o", "O'B", "é", "1", "The", "\u202e", "\xf0\x9f"}
	for range 3000 {
		var b strings.Builder
		for range random.IntN(30) {
			b.WriteString(parts[random.IntN(len(parts))])
		}
		checkMentions(t, b.String())
	}
}

func checkMentions(t *testing.T, text string) {
	t.Helper()
	last := 0
	for _, m := range Find(text, common) {
		if m.Start < last || m.End <= m.Start || m.End > len(text) || m.nameEnd() <= m.Start || m.nameEnd() > m.End || m.Name == "" {
			t.Fatalf("%q gave %+v", text, m)
		}
		if utf8.ValidString(text) && !utf8.ValidString(text[m.Start:m.End]) {
			t.Fatalf("%q was cut inside a character", text)
		}
		if len(m.words) > longestName || len(m.left) > around || len(m.right) > around {
			t.Fatalf("%q gave too many words: %+v", text, m)
		}
		last = m.End
	}
}

func FuzzFind(f *testing.F) {
	f.Add("Prime Minister Takaichi Sanae’s visit to New York")
	f.Fuzz(checkMentions)
}

func TestStoryText(t *testing.T) {
	t.Parallel()
	if got := StoryText("Sega Announces Another Sonic Game", "Body"); got != "Body" {
		t.Errorf("a headline in capitals was read: %q", got)
	}
	if got := StoryText("Sega announces another game", "Body"); got != "Sega announces another game . Body" {
		t.Errorf("got %q", got)
	}
	if got := StoryText("", strings.Repeat("é", longestStory)); len(got) > longestStory+3 || !utf8.ValidString(got) {
		t.Errorf("a long story became %d bytes", len(got))
	}
}

// lesson is a small world with clear clues.
func lesson(random *rand.Rand, n int) []Marked {
	worlds := []struct {
		names         []string
		before, after string
		kind          Kind
	}{
		{[]string{"Mori", "Sato", "Alvarez", "Novak"}, "yesterday ", " said that it was fine", Person},
		{[]string{"Osaka", "Nara", "Lima", "Brno"}, "they live in ", " near the river", Place},
		{[]string{"Zentrix", "Kobold", "Harmon", "Vexel"}, "shares of ", " fell again today", Organization},
		{[]string{"Continue"}, "please press ", " to go on", None},
	}
	var out []Marked
	for range n {
		w := worlds[random.IntN(len(worlds))]
		name := w.names[random.IntN(len(w.names))]
		m := Marked{Text: w.before + name + w.after}
		if w.kind != None {
			m.Names = []Mark{{len(w.before), len(w.before) + len(name), w.kind, 1}}
		}
		out = append(out, m)
	}
	return out
}

func taught() *Net {
	random := rand.New(rand.NewPCG(1, 1))
	marked := lesson(random, 1500)
	net := New(Count(marked), random)
	net.Train(net.Examples(marked), 3, random)
	return net
}

// The net learns the clues, not only the names, so it can judge new ones.
func TestTrainingLearnsFromTheWordsAround(t *testing.T) {
	t.Parallel()
	net := taught()
	for text, want := range map[string]Kind{"yesterday Quillby said that it was fine": Person, "they live in Quillby near the river": Place, "shares of Quillby fell again today": Organization} {
		m := Find(text, net.Commonness)
		if len(m) != 1 {
			t.Fatalf("%q: %+v", text, m)
		}
		if kind, chance := net.Judge(m[0]).Best(); kind != want || chance < .5 {
			t.Errorf("%q is kind %d at %.2f, want %d", text, kind, chance, want)
		}
	}
	if c := net.Judge(Find("please press Continue to go on", net.Commonness)[0]); c[None] < .5 {
		t.Errorf("a button is a name: %v", c)
	}
	if exact, name, n := net.Check(net.Examples(lesson(rand.New(rand.NewPCG(9, 9)), 200))); exact < .95 || name < .95 || n != 200 {
		t.Errorf("%.2f and %.2f of %d", exact, name, n)
	}
}

// The same data and seed give the same file, and reading it back judges as
// before.
func TestNetFileRoundTrip(t *testing.T) {
	t.Parallel()
	var a, b bytes.Buffer
	net := taught()
	if net.Write(&a) != nil || taught().Write(&b) != nil || !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("training twice made different nets")
	}
	back, err := Read(bytes.NewReader(a.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.common, net.common) {
		t.Error("the words changed")
	}
	m := Find("they live in Quillby near the river", net.Commonness)[0]
	was, is := net.Judge(m), back.Judge(m)
	for k := range was {
		if math.Abs(float64(was[k]-is[k])) > .02 {
			t.Errorf("kind %d went from %.3f to %.3f", k, was[k], is[k])
		}
	}
}

func TestReadRefusesDamagedFiles(t *testing.T) {
	t.Parallel()
	pack := func(parts ...[]byte) []byte {
		var out bytes.Buffer
		z := gzip.NewWriter(&out)
		_, _ = z.Write(slices.Concat(parts...))
		_ = z.Close()
		return out.Bytes()
	}
	whole := append([]byte(magic), make([]byte, width*4+buckets*width+hidden*(width+1)*4+int(kinds)*(hidden+1)*4)...)
	for name, b := range map[string][]byte{
		"empty": nil, "not gzip": []byte("hello"), "wrong kind": pack([]byte("tidings names 9\nxxxx")), "short": pack(whole[:200]),
		"no count": pack(whole), "too long": pack(whole, []byte{0, 0, 0, 0, 1}), "cut short": pack(whole, []byte{0, 0, 0, 0})[:60], "too many words": pack(whole, []byte{255, 255, 255, 255}), "missing words": pack(whole, []byte{3, 0, 0, 0, 1, 4, 'a'}),
	} {
		if _, err := Read(bytes.NewReader(b)); err == nil {
			t.Errorf("%s was read", name)
		}
	}
	if _, err := Read(bytes.NewReader(pack(whole, []byte{1, 0, 0, 0, 200, 1, 'a'}))); err != nil {
		t.Errorf("a whole file was refused: %v", err)
	}
}

func TestTogether(t *testing.T) {
	t.Parallel()
	person, unsure := Chances{.05, .8, .05, .05, .05}, Chances{.3, .2, .2, .15, .15}
	got := Together([]Chances{person, unsure, person})
	if kind, chance := got.Best(); kind != Person || chance < .6 {
		t.Errorf("%v", got)
	}
	total := float32(0)
	for _, v := range got {
		total += v
	}
	if math.Abs(float64(total-1)) > 1e-4 {
		t.Errorf("chances add to %v", total)
	}
	if got := Together([]Chances{{1, 0, 0, 0, 0}, {0, 1, 0, 0, 0}}); math.IsNaN(float64(got[None])) {
		t.Error("certain and opposite views broke it")
	}
}

func TestSettle(t *testing.T) {
	t.Parallel()
	text := "the Immigration and Customs Enforcement office"
	mark := func(name string, sure float32) []Mark {
		at := strings.Index(text, name)
		return []Mark{{at, at + len(name), Organization, sure}}
	}
	m := Find(text, common)
	if len(m) != 2 || m[1].Name != "Customs Enforcement" {
		t.Fatal(m)
	}
	for _, x := range []struct {
		marks []Mark
		at    int
		kind  Kind
		ok    bool
	}{
		{nil, 0, None, true}, {mark("Customs Enforcement", .9), 1, Organization, true}, {mark("Customs Enforcement", .4), 1, None, false},
		{mark("Immigration and Customs", .9), 0, None, true}, {mark("Customs", .9), 1, None, false},
	} {
		if kind, _, ok := settle(m[x.at], x.marks); kind != x.kind || ok != x.ok {
			t.Errorf("%s with %v: %v %v", m[x.at].Name, x.marks, kind, ok)
		}
	}
}

// The net that ships knows some everyday names. Its real test is a set of
// hand-checked names from stories, which is not public.
func TestDefaultNet(t *testing.T) {
	t.Parallel()
	net, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]Kind{
		"The company said on Monday that Nintendo will open a new studio next year.": Organization,
		"Heavy rain is expected in Osaka and nearby towns on Tuesday.":               Place,
		"The film was directed by Hiroshi Tanaka, who said he was pleased.":          Person,
	} {
		all := Find(text, net.Commonness)
		c := net.Judge(all[len(all)-1])
		if kind, chance := c.Best(); kind != want || chance < .75 || c[None] > .6 {
			t.Errorf("%q: %q is kind %d at %.2f, not a name %.2f", text, all[len(all)-1].Name, kind, chance, c[None])
		}
	}
}

func BenchmarkStory(b *testing.B) {
	net, err := Default()
	if err != nil {
		b.Fatal(err)
	}
	text := strings.Repeat("Prime Minister Takaichi Sanae met executives from Nintendo in Kyoto on Tuesday to discuss tariffs. ", 20)
	for b.Loop() {
		for _, m := range Find(text, net.Commonness) {
			net.Judge(m)
		}
	}
}
