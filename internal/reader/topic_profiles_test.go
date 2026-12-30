// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func profileStory(title, body string, published time.Time) Entry {
	return Entry{Title: title, Body: body, Published: published.Unix()}
}

func TestTopicTerms(t *testing.T) {
	t.Parallel()
	got := topicTerms("The Intel 8087's floating-point chips: reverse-engineering a coprocessor, and what we learned in 2026")
	for _, want := range []string{"intel", "chip", "floating-point", "coprocessor", "reverse-engineering", "learned"} {
		if _, ok := got[wordStem(want)]; !ok {
			t.Errorf("topicTerms lacks %q: %v", want, got)
		}
	}
	for _, unwanted := range []string{"the", "and", "what", "we", "in", "2026", "8087", "a"} {
		if _, ok := got[wordStem(unwanted)]; ok {
			t.Errorf("topicTerms kept %q", unwanted)
		}
	}
	if word := got[wordStem("chips")]; word != "chips" {
		t.Errorf("chips is spelled %q", word)
	}
	if len(topicTerms("")) != 0 || len(topicTerms("--- 123 ... !!")) != 0 {
		t.Error("empty text gave terms")
	}
}

func TestTopicTermsAdversarialInput(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		strings.Repeat("a", 1<<16), "\x00\xff\xfe", "<script>alert(1)</script> chips", "‮chips‭", strings.Repeat("-", 5000),
		"日本語のテキスト", "ÇHIPS chips Chips", "won't can't shan't",
	} {
		for stem, word := range topicTerms(text) {
			if stem == "" || word == "" || strings.ContainsAny(word, " <>") {
				t.Errorf("%q gave term %q/%q", text[:min(20, len(text))], stem, word)
			}
		}
	}
}

func TestProfileStories(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	var stories []Entry
	for i := range 12 {
		stories = append(stories, profileStory(fmt.Sprintf("Inside the Intel chip number %d", i), "<p>Reverse engineering a <b>processor</b> die photo.</p>", now.Add(-time.Duration(i)*2*24*time.Hour)))
	}
	stories = append(stories, profileStory("A one-off note about gardening", "", now.Add(-time.Hour)))
	p := ProfileStories(stories, now)
	if p.Stories != 13 || p.Profiled != "2026-12-17" {
		t.Fatalf("profile header %+v", p)
	}
	words := map[string]float64{}
	for _, term := range p.Terms {
		words[term.Word] = term.Weight
		if term.Stem != wordStem(term.Word) {
			t.Errorf("term %q has stem %q, not %q", term.Word, term.Stem, wordStem(term.Word))
		}
		if term.Weight <= 0 || term.Weight > 1 {
			t.Errorf("term %q weighs %v", term.Word, term.Weight)
		}
	}
	for _, want := range []string{"intel", "chip", "processor", "engineering"} {
		if words[want] < 0.9 {
			t.Errorf("%q weighs %v in %v", want, words[want], words)
		}
	}
	if _, ok := words["gardening"]; ok {
		t.Error("a word from a single story of many counted")
	}
	if want := []string{"Inside the Intel chip number 0", "A one-off note about gardening", "Inside the Intel chip number 1"}; !slices.Equal(p.Headlines, want) {
		t.Errorf("headlines %q, want the newest first", p.Headlines)
	}
	// 12 stories over 22 days: 11 in the last four weeks would be 2.75 a
	// week, but the feed reaches back only 22 days, so it is the span rate.
	if p.Weekly < 3.9 || p.Weekly > 4.3 {
		t.Errorf("weekly rate %v", p.Weekly)
	}
	if empty := ProfileStories(nil, now); empty.Stories != 0 || len(empty.Terms) != 0 || empty.PostingRate() != "" {
		t.Errorf("empty profile %+v", empty)
	}
	if one := ProfileStories(stories[:1], now); len(one.Terms) == 0 {
		t.Error("a single story gave no terms")
	}
	many := make([]Entry, 0, 200)
	for i := range 200 {
		many = append(many, profileStory(fmt.Sprintf("word%c%c topic%d unique%d", 'a'+i%26, 'a'+i/26, i%40, i), "", now))
	}
	if got := ProfileStories(many, now); len(got.Terms) > profileTerms {
		t.Errorf("%d terms, want at most %d", len(got.Terms), profileTerms)
	}
}

func TestPostingRate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	at := func(ago ...time.Duration) []Entry {
		var out []Entry
		for _, d := range ago {
			out = append(out, Entry{Published: now.Add(-d).Unix()})
		}
		return out
	}
	for _, tc := range []struct {
		name    string
		stories []Entry
		want    float64
	}{
		{"eight in four weeks of a longer feed", at(1*day, 3*day, 5*day, 8*day, 12*day, 15*day, 20*day, 25*day, 60*day), 2},
		{"nothing recent in a long feed", at(40*day, 50*day, 90*day), 0},
		{"a single story", at(2 * day), 0},
		{"two stories a day apart this week", at(1*day, 2*day), 2},
		{"a future date is ignored", append(at(1*day, 2*day), Entry{Published: now.Add(48 * time.Hour).Unix()}), 3},
	} {
		if got := postingRate(tc.stories, now); math.Abs(got-tc.want) > 0.05 {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPostingRateWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		weekly float64
		want   string
	}{
		{100, "Many stories a day"}, {21, "About 3 stories a day"}, {14, "About 2 stories a day"}, {10, "About 10 stories a week"},
		{2, "About 2 stories a week"}, {1, "About one story a week"}, {0.3, "A few stories a month or fewer"}, {0, "No recent stories"},
	} {
		if got := (TopicProfile{Weekly: tc.weekly, Stories: 5}).PostingRate(); got != tc.want {
			t.Errorf("%v a week: %q, want %q", tc.weekly, got, tc.want)
		}
	}
}

func TestCosineProperties(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 9))
	vector := func() termVector {
		v := termVector{}
		for range r.IntN(12) {
			v[fmt.Sprint("w", r.IntN(20))] = r.Float64()
		}
		return v
	}
	for range 2000 {
		a, b := vector(), vector()
		ab, ba := cosine(a, b), cosine(b, a)
		if ab < -1e-9 || ab > 1+1e-9 || math.Abs(ab-ba) > 1e-9 {
			t.Fatalf("cosine(%v,%v) = %v / %v", a, b, ab, ba)
		}
		if len(a) > 0 && cosine(a, a) < 1-1e-9 && hasWeight(a) {
			t.Fatalf("a vector is not like itself: %v", cosine(a, a))
		}
	}
	if cosine(termVector{}, termVector{"a": 1}) != 0 || cosine(termVector{"a": 1}, termVector{"b": 1}) != 0 {
		t.Error("unrelated vectors are alike")
	}
}

func hasWeight(v termVector) bool {
	for _, w := range v {
		if w > 0 {
			return true
		}
	}
	return false
}

func TestSharedWordsAndListWords(t *testing.T) {
	t.Parallel()
	space := newProfileSpace(map[string]TopicProfile{
		"a": {Terms: []ProfileTerm{{Stem: "chip", Word: "chips", Weight: 1}, {Stem: "intel", Word: "intel", Weight: 1}}},
		"b": {Terms: []ProfileTerm{{Stem: "world", Word: "world", Weight: 1}}},
	})
	got := space.sharedWords(termVector{"chip": 2, "intel": 1, "garden": 5}, termVector{"chip": 1, "intel": 1}, 3)
	if !slices.Equal(got, []string{"chips", "intel"}) {
		t.Errorf("shared words %q", got)
	}
	for words, want := range map[string]string{"": "", "a": "a", "a|b": "a and b", "a|b|c": "a, b and c"} {
		var list []string
		if words != "" {
			list = strings.Split(words, "|")
		}
		if got := listWords(list); got != want {
			t.Errorf("listWords(%q) = %q", list, got)
		}
	}
	// A word no source uses still counts, as the rarest.
	weighed := space.weigh(termVector{"chip": 1, "unheard": 1})
	if weighed["unheard"] <= weighed["chip"] {
		t.Errorf("an unknown word weighs less than a known one: %v", weighed)
	}
}

func TestInterestsScore(t *testing.T) {
	t.Parallel()
	fields := []topicField{{name: "feed text", text: " film photography darkroom lenses gardening ", weight: 4}}
	one, _ := interestsScore(readingInterests([]string{"darkroom"}), fields)
	three, matched := interestsScore(readingInterests([]string{"darkroom", "lenses", "film photography", "gardening"}), fields)
	if one != 4 || three != 12 || len(matched) != 3 {
		t.Errorf("one interest scored %d, four scored %d with %d matched; want 4, 12 (three count) and 3", one, three, len(matched))
	}
	skipped := readingInterests([]string{"darkroom", "gardening"})
	skipped[1].Penalty = 3
	if got, _ := interestsScore(skipped, fields); got != 1 {
		t.Errorf("a skipped interest did not count against: %d", got)
	}
	if got, matched := interestsScore(readingInterests([]string{"astronomy"}), fields); got != 0 || matched != nil {
		t.Errorf("no match scored %d", got)
	}
	learned := readingInterests([]string{"darkroom", "lenses"})
	learned[0].Learned = true
	if got := interestsReason(learned); got != "From your reading about “darkroom” and “lenses”" {
		t.Errorf("reason %q", got)
	}
	if got := interestsReason(readingInterests([]string{"darkroom"})); got != "Matches “darkroom”" {
		t.Errorf("reason %q", got)
	}
}

// markup is a tag left in a headline. A bare < or > is only a sign.
var markup = regexp.MustCompile(`</?[a-zA-Z!]`)

// The embedded profiles must describe the catalog as it is.
func TestCatalogProfilesMatchTheCatalog(t *testing.T) {
	t.Parallel()
	catalog, err := loadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, item := range catalog {
		listed[item.URL] = true
	}
	profiles := catalogProfiles()
	if len(profiles) < len(catalog)*9/10 {
		t.Fatalf("only %d of %d catalog sources have profiles; run go run ./scripts/catalogprofile", len(profiles), len(catalog))
	}
	for url, p := range profiles {
		if !listed[url] {
			t.Errorf("%s has a profile but is not in the catalog", url)
		}
		if len(p.Terms) > profileTerms || len(p.Headlines) > profileHeadlines || p.Stories < 1 || p.Weekly < 0 {
			t.Errorf("%s profile out of bounds: %d terms, %d headlines, %d stories, %v a week", url, len(p.Terms), len(p.Headlines), p.Stories, p.Weekly)
		}
		if _, err := time.Parse("2006-01-02", p.Profiled); err != nil {
			t.Errorf("%s profiled %q", url, p.Profiled)
		}
		for _, term := range p.Terms {
			if term.Stem == "" || term.Weight <= 0 || term.Weight > 1 {
				t.Errorf("%s term %+v", url, term)
			}
		}
		for _, h := range p.Headlines {
			if h == "" || markup.MatchString(h) || len([]rune(h)) > 140 {
				t.Errorf("%s headline %q", url, h)
			}
		}
	}
}

func TestCatalogProfilesTolerateBadData(t *testing.T) {
	t.Parallel()
	var p map[string]TopicProfile
	if err := json.Unmarshal([]byte(`{"https://x.example/feed": {"terms":[{"word":"chips","weight":0.5}],"weekly":1,"headlines":["a"],"stories":3,"profiled":"2026-12-17"}}`), &p); err != nil {
		t.Fatal(err)
	}
	if p["https://x.example/feed"].Terms[0].Stem != "" {
		t.Error("the stem should not be stored")
	}
	space := newProfileSpace(map[string]TopicProfile{})
	if got := space.weigh(termVector{"a": 1}); got["a"] <= 0 {
		t.Errorf("an empty catalog weighs words as nothing: %v", got)
	}
}

// Realistic readers against the real catalog: what should come first.
func TestDiscoveryRanksRealCatalogByContent(t *testing.T) {
	t.Parallel()
	catalog, err := loadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	enabled := map[string]bool{}
	for _, item := range catalog {
		enabled[item.Category] = true
	}
	ranking := directoryRanking{profiles: catalogProfiles(), space: catalogSpace()}
	top := func(results []finding, n int) []string {
		var titles []string
		for _, r := range results[:min(n, len(results))] {
			titles = append(titles, r.Title)
		}
		return titles
	}

	// More like a source that writes about vintage chips.
	var chips []string
	for _, title := range []string{
		"Inside the Intel 8087 floating-point chip", "Reverse engineering the 386 processor's microcode",
		"Die photos of a vintage IBM mainframe chip", "How the 6502 processor handles interrupts",
		"Silicon reverse engineering: the Pentium's multiplier", "A look inside a 1970s calculator chip",
	} {
		chips = append(chips, storyTopicText(title, "Transistors, gates and the circuits on the silicon die of the processor."))
	}
	ranking.like = storiesVector(chips)
	results := rankDirectory(catalog, enabled, map[string]bool{}, finderView{Language: "English", Like: 1}, nil, ranking)
	if titles := top(results, 5); !slices.Contains(titles, "Ken Shirriff’s blog") {
		t.Errorf("more like a vintage-chip blog: top five %q lack Ken Shirriff’s blog", titles)
	}
	for _, r := range results[:5] {
		if !strings.HasPrefix(r.Reason, "Also writes about ") {
			t.Errorf("%s reason %q does not name shared subjects", r.Title, r.Reason)
		}
	}

	// A reader whose reading is film photography.
	ranking.like = nil
	learned := readingInterests([]string{"film photography", "darkroom", "lenses", "analog cameras"})
	for i := range learned {
		learned[i].Learned, learned[i].Weight = true, 3
	}
	results = rankDirectory(catalog, enabled, map[string]bool{}, finderView{Language: "English"}, learned, ranking)
	photo := 0
	for _, r := range results[:6] {
		if r.Category == "Photography" {
			photo++
		}
	}
	if photo < 4 {
		t.Errorf("a film-photography reader got %d photography sources in the first six: %q", photo, top(results, 6))
	}
}

func TestTopicTermsKeepsAcronyms(t *testing.T) {
	t.Parallel()
	got := topicTerms("AI models and VR headsets: IT IS OK, an EV in the US")
	for _, want := range []string{"ai", "vr", "ev"} {
		if _, ok := got[want]; !ok {
			t.Errorf("lacks acronym %q: %v", want, got)
		}
	}
	for _, unwanted := range []string{"is", "ok", "an", "in", "us", "it"} {
		if _, ok := got[unwanted]; ok {
			t.Errorf("kept %q", unwanted)
		}
	}
	if got["ai"] != "AI" {
		t.Errorf("AI spelled %q", got["ai"])
	}
	if _, ok := topicTerms("Ai and ai")["ai"]; ok {
		t.Error("a two-letter word that is not an acronym counted")
	}
}

func TestReasonsLeaveOutCommonWords(t *testing.T) {
	t.Parallel()
	profiles := map[string]TopicProfile{}
	for i := range commonLeast * 2 {
		var terms []ProfileTerm
		if i%3 == 0 {
			terms = append(terms, ProfileTerm{Stem: "world", Word: "world", Weight: 1})
		}
		if i == 0 {
			terms = append(terms, ProfileTerm{Stem: "darkroom", Word: "darkroom", Weight: 1})
		}
		profiles[fmt.Sprint(i)] = TopicProfile{Terms: terms}
	}
	space := newProfileSpace(profiles)
	got := space.sharedWords(termVector{"world": 5, "darkroom": 1}, termVector{"world": 5, "darkroom": 1}, 3)
	if !slices.Equal(got, []string{"darkroom"}) {
		t.Errorf("reason words %q", got)
	}
	if space.weigh(termVector{"world": 1})["world"] <= 0 {
		t.Error("a common word stopped counting")
	}
}

// A site that only links elsewhere gives each story a "Comments" link and no
// text. Its profile is what the headlines are about, not that word.
func TestProfileStoriesIgnoresCommentLinks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var entries []Entry
	for i, title := range []string{"A compiler in Rust", "Rust compiler errors", "Comment parsing in a compiler", "Compiler tests", "Faster Rust"} {
		entries = append(entries, Entry{Title: title, Body: `<a href="https://news.example/item">Comments</a>`, Published: now.Add(-time.Duration(i) * time.Hour).Unix()})
	}
	p := ProfileStories(entries, now)
	if len(p.Terms) == 0 || p.Terms[0].Word != "compiler" {
		t.Fatalf("the profile leads with %+v, want compiler", p.Terms)
	}
	for _, term := range p.Terms {
		if term.Stem == "comment" || term.Word == "comments" {
			t.Errorf("the comments link became a subject: %+v", term)
		}
	}
	for url, profile := range catalogProfiles() {
		for _, term := range profile.Terms {
			if topicFillers[strings.ToLower(term.Word)] && term.Word == strings.ToLower(term.Word) {
				t.Errorf("%s is profiled by the filler %q; profile it again", url, term.Word)
			}
		}
	}
}
