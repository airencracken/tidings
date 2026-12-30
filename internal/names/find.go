// SPDX-License-Identifier: AGPL-3.0-or-later

// Package names finds the people, organizations, places and things a story
// mentions. Rules find runs of capitalized words, and a small neural network
// judges each from the words around it. Everything runs on this server.
package names

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind is what a name stands for.
type Kind uint8

// None marks capitalized words that are not a name.
const (
	None Kind = iota
	Person
	Organization
	Place
	Thing
	kinds
)

// Mention is one use of a possible name, with the words around it.
type Mention struct {
	// Name is the words as written, without a possessive ending.
	Name string
	// Start and End are byte offsets of the words in the text.
	Start, End    int
	left, right   []string
	words         []string
	sentenceStart bool
}

// nameEnd is where the name ends in the text, before a possessive ending. The
// words are not always one space apart there, so it is not the length of Name.
func (m Mention) nameEnd() int {
	last := m.words[len(m.words)-1]
	return m.End - len(last) + len(bare(last))
}

type token struct {
	text       string
	start, end int
}

var tokenPattern = regexp.MustCompile(`[\p{L}\p{N}]+(?:[-'’.&][\p{L}\p{N}]+)*|[^\s]`)

func tokens(text string) []token {
	var out []token
	for _, at := range tokenPattern.FindAllStringIndex(text, -1) {
		out = append(out, token{text[at[0]:at[1]], at[0], at[1]})
	}
	return out
}

func set(words string) map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(words) {
		out[w] = true
	}
	return out
}

var (
	// joining words may stand inside a name.
	joining = set("of de van von del la al bin der du &")
	// plain words are never the edge of a name.
	plain = set(`i the a an in on at for to of and but it he she we they this that these those his her its their
our my your mr mrs ms dr sir if when while as after before with from by not no yes there here what who how why where
all some many most more one two three first new also however you me
monday tuesday wednesday thursday friday saturday sunday january february march april may june july august september
october november december jan feb mar apr jun jul aug sept sep oct nov dec`)
	// afterNew are the words that make New part of a name.
	afterNew = set("york yorker zealand jersey delhi orleans hampshire mexico england brunswick caledonia guinea haven south")
	// adjectives name a people or a party, not one of the kinds.
	adjectives = set(`afghan african american argentine asian australian austrian belgian brazilian british canadian chilean
chinese colombian croatian cuban czech danish dutch egyptian english european filipino finnish french german greek
hungarian indian indonesian iranian iraqi irish israeli italian japanese jordanian kenyan korean lebanese malaysian
mexican moroccan nepali nigerian norwegian pakistani palestinian peruvian philippine polish portuguese romanian russian
saudi scottish serbian singaporean slovak slovenian spanish swedish swiss syrian taiwanese thai tibetan turkish
ukrainian venezuelan vietnamese welsh western eastern northern southern
arab buddhist catholic christian hindu islamic jewish muslim
democrat democrats democratic republican republicans conservative liberal communist
q1 q2 q3 q4 am pm est pst gmt utc jst`)
)

// owned are names that always end like a possessive.
var owned = set("mcdonald's macy's moody's sotheby's kellogg's sainsbury's domino's kohl's levi's")

func isOwned(w string) bool { return owned[strings.ToLower(strings.ReplaceAll(w, "’", "'"))] }

// bare is a word without a possessive ending.
func bare(w string) string {
	if isOwned(w) {
		return w
	}
	for _, end := range []string{"'s", "’s"} {
		if cut, ok := strings.CutSuffix(w, end); ok {
			return cut
		}
	}
	return w
}

func possessive(w string) bool { return bare(w) != w }

func capitalized(w string) bool {
	r, _ := utf8.DecodeRuneInString(w)
	return unicode.IsUpper(r)
}

func isWord(w string) bool {
	r, _ := utf8.DecodeRuneInString(w)
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

// contraction is a word such as I'm or Don't, but not O'Brien.
func contraction(w string) bool {
	_, after, ok := strings.Cut(strings.ReplaceAll(bare(w), "’", "'"), "'")
	return ok && !capitalized(after) && !isOwned(w)
}

// unlikely says whether a whole run of words is certainly not a name.
func unlikely(words []string) bool {
	last := strings.ToLower(bare(words[len(words)-1]))
	if adjectives[last] {
		return true
	}
	for _, end := range []string{"-based", "-powered", "-speaking", "-language", "-generated", "-like", "-style", "-only"} {
		if strings.HasSuffix(last, end) {
			return true
		}
	}
	return len(words) == 1 && utf8.RuneCountInString(bare(words[0])) < 2 || severalOf(bare(words[len(words)-1]))
}

// severalOf says whether a word is an abbreviation in the plural, such as
// LEDs or GPUs, which is a sort of thing and not one with a name.
func severalOf(w string) bool {
	short, ok := strings.CutSuffix(w, "s")
	return ok && len(short) > 1 && !strings.ContainsFunc(short, func(r rune) bool { return !unicode.IsUpper(r) })
}

const (
	longestName = 6
	around      = 6
)

// Find lists the possible names in a text, in order. commonness says how
// often a word is written in lower case, from 0 to 1.
func Find(text string, commonness func(string) float64) []Mention {
	toks := tokens(text)
	var out []Mention
	first := true
	for i := 0; i < len(toks); {
		w := toks[i].text
		if !isWord(w) {
			first = first || strings.ContainsAny(w, ".!?:“\"”(—–;•‘[")
			i++
			continue
		}
		if !capitalized(w) || contraction(w) {
			first = false
			i++
			continue
		}
		end := i + 1
		for end < len(toks) && !possessive(toks[end-1].text) {
			next := toks[end].text
			switch {
			case isWord(next) && capitalized(next) && !contraction(next):
				end++
				continue
			case joining[next] && end+1 < len(toks) && capitalized(toks[end+1].text):
				end += 2
				continue
			}
			break
		}
		a, b, begin, opening := i, end, i, first
		first = false
		i = end
		for a < b {
			lower := strings.ToLower(bare(toks[a].text))
			if lower == "new" && a+1 < b && afterNew[strings.ToLower(bare(toks[a+1].text))] {
				break
			}
			if !plain[lower] && !joining[lower] && (!opening || a > begin || b-a == 1 || commonness(lower) <= .6) {
				break
			}
			a++
		}
		for b > a && (plain[strings.ToLower(bare(toks[b-1].text))] || joining[toks[b-1].text]) {
			b--
		}
		if a == b || b-a > longestName {
			continue
		}
		m := Mention{Start: toks[a].start, End: toks[b-1].end, sentenceStart: opening && a == begin}
		for _, t := range toks[a:b] {
			m.words = append(m.words, t.text)
		}
		if unlikely(m.words) || opening && len(m.words) == 1 && commonness(strings.ToLower(bare(m.words[0]))) > .6 {
			continue
		}
		m.Name = strings.Join(append(slices.Clone(m.words[:len(m.words)-1]), bare(m.words[len(m.words)-1])), " ")
		for _, t := range toks[max(0, a-around):a] {
			m.left = append(m.left, t.text)
		}
		for _, t := range toks[b:min(len(toks), b+around)] {
			m.right = append(m.right, t.text)
		}
		out = append(out, m)
	}
	return out
}

// longestStory is how much of a story is read for names.
const longestStory = 12000

// StoryText is what of a story to look for names in. A headline whose words
// are all capitalized says nothing about which are names, so it is left out.
func StoryText(title, body string) string {
	if len(body) > longestStory {
		body = strings.ToValidUTF8(body[:longestStory], "")
	}
	long, lower := 0, 0
	for w := range strings.FieldsSeq(title) {
		if utf8.RuneCountInString(w) > 3 {
			long++
			if !capitalized(w) {
				lower++
			}
		}
	}
	if lower*2 < long {
		return body
	}
	return title + " . " + body
}
