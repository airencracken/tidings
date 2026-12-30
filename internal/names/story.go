// SPDX-License-Identifier: AGPL-3.0-or-later

package names

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Found is one name in one story.
type Found struct {
	// Key is the same for every way of writing the name.
	Key, Name string
	// Start and End are byte offsets of its first use in the text.
	Start, End int
	// Uses is what the net made of each mention.
	Uses []Chances
}

// Mentions is how often the story uses the name. One that a reader added has
// no uses but stands in the text at least once.
func (f Found) Mentions() int { return max(1, len(f.Uses)) }

// Fix is what a reader said about a name. Kind None means it is not a name.
type Fix struct {
	Name string
	Kind Kind
	// SameAs is the other name this one stands for, when not empty.
	SameAs string
	// Missed marks a name the rules do not find by themselves.
	Missed bool
}

const (
	// notName is how likely None must be before a name is left out.
	notName = .6
	// sureKind is how likely a kind must be before it is shown.
	sureKind = .75
)

var (
	titles = set(`president minister prime chancellor senator governor mayor king queen prince princess pope judge justice
professor prof captain general officer secretary ceo cto cfo chairman director detective sergeant lord lady saint rep sen gov`)
	// holidays are names, but every source writes about them at once.
	holidays = map[string]bool{
		"christmas": true, "christmas eve": true, "christmas day": true, "merry christmas": true, "xmas": true, "boxing day": true,
		"new year": true, "new year's": true, "new year's eve": true, "new year's day": true, "new years": true, "happy new year": true,
		// What is left when the net starts late in "New Year's Eve".
		"year": true, "eve": true,
		"easter": true, "halloween": true, "thanksgiving": true, "black friday": true, "cyber monday": true, "hanukkah": true,
		"ramadan": true, "valentine's day": true, "mother's day": true, "father's day": true, "happy holidays": true,
	}
)

// known are famous names the net is unsure of, since they are often written
// where any word could stand. aliases are other ways to write one.
var (
	known = func() map[string]Kind {
		out := map[string]Kind{}
		for kind, list := range map[Kind]string{
			Place: `united states|united kingdom|european union|united arab emirates|hong kong|earth|mars|moon`,
			Thing: `linux|windows|android|ios|ipados|macos|mac|ubuntu|debian|fedora|arch linux|python|rust|javascript|typescript|java|postgresql|sqlite|
docker|kubernetes|firefox|chrome|safari|gemini|claude|chatgpt|opus|iphone|ipad|playstation|xbox|steam deck|raspberry pi|esp32|arduino|bitcoin|minecraft|g7|g20`,
			Organization: `best buy|raspberry pi foundation|google|apple|microsoft|amazon|meta|nintendo|sony|openai|anthropic|nasa|nato|united nations|world health organization|bbc|nhk`,
		} {
			for name := range strings.SplitSeq(list, "|") {
				out[strings.TrimSpace(name)] = kind
			}
		}
		for name := range owned {
			out[name] = Organization
		}
		return out
	}()
	aliases = map[string]string{
		"us": "united states", "u.s": "united states", "usa": "united states", "u.s.a": "united states", "united states of america": "united states",
		"uk": "united kingdom", "u.k": "united kingdom", "britain": "united kingdom", "great britain": "united kingdom",
		"eu": "european union", "e.u": "european union", "uae": "united arab emirates", "u.n": "united nations", "un": "united nations", "who": "world health organization",
	}
	// never are parts of product names, which say nothing by themselves.
	never = set("pro max ultra plus mini lite")
)

// Key folds case, quotes, spacing and leading titles, so that one name
// written in several ways is counted once.
func Key(name string) string {
	words := strings.Fields(strings.ToLower(strings.ReplaceAll(name, "’", "'")))
	for len(words) > 1 && titles[words[0]] {
		words = words[1:]
	}
	key := strings.Join(words, " ")
	if whole, ok := aliases[key]; ok {
		return whole
	}
	return key
}

// Untitled is a name without titles such as President in front.
func Untitled(name string) string {
	words := strings.Fields(name)
	for len(words) > 1 && titles[strings.ToLower(words[0])] {
		words = words[1:]
	}
	return strings.Join(words, " ")
}

// InStory finds the names in a text and judges each use, in order of first
// use.
func (n *Net) InStory(text string) []Found {
	var out []Found
	at := map[string]int{}
	for _, m := range Find(text, n.Commonness) {
		key := Key(m.Name)
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key] = i
			out = append(out, Found{Key: key, Name: m.Name, Start: m.Start, End: m.nameEnd()})
		}
		out[i].Uses = append(out[i].Uses, n.Judge(m))
	}
	return out
}

// Settle joins the names that stand for each other in one story and applies a
// reader's fixes, which are by Key. found is not changed.
func Settle(found []Found, text string, fixes map[string]Fix) []Found {
	have := map[string]bool{}
	for _, f := range found {
		have[f.Key] = true
	}
	all := append([]Found(nil), found...)
	for key, fix := range fixes {
		if fix.Missed && !have[key] {
			if start := Locate(text, fix.Name); start >= 0 {
				all = append(all, Found{Key: key, Name: fix.Name, Start: start, End: start + len(fix.Name)})
			}
		}
	}
	// A surname or first name on its own is the one person here who has it.
	whole := map[string]string{}
	for _, f := range all {
		words := strings.Fields(f.Key)
		if len(words) < 2 || !isPerson(f, fixes) {
			continue
		}
		for _, w := range []string{words[0], words[len(words)-1]} {
			if other, ok := whole[w]; ok && other != f.Key {
				whole[w] = ""
			} else if !ok {
				whole[w] = f.Key
			}
		}
	}
	names := map[string]string{}
	for _, f := range all {
		names[f.Key] = f.Name
	}
	var out []Found
	at := map[string]int{}
	for _, f := range all {
		if fix, ok := fixes[f.Key]; ok {
			if fix.SameAs != "" {
				f.Key, f.Name = Key(fix.SameAs), fix.SameAs
			}
		} else if full := whole[f.Key]; full != "" {
			f.Key, f.Name = full, names[full]
			if fix, ok := fixes[full]; ok && fix.SameAs != "" {
				f.Key, f.Name = Key(fix.SameAs), fix.SameAs
			}
		}
		i, ok := at[f.Key]
		if !ok {
			at[f.Key] = len(out)
			f.Uses = append([]Chances(nil), f.Uses...)
			out = append(out, f)
			continue
		}
		out[i].Uses = append(out[i].Uses, f.Uses...)
		if f.Start < out[i].Start {
			out[i].Start, out[i].End = f.Start, f.End
		}
	}
	return out
}

func isPerson(f Found, fixes map[string]Fix) bool {
	if fix, ok := fixes[f.Key]; ok {
		return fix.Kind == Person
	}
	all := Together(f.Uses)
	kind, _ := all.Best()
	return kind == Person && all[None] <= notName
}

// Decide says whether to show a name, and its kind when that is clear. A
// reader's fix wins over the rules, and the rules over the net.
func Decide(key string, uses []Chances, fixes map[string]Fix) (kind Kind, show bool) {
	if fix, ok := fixes[key]; ok && fix.SameAs == "" {
		return fix.Kind, fix.Kind != None
	}
	if holidays[key] || never[key] {
		return None, false
	}
	if kind, ok := known[key]; ok {
		return kind, true
	}
	all := Together(uses)
	if all[None] > notName {
		return None, false
	}
	if kind, chance := all.Best(); chance >= sureKind {
		return kind, true
	}
	return None, true
}

// Locate is the byte offset where name stands in text as whole words, or -1.
func Locate(text, name string) int {
	if name == "" {
		return -1
	}
	for from := 0; ; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return -1
		}
		i += from
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[i+len(name):])
		if !wordRune(before) && !wordRune(after) {
			return i
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		from = i + size
	}
}

func wordRune(r rune) bool {
	return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsNumber(r))
}

// Around cuts the sentence that holds text[start:end], at most limit bytes
// long, and moves the offsets to match.
func Around(text string, start, end, limit int) (sentence string, from, to int) {
	start = max(0, min(start, len(text)))
	end = max(start, min(end, len(text)))
	a, b := start, end
	for a > 0 && start-a < limit/2 && !stops(text, a) {
		_, size := utf8.DecodeLastRuneInString(text[:a])
		a -= size
	}
	for b < len(text) && b-end < limit/2 && !stops(text, b) {
		_, size := utf8.DecodeRuneInString(text[b:])
		b += size
	}
	for a < start && unicode.IsSpace(rune(text[a])) {
		a++
	}
	return text[a:b], start - a, end - a
}

// stops says whether a sentence ends just before text[i].
func stops(text string, i int) bool {
	return text[i-1] == '\n' || i < len(text) && text[i] == ' ' && strings.IndexByte(".!?", text[i-1]) >= 0
}
