// SPDX-License-Identifier: AGPL-3.0-or-later

package topics

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNamesAreCleanAndDistinct(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, n := range Names {
		if n == "" || strings.TrimSpace(n) != n || seen[strings.ToLower(n)] || len(n) > 40 {
			t.Errorf("%q", n)
		}
		seen[strings.ToLower(n)] = true
	}
	if len(Names) != 49 {
		t.Errorf("%d topics, but the net knows 49", len(Names))
	}
}

// The net that ships knows plain cases, and is quiet when it has little to go on.
func TestDefaultNet(t *testing.T) {
	t.Parallel()
	net, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ title, body, want string }{
		{"Late goal sends Arsenal into the cup final", "The striker scored in stoppage time as the league leaders beat their rivals at home.", "Sports"},
		{"Linux 7.5 kernel merges new filesystem driver", "The open-source driver landed in the kernel tree with fixes for Btrfs and ext4.", "Linux & Open Source"},
		{"Ransomware gang exploits zero-day in VPN appliances", "Attackers used the vulnerability to steal credentials before a patch was released.", "Security"},
		{"NASA probe reaches asteroid", "The spacecraft entered orbit and will study the asteroid before returning to Earth.", "Space"},
		{"A better sourdough recipe", "Mix the flour, salt and butter, then bake the bread in a hot oven.", "Food & Drink"},
	} {
		likely, sure := net.Judged(x.title, x.body)
		if len(likely) == 0 || likely[0] != x.want {
			t.Errorf("%q: %q", x.title, likely)
		}
		if len(likely) > 3 || len(sure) > len(likely) {
			t.Errorf("%q: %q %q", x.title, likely, sure)
		}
	}
	for _, x := range [][2]string{{"", ""}, {"Untitled story", ""}, {"This is what it is", "and that was the way they were"}, {"Football", "league match"}} {
		if likely, sure := net.Judged(x[0], x[1]); likely != nil || sure != nil {
			t.Errorf("%q: guessed %q %q from almost nothing", x, likely, sure)
		}
	}
}

// A match is a game, but not one of the Games.
func TestSportsAreNotGames(t *testing.T) {
	t.Parallel()
	net, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	title, body := "Purdy sparks 49ers over Giants as Bears streak at seven", "The quarterback threw for three touchdowns in the game on Sunday, and the players won their seventh game in a row this season."
	if raw := net.Judge(title, body); raw[games] < .5 {
		t.Fatalf("no longer a hard case: %v", raw[games])
	}
	if likely, sure := net.Judged(title, body); !slices.Contains(likely, "Sports") || slices.Contains(likely, "Games") || slices.Contains(sure, "Games") {
		t.Errorf("%q %q", likely, sure)
	}
	if likely, _ := net.Judged("New Zelda game announced for the Switch", "Nintendo showed the video game, which players can order for the console this spring."); !slices.Contains(likely, "Games") || slices.Contains(likely, "Sports") {
		t.Errorf("%q", likely)
	}
}

func TestHostileText(t *testing.T) {
	t.Parallel()
	net, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	random := rand.New(rand.NewPCG(3, 4))
	odd := []string{"\xff\xfe", "\x00", "é", "日本", strings.Repeat("a", 5000), "\u202e", " ", "goal", "C++", "'; DROP TABLE"}
	for range 300 {
		var b strings.Builder
		for range random.IntN(400) {
			b.WriteString(odd[random.IntN(len(odd))])
			if random.IntN(2) == 0 {
				b.WriteByte(' ')
			}
		}
		text := b.String()
		cut := random.IntN(len(text) + 1)
		for _, v := range net.Judge(text[:cut], text[cut:]) {
			if !(v >= 0 && v <= 1) {
				t.Fatalf("chance %v", v)
			}
		}
		likely, _ := net.Judged(text[:cut], text[cut:])
		for _, l := range likely {
			if !utf8.ValidString(l) || !slices.Contains(Names, l) {
				t.Fatalf("%q", l)
			}
		}
	}
	// Only the opening is read.
	long := strings.Repeat("league match goal ", 200)
	if a, b := net.Judge("cup", long), net.Judge("cup", long+strings.Repeat(" recipe flour oven", 500)); !slices.Equal(a, b) {
		t.Error("text past the opening counts")
	}
}

func TestPackKeepsTheNet(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 1))
	net := New(random)
	net.table[7*width] = 5 // rows of very different sizes
	clear(net.table[9*width : 10*width])
	data := net.Pack()
	back, err := Unpack(data)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range net.table {
		top := float32(0)
		for _, x := range net.table[i/width*width : i/width*width+width] {
			top = max(top, float32(math.Abs(float64(x))))
		}
		if d := math.Abs(float64(v - back.table[i])); d > float64(top)/250 {
			t.Fatalf("value %d is off by %v", i, d)
		}
	}
	for name, bad := range map[string][]byte{"empty": nil, "short": data[:len(data)-1], "long": append(slices.Clone(data), 0)} {
		if _, err := Unpack(bad); err == nil {
			t.Errorf("%s net was read", name)
		}
	}
	for _, scale := range []float64{math.NaN(), math.Inf(1), -1, 1e9} {
		for _, at := range []int{0, buckets * (4 + width)} {
			bad := slices.Clone(data)
			binary.LittleEndian.PutUint32(bad[at:], math.Float32bits(float32(scale)))
			if _, err := Unpack(bad); err == nil {
				t.Errorf("scale %v at %d was read", scale, at)
			}
		}
	}
}

func TestTrainLearns(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	example := func(text, topic string) Example {
		e := Example{Title: text, Topics: make([]float32, len(Names))}
		if at := slices.Index(Names, topic); at >= 0 {
			e.Topics[at] = 1
		}
		return e
	}
	var all []Example
	for range 40 {
		all = append(all, example("violin concerto orchestra", "Music"), example("glacier ozone emissions", "Climate & Environment"), example("nothing whatever special", ""))
	}
	net := New(random)
	net.Start([]string{"cello", "short", "violin"}, [][]float32{slices.Repeat([]float32{1}, width), {1}, slices.Repeat([]float32{-1}, width)}, .5)
	if at := int(clues("cello", "")[0].row) * width; net.table[at] != .5 {
		t.Error("a known word did not start with its meaning")
	}
	net.Train(all, 10, random)
	for text, want := range map[string]string{"violin concerto": "Music", "ozone emissions": "Climate & Environment"} {
		if got := Best(net.Judge(text, ""), .5, 3); !slices.Equal(got, []string{want}) {
			t.Errorf("%s: %q", text, got)
		}
	}
	if got := Best(net.Judge("nothing special", ""), .5, 3); got != nil {
		t.Errorf("%q", got)
	}
}

func TestBest(t *testing.T) {
	t.Parallel()
	chances := make([]float32, len(Names))
	chances[4], chances[2], chances[9], chances[7] = .9, .6, .95, .5
	if got := Best(chances, .5, 3); !slices.Equal(got, []string{Names[9], Names[4], Names[2]}) {
		t.Errorf("%q", got)
	}
	if got := Best(chances, .5, 9); len(got) != 4 {
		t.Errorf("%q", got)
	}
}
