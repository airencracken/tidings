// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// A catalog source is described by more than its one-line blurb: when the
// catalog is curated, scripts/catalogprofile fetches each feed once and
// keeps the words its recent stories use most, how often it posts and a few
// headlines. Discovery matches readers against those, on their own server;
// nothing about a reader leaves it, and showing a profile contacts no one.

// TopicProfile is what a source's recent stories are about.
type TopicProfile struct {
	Terms     []ProfileTerm `json:"terms"`
	Weekly    float64       `json:"weekly"`
	Headlines []string      `json:"headlines"`
	Stories   int           `json:"stories"`
	Profiled  string        `json:"profiled"`
	// Sense is where the topics net places the source, for comparing it with
	// others. One from an older net is ignored until the next check.
	Sense string `json:"sense,omitempty"`
}

// ProfileTerm is one word a source keeps returning to: the way stories
// usually spell it, and the share of stories that use it. Its stem is not
// stored; reading the profiles derives it from the word.
type ProfileTerm struct {
	Stem   string  `json:"-"`
	Word   string  `json:"word"`
	Weight float64 `json:"weight"`
}

const (
	profileTerms     = 30
	profileHeadlines = 3
	profileText      = 400
	profileWindow    = 28 * 24 * time.Hour
)

// topicFillers are words common to every kind of writing that say nothing
// about a subject, beyond the headline fillers.
var topicFillers = map[string]bool{
	"one": true, "two": true, "first": true, "last": true, "year": true, "years": true, "day": true, "days": true, "week": true,
	"time": true, "times": true, "make": true, "makes": true, "made": true, "get": true, "gets": true, "got": true, "take": true,
	"use": true, "used": true, "using": true, "like": true, "just": true, "best": true, "good": true, "great": true, "way": true,
	"ways": true, "thing": true, "things": true, "people": true, "really": true, "every": true, "much": true, "many": true,
	"some": true, "any": true, "all": true, "one's": true, "own": true, "other": true, "others": true, "there": true, "then": true,
	"them": true, "him": true, "very": true, "well": true, "back": true, "still": true, "even": true, "only": true, "being": true,
	"does": true, "did": true, "do": true, "done": true, "going": true, "come": true, "comes": true, "know": true, "see": true,
	"look": true, "looks": true, "want": true, "need": true, "part": true, "post": true, "posts": true, "read": true, "more": true,
	"continue": true, "reading": true, "article": true, "appeared": true, "story": true, "stories": true,
	"week's": true, "today": true, "yesterday": true, "according": true, "while": true, "through": true, "between": true,
	"under": true, "since": true, "because": true, "around": true, "across": true, "among": true, "during": true, "each": true,
	"both": true, "such": true, "same": true, "another": true, "where's": true, "here's": true, "what's": true, "let": true,
	"lot": true, "lots": true, "big": true, "small": true, "high": true, "low": true, "long": true, "next": true, "old": true,
	"three": true, "four": true, "five": true, "ten": true, "us": true, "me": true, "my": true, "i": true, "if": true, "so": true,
	"too": true, "off": true, "down": true, "again": true, "ever": true, "yet": true, "less": true, "least": true, "though": true,
	"don": true, "doesn": true, "isn": true, "aren": true, "didn": true, "via": true, "per": true, "etc": true, "ago": true,
	"news": true, "report": true, "reports": true, "show": true, "shows": true, "find": true, "finds": true, "found": true,
	"including": true, "better": true, "view": true, "month": true, "months": true, "cool": true, "latest": true, "appear": true,
	"january": true, "february": true, "march": true, "april": true, "june": true, "july": true, "august": true,
	"september": true, "october": true, "november": true, "december": true, "monday": true, "tuesday": true,
	"wednesday": true, "thursday": true, "friday": true, "saturday": true, "sunday": true, "says": true, "told": true,
	"tell": true, "think": true, "thought": true, "keep": true, "give": true, "gives": true, "put": true, "set": true,
	"new": true, "work": true, "works": true, "here": true, "right": true, "left": true, "start": true, "end": true,
	"few": true, "called": true, "become": true, "already": true, "something": true, "anything": true, "everything": true,
	"nothing": true, "little": true, "full": true, "available": true, "following": true, "com": true, "www": true,
	"http": true, "https": true, "html": true, "jan": true, "feb": true, "mar": true, "apr": true, "jun": true, "jul": true,
	"aug": true, "sep": true, "sept": true, "oct": true, "nov": true, "dec": true, "am": true, "pm": true, "ok": true,
	"add": true, "adds": true, "added": true, "adding": true,
	// Aggregators end every story with a link to its comments.
	"comment": true, "comments": true,
	// The commonest words of the catalog's other languages.
	"que": true, "con": true, "del": true, "una": true, "uno": true, "para": true, "los": true, "las": true, "por": true,
	"como": true, "más": true, "pero": true, "sus": true, "este": true, "esta": true, "entre": true, "sobre": true,
	"les": true, "des": true, "une": true, "dans": true, "pour": true, "sur": true, "avec": true, "est": true, "qui": true,
	"pas": true, "plus": true, "par": true, "aux": true, "ces": true, "der": true, "die": true, "das": true, "und": true,
	"den": true, "dem": true, "ein": true, "eine": true, "nicht": true, "mit": true, "auf": true, "für": true, "ist": true,
	"sich": true, "auch": true, "von": true, "zum": true, "zur": true, "não": true, "uma": true, "mais": true,
	"dos": true, "nas": true, "nos": true, "pelo": true, "pela": true, "della": true, "delle": true, "degli": true,
	"nel": true, "nella": true, "che": true, "non": true, "gli": true, "sono": true, "anche": true, "het": true, "een": true,
	"van": true, "voor": true, "niet": true, "zijn": true, "ook": true, "och": true, "att": true, "som": true, "för": true,
}

// topicTerms reads text as subject words: lower-case stems of three letters
// or more, and two-letter acronyms such as AI, with fillers and numbers left
// out, each with the way the text spelled it first.
func topicTerms(text string) map[string]string {
	terms := map[string]string{}
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if len([]rune(word)) == 2 && strings.ToUpper(word) == word && strings.ToLower(word) != word {
			if lower := strings.ToLower(word); !headlineFillers[lower] && !topicFillers[lower] {
				terms[lower] = word
			}
		}
	}
	text = contractions.Replace(strings.ToLower(text))
	for _, word := range strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsMark(r) && r != '-'
	}) {
		word = strings.Trim(word, "-")
		if len([]rune(word)) < 3 || headlineFillers[word] || topicFillers[word] {
			continue
		}
		stem := wordStem(word)
		if stem == "" || topicFillers[stem] {
			continue
		}
		if _, seen := terms[stem]; !seen {
			terms[stem] = word
		}
	}
	return terms
}

// storyTopicText is the part of a story that says what it is about.
func storyTopicText(title, body string) string {
	body = plainText(body, profileText)
	return title + " " + title + " " + body
}

// ProfileStories builds a source's profile from its recent stories.
func ProfileStories(entries []Entry, now time.Time) TopicProfile {
	p := TopicProfile{Stories: len(entries), Profiled: now.UTC().Format("2006-01-02")}
	if len(entries) == 0 {
		return p
	}
	stories := slices.Clone(entries)
	slices.SortStableFunc(stories, func(a, b Entry) int { return cmp.Compare(b.Published, a.Published) })
	documents := map[string]int{}
	spellings := map[string]map[string]int{}
	for _, e := range stories {
		for stem, word := range topicTerms(storyTopicText(e.Title, e.Body)) {
			documents[stem]++
			if spellings[stem] == nil {
				spellings[stem] = map[string]int{}
			}
			spellings[stem][word]++
		}
	}
	// A word in a single story says little about a source with many.
	least := 1
	if len(stories) >= 5 {
		least = 2
	}
	for stem, n := range documents {
		if n < least {
			continue
		}
		p.Terms = append(p.Terms, ProfileTerm{Stem: stem, Word: commonSpelling(spellings[stem]), Weight: math.Round(float64(n)/float64(len(stories))*1000) / 1000})
	}
	slices.SortFunc(p.Terms, func(a, b ProfileTerm) int {
		return cmp.Or(cmp.Compare(b.Weight, a.Weight), cmp.Compare(a.Stem, b.Stem))
	})
	p.Terms = p.Terms[:min(profileTerms, len(p.Terms))]
	for _, e := range stories {
		if headline := plainText(e.Title, 140); headline != "" && len(p.Headlines) < profileHeadlines {
			p.Headlines = append(p.Headlines, headline)
		}
	}
	p.Weekly = postingRate(stories, now)
	p.Sense = storiesSense(stories).String()
	return p
}

func commonSpelling(spellings map[string]int) string {
	best, count := "", 0
	for word, n := range spellings {
		if n > count || n == count && word < best {
			best, count = word, n
		}
	}
	return best
}

// postingRate is stories a week: over the last four weeks when the feed
// reaches that far back, otherwise over the span the feed covers.
func postingRate(stories []Entry, now time.Time) float64 {
	cutoff := now.Add(-profileWindow).Unix()
	recent, oldest, newest := 0, stories[0].Published, stories[0].Published
	for _, e := range stories {
		if e.Published > now.Unix() {
			continue
		}
		if e.Published >= cutoff {
			recent++
		}
		oldest, newest = min(oldest, e.Published), max(newest, e.Published)
	}
	var rate float64
	switch {
	case oldest <= cutoff:
		rate = float64(recent) / 4
	case newest > oldest:
		weeks := max(1, float64(now.Unix()-oldest)/(7*24*3600))
		rate = float64(len(stories)) / weeks
	default:
		rate = 0
	}
	return math.Round(rate*10) / 10
}

// catalogProfiles reads the embedded profiles once, keyed by feed address.
var catalogProfiles = sync.OnceValue(func() map[string]TopicProfile {
	profiles := map[string]TopicProfile{}
	data, err := assets.ReadFile("catalog_profiles.json")
	if err != nil {
		return profiles
	}
	if err := json.Unmarshal(data, &profiles); err != nil {
		return map[string]TopicProfile{}
	}
	for url, p := range profiles {
		for i := range p.Terms {
			p.Terms[i].Stem = wordStem(p.Terms[i].Word)
		}
		profiles[url] = p
	}
	return profiles
})

// termVector weighs subject words; profileSpace knows how rare each word is
// across the catalog, so "photography" outweighs "world".
type termVector map[string]float64

type profileSpace struct {
	rarity map[string]float64
	words  map[string]string
	// common words are used by so many sources that naming them says
	// little; they still count, but reasons leave them out.
	common map[string]bool
}

// commonShare is the share of catalog sources above which a word is
// common, in a catalog of at least commonLeast sources.
const (
	commonShare = 0.08
	commonLeast = 50
)

var catalogSpace = sync.OnceValue(func() profileSpace { return newProfileSpace(catalogProfiles()) })

func newProfileSpace(profiles map[string]TopicProfile) profileSpace {
	s := profileSpace{rarity: map[string]float64{}, words: map[string]string{}, common: map[string]bool{}}
	sources := map[string]int{}
	for _, p := range profiles {
		for _, t := range p.Terms {
			sources[t.Stem]++
			if s.words[t.Stem] == "" {
				s.words[t.Stem] = t.Word
			}
		}
	}
	for stem, n := range sources {
		s.rarity[stem] = math.Log(float64(len(profiles)+1) / float64(n+1))
		s.common[stem] = len(profiles) >= commonLeast && float64(n) > commonShare*float64(len(profiles))
	}
	return s
}

// weigh scales a vector by how rare each word is; a word no catalog source
// uses still counts, as the rarest.
func (s profileSpace) weigh(v termVector) termVector {
	top := math.Log(float64(len(s.rarity) + 2))
	out := termVector{}
	for stem, w := range v {
		r, ok := s.rarity[stem]
		if !ok {
			r = top
		}
		if w*r != 0 {
			out[stem] = w * r
		}
	}
	return out
}

func (p TopicProfile) vector() termVector {
	v := termVector{}
	for _, t := range p.Terms {
		v[t.Stem] = t.Weight
	}
	return v
}

// storiesVector is the share of stories using each subject word.
func storiesVector(texts []string) termVector {
	v := termVector{}
	if len(texts) == 0 {
		return v
	}
	for _, text := range texts {
		for stem := range topicTerms(text) {
			v[stem]++
		}
	}
	for stem := range v {
		v[stem] /= float64(len(texts))
	}
	return v
}

// cosine is how alike two vectors are, from 0 to 1 for positive weights.
func cosine(a, b termVector) float64 {
	var dot, na, nb float64
	for stem, w := range a {
		na += w * w
		dot += w * b[stem]
	}
	for _, w := range b {
		nb += w * w
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// sharedWords names the words that make two vectors alike, strongest
// first, spelled the way the catalog spells them.
func (s profileSpace) sharedWords(a, b termVector, limit int) []string {
	type share struct {
		stem   string
		weight float64
	}
	var shares []share
	for stem, w := range a {
		if b[stem] > 0 && w > 0 && !s.common[stem] {
			shares = append(shares, share{stem, w * b[stem]})
		}
	}
	slices.SortFunc(shares, func(x, y share) int { return cmp.Or(cmp.Compare(y.weight, x.weight), cmp.Compare(x.stem, y.stem)) })
	var words []string
	for _, sh := range shares[:min(limit, len(shares))] {
		word := s.words[sh.stem]
		if word == "" {
			word = sh.stem
		}
		words = append(words, word)
	}
	return words
}

// listWords joins words the way a sentence would: "a", "a and b",
// "a, b and c".
func listWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// words is a profile's subject words as matchable text.
func (p TopicProfile) words() string {
	words := make([]string, 0, len(p.Terms))
	for _, t := range p.Terms {
		words = append(words, t.Word)
	}
	return strings.Join(words, " ")
}

// livePostingRate describes how often a feed just fetched posts.
func livePostingRate(stories []Entry, now time.Time) string {
	if len(stories) == 0 {
		return ""
	}
	return TopicProfile{Stories: len(stories), Weekly: postingRate(stories, now)}.PostingRate()
}

// PostingRate describes how often a source posts, in a few words.
func (p TopicProfile) PostingRate() string {
	switch w := p.Weekly; {
	case p.Stories == 0:
		return ""
	case w >= 70:
		return "Many stories a day"
	case w >= 14:
		return "About " + roundedCount(w/7) + " stories a day"
	case w >= 1.5:
		return "About " + roundedCount(w) + " stories a week"
	case w >= 0.75:
		return "About one story a week"
	case w > 0:
		return "A few stories a month or fewer"
	default:
		return "No recent stories"
	}
}

func roundedCount(n float64) string {
	return strconv.Itoa(max(1, int(math.Round(n))))
}
