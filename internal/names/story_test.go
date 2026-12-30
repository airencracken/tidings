// SPDX-License-Identifier: AGPL-3.0-or-later

package names

import (
	"strings"
	"testing"
	"unicode/utf8"
)

var (
	surePerson = []Chances{{.02, .92, .02, .02, .02}}
	sureFirm   = []Chances{{.02, .02, .92, .02, .02}}
	notAName   = []Chances{{.9, .025, .025, .025, .025}}
	unclear    = []Chances{{.2, .3, .3, .1, .1}}
)

func one(name string, uses []Chances) Found { return Found{Key: Key(name), Name: name, Uses: uses} }

func listed(found []Found) string {
	var out []string
	for _, f := range found {
		out = append(out, f.Name)
	}
	return strings.Join(out, "|")
}

func TestKey(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"Prime Minister Takaichi  Sanae": "takaichi sanae", "O’Neill": "o'neill", "President": "president", "NASA": "nasa", "": "", "U.S": "united states", "US": "united states", "UK": "united kingdom"} {
		if got := Key(name); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
}

func TestUntitled(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"President Donald Trump": "Donald Trump", "Prime Minister Takaichi": "Takaichi", "Queen": "Queen", "NASA": "NASA", "": ""} {
		if got := Untitled(name); got != want {
			t.Errorf("%q: %q", name, got)
		}
	}
}

func TestSettleJoinsNames(t *testing.T) {
	t.Parallel()
	elon, musk := one("Elon Musk", surePerson), one("Musk", unclear)
	if got := Settle([]Found{musk, elon}, "", nil); listed(got) != "Elon Musk" || len(got[0].Uses) != 2 {
		t.Errorf("%+v", got)
	}
	// Two people with one surname stay apart from it.
	if got := Settle([]Found{elon, one("Kimbal Musk", surePerson), musk}, "", nil); listed(got) != "Elon Musk|Kimbal Musk|Musk" {
		t.Error(listed(got))
	}
	// Only people are called by part of their name.
	if got := Settle([]Found{one("Hugging Face", sureFirm), one("Face", unclear)}, "", nil); listed(got) != "Hugging Face|Face" {
		t.Error(listed(got))
	}
	if len(elon.Uses) != 1 || len(musk.Uses) != 1 {
		t.Error("the input changed")
	}
}

func TestFixesWin(t *testing.T) {
	t.Parallel()
	fixes := map[string]Fix{
		"musk": {Name: "Musk", Kind: Thing}, "ice": {Name: "ICE", SameAs: "Immigration and Customs Enforcement"},
		"btw": {Name: "BTW"}, "iphone": {Name: "iPhone", Kind: Thing, Missed: true}, "christmas": {Name: "Christmas", Kind: Thing},
	}
	text := "The iPhone and iPhones"
	got := Settle([]Found{one("Elon Musk", surePerson), one("Musk", unclear), one("ICE", sureFirm)}, text, fixes)
	if listed(got) != "Elon Musk|Musk|Immigration and Customs Enforcement|iPhone" || got[3].Start != 4 {
		t.Errorf("%+v", got)
	}
	for _, x := range []struct {
		key  string
		uses []Chances
		kind Kind
		show bool
	}{
		{"musk", surePerson, Thing, true}, {"btw", surePerson, None, false}, {"iphone", nil, Thing, true}, {"christmas", sureFirm, Thing, true},
		{"easter", sureFirm, None, false}, {"jaxa", sureFirm, Organization, true}, {"jaxa", notAName, None, false}, {"jaxa", unclear, None, true}, {"linux", notAName, Thing, true}, {"united states", notAName, Place, true}, {"pro", sureFirm, None, false},
	} {
		if kind, show := Decide(x.key, x.uses, fixes); kind != x.kind || show != x.show {
			t.Errorf("%s: %v %v", x.key, kind, show)
		}
	}
}

func TestLocate(t *testing.T) {
	t.Parallel()
	for _, x := range []struct {
		text, name string
		want       int
	}{{"iPhones, iPhone.", "iPhone", 9}, {"éiPhone", "iPhone", -1}, {"iPhone", "iPhone", 0}, {"x", "", -1}, {"日本 Go", "Go", 7}, {"ééé", "é", -1}} {
		if got := Locate(x.text, x.name); got != x.want {
			t.Errorf("%q in %q: %d, want %d", x.name, x.text, got, x.want)
		}
	}
}

func TestAround(t *testing.T) {
	t.Parallel()
	text := "First one. Then Sega spoke! Last."
	at := strings.Index(text, "Sega")
	if got, a, b := Around(text, at, at+4, 400); got != "Then Sega spoke!" || got[a:b] != "Sega" {
		t.Errorf("%q %d %d", got, a, b)
	}
	long := strings.Repeat("é", 900) + "Sega" + strings.Repeat("é", 900)
	if got, a, b := Around(long, 1800, 1804, 400); got[a:b] != "Sega" || len(got) > 410 || !utf8.ValidString(got) {
		t.Errorf("%d bytes, %q", len(got), got[a:b])
	}
	if got, a, b := Around("Sega", 0, 4, 400); got != "Sega" || a != 0 || b != 4 {
		t.Errorf("%q %d %d", got, a, b)
	}
}

// A fix speaks for one name, not for the rest of its sentence.
func TestOnlyExamples(t *testing.T) {
	t.Parallel()
	net := taught()
	m := Marked{Text: "they say Zentrix bought Harmon today", Names: []Mark{{9, 16, None, 1}}}
	if got := net.Examples([]Marked{m}); len(got) != 2 {
		t.Fatalf("%d examples", len(got))
	}
	m.Only = true
	if got := net.Examples([]Marked{m}); len(got) != 1 || got[0].Kind != None {
		t.Errorf("%+v", got)
	}
}

// The words of a name can stand closer or further apart than one space, so
// its place in the text is not the length of its name.
func TestInStoryOffsets(t *testing.T) {
	t.Parallel()
	net := taught()
	for text, want := range map[string]string{
		"shares of Zentrix &Harmon": "Zentrix &Harmon", "shares of Zentrix&Harmon": "Zentrix&Harmon",
		"shares of Zentrix \n  Harmon’s fell": "Zentrix \n  Harmon", "shares of Zentrix's": "Zentrix",
	} {
		found := net.InStory(text)
		if len(found) != 1 || text[found[0].Start:found[0].End] != want {
			t.Errorf("%q: %+v", text, found)
			continue
		}
		if got, a, b := Around(text, found[0].Start, found[0].End, 400); got[a:b] != want {
			t.Errorf("%q: %q", text, got[a:b])
		}
	}
	for _, at := range [][2]int{{-5, 99}, {99, 200}, {3, 1}} {
		if got, a, b := Around("Sega", at[0], at[1], 400); a < 0 || b < a || b > len(got) {
			t.Errorf("%v: %q %d %d", at, got, a, b)
		}
	}
}

// Some names end in 's themselves, and are kept whole however they are quoted.
func TestNamesThatEndLikeAPossessive(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"a visit to McDonald's was planned":   "McDonald's",
		"a visit to McDonald’s was planned":   "McDonald’s",
		"a visit to Zentrix's was planned":    "Zentrix",
		"a visit to McDonald’s Japan is next": "McDonald’s Japan",
	} {
		found := Find(text, nil)
		if len(found) != 1 || found[0].Name != want || text[found[0].Start:found[0].nameEnd()] != want {
			t.Errorf("%q: %+v", text, found)
		}
	}
	if kind, show := Decide(Key("McDonald’s"), notAName, nil); kind != Organization || !show {
		t.Error("McDonald's is not an organization")
	}
	if Key("McDonald’s") != Key("McDonald's") {
		t.Error("the two apostrophes make two names")
	}
}
