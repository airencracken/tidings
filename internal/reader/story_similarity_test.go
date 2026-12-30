// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

func TestWordStem(t *testing.T) {
	t.Parallel()
	for _, group := range [][]string{
		{"kills", "killed", "killing", "kill"},
		{"charged", "charges", "charge"},
		{"peacekeepers", "peacekeeper"},
		{"agencies", "agency"},
		{"approves", "approved", "approve"},
		{"boxes", "box"},
	} {
		want := wordStem(group[0])
		for _, word := range group[1:] {
			if got := wordStem(word); got != want {
				t.Errorf("wordStem(%q) = %q, want %q like %q", word, got, want, group[0])
			}
		}
	}
	for _, word := range []string{"us", "bus", "gas", "uk", "200m", "2027", "12th", "ana", "this", "glass", "crisis"} {
		got := wordStem(word)
		if strings.IndexFunc(word, func(r rune) bool { return r >= '0' && r <= '9' }) >= 0 && got != word {
			t.Errorf("wordStem changed a number: %q -> %q", word, got)
		}
		if len(word) <= 3 && got != word {
			t.Errorf("wordStem changed a short word: %q -> %q", word, got)
		}
	}
	if got := wordStem("glass"); got != "glass" {
		t.Errorf("glass -> %q", got)
	}
	if got := wordStem("crisis"); got != "crisis" {
		t.Errorf("crisis -> %q", got)
	}
}

func TestHeadlineStems(t *testing.T) {
	t.Parallel()
	got := headlineStems("WATCH: Court won't hear Trump's appeal, says the agency's lawyer")
	want := map[string]bool{"court": true, "hear": true, "trump": true, "appeal": true, "agency": true, "lawyer": true}
	if !maps.Equal(got, want) {
		t.Fatalf("stems %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	if curly := headlineStems("Court won’t hear Trump’s appeal"); curly["won"] || curly["t"] || !curly["trump"] {
		t.Fatalf("curly apostrophes: %v", curly)
	}
	for _, empty := range []string{"", "   ", "!!! — ???", "the a of and", "a b c"} {
		if stems := headlineStems(empty); len(stems) != 0 {
			t.Errorf("headlineStems(%q) = %v", empty, stems)
		}
	}
	if stems := headlineStems("橋の工事 Ελλάδα café naïve"); len(stems) == 0 {
		t.Error("non-English words vanished")
	}
}

// Property: stems ignore case, word order and punctuation between words.
func TestHeadlineStemsProperty(t *testing.T) {
	t.Parallel()
	// Letters whose upper case lowers back to themselves, plus apostrophes,
	// which take part in contractions and possessives.
	alphabet := []rune("abcdefghijklmnopqrstuvwxyzéüñçøå0123456789'’")
	check := func(raw [][]byte) bool {
		var words []string
		for _, b := range raw[:min(len(raw), 20)] {
			var word []rune
			for _, c := range b[:min(len(b), 12)] {
				word = append(word, alphabet[int(c)%len(alphabet)])
			}
			words = append(words, string(word))
		}
		forward := strings.Join(words, " ")
		backward := slices.Clone(words)
		slices.Reverse(backward)
		return maps.Equal(headlineStems(forward), headlineStems(strings.ToUpper(strings.Join(backward, " , "))))
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
	// Any text at all yields stems without panicking, none of them empty.
	anything := func(title string) bool {
		for stem := range headlineStems(title) {
			if stem == "" {
				return false
			}
		}
		return true
	}
	if err := quick.Check(anything, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
}

func TestHeadlineStemsReadAmounts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		headline string
		amount   string
	}{
		{"TikTok fined $2B by EU", "2b"},
		{"TikTok fined $2bn", "2b"},
		{"TikTok fined $2 billion", "2b"},
		{"TikTok fined $2 bilion", "2b"},
		{"TikTok fined $2 billon", "2b"},
		{"TikTok fined $2 billions", "2b"},
		{"TikTok fined $2 bjllion", "2b"},
		{"Startup raises £300M", "300m"},
		{"Startup raises £300 mn", ""},
		{"Startup raises 300 million euros", "300m"},
		{"Deficit reaches $1 trillion", "1t"},
		{"Ticket sales pass 40 thousand", "40k"},
		{"New 4K screens arrive", "4k"},
		{"Ferry runs 2 miles", ""},
		{"Ferry approved for 12th year", ""},
		{"Ferry approved for 2027", ""},
		{"Rollout of 5G masts", ""},
		{"Ferry runs 2 milliseconds late", ""},
	} {
		stems := headlineStems(tc.headline)
		var amounts []string
		for stem := range stems {
			if _, used := readAmount([]string{stem}); used > 0 && stem != "" {
				amounts = append(amounts, stem)
			}
		}
		if tc.amount == "" && len(amounts) > 0 || tc.amount != "" && !stems[tc.amount] {
			t.Errorf("%q has amounts %q, want %q", tc.headline, amounts, tc.amount)
		}
		if tc.amount != "" && (stems["billion"] || stems["bilion"] || stems["million"]) {
			t.Errorf("%q kept its scale as a separate word: %v", tc.headline, stems)
		}
	}
}

// oneEditApart agrees with a full edit distance of exactly one.
func TestOneEditApartProperty(t *testing.T) {
	t.Parallel()
	distance := func(a, b string) int {
		row := make([]int, len(b)+1)
		for j := range row {
			row[j] = j
		}
		for i := 1; i <= len(a); i++ {
			prev := row[0]
			row[0] = i
			for j := 1; j <= len(b); j++ {
				cost := 1
				if a[i-1] == b[j-1] {
					cost = 0
				}
				prev, row[j] = row[j], min(row[j]+1, row[j-1]+1, prev+cost)
			}
		}
		return row[len(b)]
	}
	letters := "bilon"
	check := func(seed uint64, la, lb uint8) bool {
		r := rand.New(rand.NewPCG(seed, 3))
		word := func(n uint8) string {
			out := make([]byte, n%9)
			for i := range out {
				out[i] = letters[r.IntN(len(letters))]
			}
			return string(out)
		}
		a, b := word(la), word(lb)
		if r.IntN(2) == 0 && len(a) > 0 {
			// Near misses are rare by chance, so make some on purpose.
			b = a[:len(a)-1]
		}
		return oneEditApart(a, b) == (distance(a, b) == 1) && oneEditApart(a, b) == oneEditApart(b, a)
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 2000}); err != nil {
		t.Fatal(err)
	}
}

func TestHeadlineStemsAdversarialAmounts(t *testing.T) {
	t.Parallel()
	for _, headline := range []string{
		"$" + strings.Repeat("9", 5000) + "B", strings.Repeat("2 billion ", 2000), "2", "billion", "b", "$ B", "２b", "2\u0301b",
		"\u202e2b", "2 " + strings.Repeat("b", 4000), "0b", "00000m",
	} {
		_ = headlineStems(headline)
		_, q := storyTerms(headline)
		for word := range q {
			_ = baseNumber(word)
		}
	}
	if !headlineStems("Fine of 0b")["0b"] {
		t.Error("a zero amount is still an amount")
	}
}

func TestCompatibleQualifiers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b                 string
		compatible, oneSided bool
	}{
		{"Ferry approved", "Ferry approved", true, false},
		{"Ferry approved for 2027", "Ferry approved for 2027 season", true, false},
		{"$200M in chips recovered", "Over $200m worth of chips found", true, false},
		{"TikTok fined $2 bilion in Europe", "TikTok fined $2B by EU", true, false},
		{"Fine of $2bn upheld", "Fine of $2 billion upheld", true, false},
		{"Fine of £300m upheld", "Fine of £300M upheld", true, false},
		{"TikTok fined $2B", "TikTok fined $3B", false, false},
		{"Chip deal worth $200M", "Chip deal worth $2B", false, false},
		{"Ferry approved for 12th year", "Ferry approved for 12 years", false, false},
		{"Ferry approved for 2027", "Ferry approved for 2028", false, false},
		{"Ferry approved for 2027", "Ferry approved", true, true},
		{"Ferry approved", "Ferry not approved", false, false},
		{"Ferry won't run", "Ferry will run", false, false},
		{"Ferry without crew", "Ferry without crew", true, false},
	} {
		_, a := storyTerms(strings.NewReplacer("won't", "will not").Replace(tc.a))
		_, b := storyTerms(strings.NewReplacer("won't", "will not").Replace(tc.b))
		compatible, oneSided := compatibleQualifiers(a, b)
		if compatible != tc.compatible || compatible && oneSided != tc.oneSided {
			t.Errorf("%q / %q = %t %t, want %t %t", tc.a, tc.b, compatible, oneSided, tc.compatible, tc.oneSided)
		}
		if back, _ := compatibleQualifiers(b, a); back != compatible {
			t.Errorf("%q / %q is not symmetric", tc.a, tc.b)
		}
	}
}

// Property: a word used by more stories never weighs more, and every weight
// stays positive.
func TestStemRarityProperty(t *testing.T) {
	t.Parallel()
	check := func(counts []uint8) bool {
		var headlines []map[string]bool
		for i, n := range counts {
			for range int(n) % 50 {
				headlines = append(headlines, map[string]bool{fmt.Sprint("w", i): true})
			}
		}
		r := newStemRarity(headlines)
		for i, n := range counts {
			for j, m := range counts {
				a, b := r.weight(fmt.Sprint("w", i)), r.weight(fmt.Sprint("w", j))
				if a <= 0 || b <= 0 || int(n)%50 < int(m)%50 && a <= b {
					return false
				}
			}
		}
		return r.weight("unseen") > 0
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 200}); err != nil {
		t.Fatal(err)
	}
}

// Property: similarity is symmetric, within [0, 1], and 1 for a story
// compared with itself.
func TestStorySimilarityProperty(t *testing.T) {
	t.Parallel()
	check := func(a, b, bodyA, bodyB string) bool {
		ta, tb, ba, bb := headlineStems(a), headlineStems(b), headlineStems(bodyA), headlineStems(bodyB)
		r := storyRarity{newStemRarity([]map[string]bool{ta, tb}), newStemRarity([]map[string]bool{ba, bb})}
		forward, back := r.storySimilarity(ta, ba, tb, bb), r.storySimilarity(tb, bb, ta, ba)
		headline, shared := r.headlines.headlineSimilarity(ta, tb)
		headlineBack, sharedBack := r.headlines.headlineSimilarity(tb, ta)
		if math.Abs(forward-back) > 1e-9 || forward < 0 || forward > 1+1e-9 ||
			math.Abs(headline-headlineBack) > 1e-9 || shared != sharedBack || headline < 0 || headline > 1+1e-9 {
			return false
		}
		if len(ta)+len(ba) > 0 && math.Abs(r.storySimilarity(ta, ba, ta, ba)-1) > 1e-9 {
			return false
		}
		return true
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 300}); err != nil {
		t.Fatal(err)
	}
	r := storyRarity{newStemRarity(nil), newStemRarity(nil)}
	if got := r.storySimilarity(nil, nil, headlineStems("ferry"), nil); got != 0 {
		t.Fatalf("empty story similarity %v", got)
	}
}

// A shared headline says more than a shared summary of the same size.
func TestStorySimilarityFavoursHeadlines(t *testing.T) {
	t.Parallel()
	title, otherTitle := headlineStems("Harbor ferry approved"), headlineStems("Mayor resigns suddenly")
	body, otherBody := headlineStems("council budget roads"), headlineStems("storm floods coast")
	r := storyRarity{newStemRarity([]map[string]bool{title, otherTitle}), newStemRarity([]map[string]bool{body, otherBody})}
	sharedHeadline := r.storySimilarity(title, body, title, otherBody)
	sharedSummary := r.storySimilarity(title, body, otherTitle, body)
	if sharedHeadline <= sharedSummary {
		t.Fatalf("shared headline %.3f, shared summary %.3f", sharedHeadline, sharedSummary)
	}
}

// groupingStory is one story in the cross-publisher fixture.
type groupingStory struct {
	feed, key, title, body string
	age                    time.Duration
}

// Background stories give the shelf realistic word frequencies: common
// words like "Trump", "court" or "says" appear in many headlines.
var groupingBackground = []groupingStory{
	{"wire", "bg1", "Trump says tariffs on steel will stay in place", "The president told reporters the steel tariffs would remain while talks continue with trading partners in the coming weeks.", 0},
	{"wire", "bg2", "Supreme Court weighs limits on federal agency rules", "The justices heard arguments on how much deference courts owe federal agencies that write regulations for industry.", 0},
	{"wire", "bg3", "Senate passes stopgap bill to keep government open", "Senators approved a short-term spending measure late on Thursday, sending it to the House before the weekend deadline.", 0},
	{"daily", "bg4", "Trump administration expands court fight over tariffs", "Government lawyers asked an appeals court to pause a ruling against the tariffs while the case continues.", 0},
	{"daily", "bg5", "Court says state must redraw congressional map", "A federal court ruled that the state legislature must redraw its congressional districts before the next election.", 0},
	{"daily", "bg6", "Trump hosts summit leaders at Florida resort", "World leaders gathered at the president's resort in Florida for two days of talks on trade, energy and security.", 0},
	{"herald", "bg7", "Storm brings flooding to coastal towns", "Heavy rain and high tides flooded streets in several coastal towns, and officials opened shelters for displaced residents.", 0},
	{"herald", "bg8", "City council approves new budget after long debate", "The council voted to approve the budget after a long debate over police funding and road repairs across the city.", 0},
	{"herald", "bg9", "Police say suspect arrested after downtown shooting", "Officers arrested a man suspected in a downtown shooting that injured two people late on Saturday night, police said.", 0},
	{"courier", "bg10", "New study says coffee may protect the heart", "Researchers following thousands of adults found that moderate coffee drinkers had a lower risk of heart disease.", 0},
	{"courier", "bg11", "Trump says he will meet China's leader next month", "The president said he planned to meet the Chinese leader next month to discuss trade and technology exports.", 0},
	{"courier", "bg12", "Federal judge blocks state law on social media", "A federal judge blocked a state law that would have required social media companies to verify the ages of users.", 0},
}

const (
	velasquezA = "Prosecutors in Hennepin County charged a federal border agent with second-degree murder on Tuesday over the shooting of protester Dana Velasquez in Minneapolis last month."
	velasquezB = "A federal immigration officer has been charged with murder over the death of protester Dana Velasquez, Hennepin County prosecutors said, weeks after the Minneapolis shooting."
	velasquezC = "Officials said the agent charged with murder in the death of Dana Velasquez had not surrendered, as Hennepin County prosecutors sought a warrant for his arrest in Minneapolis."
)

// groupingFixture applies the background and the given stories, one fetch
// per feed in the order given, and returns story ids by key.
func groupingFixture(t *testing.T, stories ...groupingStory) (*Store, map[string]int64) {
	t.Helper()
	s := testStore(t)
	now := time.Now()
	feeds := map[string]Feed{}
	batches := map[string][]Entry{}
	var order []string
	for _, story := range append(slices.Clone(groupingBackground), stories...) {
		if _, ok := feeds[story.feed]; !ok {
			feeds[story.feed] = recommendationSource(t, s, 2, story.feed, false)
			tasteExec(t, s, "UPDATE feeds SET url=? WHERE id=?", "https://"+story.feed+".example/feed", feeds[story.feed].ID)
			order = append(order, story.feed)
		}
		batches[story.feed] = append(batches[story.feed], Entry{Key: story.key, Title: story.title, Body: story.body,
			URL: "https://" + story.feed + ".example/" + story.key, Published: now.Add(-time.Hour - story.age).Unix()})
	}
	for _, name := range order {
		applyRepeatStories(t, s, feeds[name], batches[name]...)
	}
	ids := map[string]int64{}
	for _, name := range order {
		for _, e := range batches[name] {
			ids[e.Key] = repeatID(t, s, feeds[name], e.Key)
		}
	}
	return s, ids
}

func storyGroupOf(t *testing.T, s *Store, id int64) int64 {
	t.Helper()
	var anchor int64
	if err := s.DB.QueryRow("SELECT coalesce((SELECT anchor_id FROM story_variants WHERE entry_id=?),?)", id, id).Scan(&anchor); err != nil {
		t.Fatal(err)
	}
	return anchor
}

func TestStoryGroupingMatchesDifferentlyWordedCoverage(t *testing.T) {
	t.Parallel()
	s, ids := groupingFixture(t,
		groupingStory{"wire", "v1", "Border agent charged with murder in killing of Dana Velasquez", velasquezA, 3 * time.Hour},
		groupingStory{"daily", "v2", "Federal immigration officer faces murder charge over Velasquez shooting", velasquezB, 2 * time.Hour},
		groupingStory{"herald", "v3", "Minneapolis waits for agent charged in Velasquez death to surrender", velasquezC, time.Hour},
	)
	anchor := storyGroupOf(t, s, ids["v1"])
	for _, key := range []string{"v2", "v3"} {
		if got := storyGroupOf(t, s, ids[key]); got != anchor {
			t.Errorf("%s was not grouped with the first report (group %d, want %d)", key, got, anchor)
		}
	}
	for i := range groupingBackground {
		key := groupingBackground[i].key
		if storyGroupOf(t, s, ids[key]) != ids[key] {
			t.Errorf("background story %s joined a group", key)
		}
	}
}

// Publishers write amounts differently: "$2 billion" in one headline is
// "$2B" in another, even with a typo in the first. Reported 2026-12-17.
func TestStoryGroupingMatchesAmountsWrittenDifferently(t *testing.T) {
	t.Parallel()
	// Without a name in common, only the amount brings the second pair together.
	for _, who := range []string{"TikTok", "Video app"} {
		s, ids := groupingFixture(t,
			groupingStory{"bleeping", "a", who + " fined $2 bilion in Europe over addictive design", "The European Commission has fined " + who + " a record €1.91 billion (approximately $2 billion) for breaching the EU's Digital Services Act (DSA) by", 2 * time.Hour},
			groupingStory{"techcrunch", "b", who + " fined $2B by EU over harmful impact of its ‘addictive design’", "Regulators are demanding changes to features such as infinite scrolling and autoplay, which lead to \"excessive and compulsive use of its service,\" the", time.Hour},
		)
		if storyGroupOf(t, s, ids["b"]) != storyGroupOf(t, s, ids["a"]) {
			t.Errorf("%s: coverage of one fine, given as $2 bilion and $2B, was not grouped", who)
		}
	}
}

// Headlines that share only inflected forms of their words still meet:
// candidates are found by stem, not only by exact word.
func TestStoryGroupingMatchesInflectedHeadlines(t *testing.T) {
	t.Parallel()
	s, ids := groupingFixture(t,
		groupingStory{"wire", "a", "Ferries halted as dockworkers picket harbors", "Dockworkers picketing the harbors halted every ferry crossing on Monday morning, stranding commuters on both sides of the strait.", 2 * time.Hour},
		groupingStory{"daily", "b", "Dockworker pickets halt ferry crossings at harbor", "Picketing dockworkers halted ferry crossings at the harbor on Monday, stranding commuters across the strait for most of the morning.", time.Hour},
	)
	if storyGroupOf(t, s, ids["b"]) != storyGroupOf(t, s, ids["a"]) {
		t.Fatal("inflected coverage was not grouped")
	}
}

func TestStoryGroupingKeepsRelatedButDifferentStoriesApart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		a, b groupingStory
	}{
		{"same deal partner, different deals",
			groupingStory{"wire", "a", "US signs trade deals with Vietnam and India at summit", "The United States signed separate trade agreements with Vietnam and India on the sidelines of the summit, cutting tariffs on electronics and farm goods.", 2 * time.Hour},
			groupingStory{"daily", "b", "EU and India sign landmark trade deal", "The European Union and India concluded a free trade agreement after nearly two decades of negotiations, covering cars, wine and services.", time.Hour}},
		{"same commission, different decisions",
			groupingStory{"wire", "a", "Harbor commission greenlights electric ferry service following public vote", "At Tuesday's meeting the harbor commission approved the electric ferry service across the bay after the last public consultation.", 2 * time.Hour},
			groupingStory{"daily", "b", "Harbor commission awards contract for electric ferry terminal repairs", "The harbor commission voted to replace the docks near the electric ferry terminal just before the winter repair season begins.", time.Hour}},
		{"same court, different cases",
			groupingStory{"wire", "a", "Supreme Court agrees to hear appeal in Carroll defamation case", "The justices agreed to hear the president's appeal of the verdict won by the writer, setting arguments for the spring term.", 2 * time.Hour},
			groupingStory{"daily", "b", "Supreme Court won't intervene in lawsuit over state athlete rules", "The justices declined to take up a challenge to the state's rules on transgender athletes in school sports.", time.Hour}},
		{"same country, different releases",
			groupingStory{"wire", "a", "Cuba announces pardons for 709 prisoners ahead of Christmas", "Cuba's government said it would pardon 709 prisoners before Christmas, including elderly inmates and young offenders.", 2 * time.Hour},
			groupingStory{"daily", "b", "Venezuela announces pardon for more than 1,000 political prisoners", "Venezuela's government said more than 1,000 political prisoners would be released under a presidential pardon announced on Sunday.", time.Hour}},
		{"a number only one headline gives, without summaries",
			groupingStory{"wire", "a", "Harbor commission approves electric ferry service after public consultation", "", 2 * time.Hour},
			groupingStory{"daily", "b", "Harbor commission approves electric ferry service after public consultation for 2031", "", time.Hour}},
		{"negation",
			groupingStory{"wire", "a", "Harbor commission approves electric ferry service after consultation", "The harbor commission approved the electric ferry service across the bay after a public consultation on Tuesday night.", 2 * time.Hour},
			groupingStory{"daily", "b", "Harbor commission does not approve electric ferry service after consultation", "The harbor commission approved the electric ferry service across the bay after a public consultation on Tuesday night.", time.Hour}},
		{"same company, fines of different sizes",
			groupingStory{"wire", "a", "TikTok fined $2B in Europe over addictive design", "The European Commission fined TikTok a record sum for breaching the Digital Services Act with its addictive design.", 2 * time.Hour},
			groupingStory{"daily", "b", "TikTok fined $500M in Europe over addictive design", "The European Commission fined TikTok a record sum for breaching the Digital Services Act with its addictive design.", time.Hour}},
		{"outside the repeat window",
			groupingStory{"wire", "a", "Border agent charged with murder in killing of Dana Velasquez", velasquezA, 4 * 24 * time.Hour},
			groupingStory{"daily", "b", "Federal immigration officer faces murder charge over Velasquez shooting", velasquezB, time.Hour}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, ids := groupingFixture(t, tc.a, tc.b)
			if storyGroupOf(t, s, ids["b"]) == storyGroupOf(t, s, ids["a"]) {
				t.Fatalf("%q was grouped with %q", tc.b.title, tc.a.title)
			}
		})
	}
}

// A newcomer that strongly matches a later member joins the group if it is
// still near the first story, and a story that only resembles a member
// does not drag the group onto another subject.
func TestStoryGroupingJoinsThroughMembersWithoutDrifting(t *testing.T) {
	t.Parallel()
	s, ids := groupingFixture(t, peacekeeperStories...)
	anchor := storyGroupOf(t, s, ids["first"])
	if storyGroupOf(t, s, ids["second"]) != anchor || storyGroupOf(t, s, ids["third"]) != anchor {
		t.Fatalf("coverage split: %d %d %d", anchor, storyGroupOf(t, s, ids["second"]), storyGroupOf(t, s, ids["third"]))
	}
	if storyGroupOf(t, s, ids["drift"]) == anchor {
		t.Fatal("a story resembling only a member joined the group")
	}
}

// peacekeeperStories are three reports of one event from different
// publishers, the third worded much like the second, and a fourth story that
// shares the third's wording but is about something else.
var peacekeeperStories = func() []groupingStory {
	first := groupingStory{"wire", "first", "UN peacekeepers killed as shelling hits post in southern Lebanon", "Two United Nations peacekeepers were killed when shells struck their post in southern Lebanon on Monday, the UN mission said.", 4 * time.Hour}
	second := groupingStory{"daily", "second", "Military says it inadvertently fired on UN post, killing peacekeepers in southern Lebanon", "The military said it had inadvertently fired on a United Nations post in southern Lebanon, killing two peacekeepers, and opened an inquiry.", 3 * time.Hour}
	third := groupingStory{"herald", "third", "Military admits inadvertently firing on UN post, opens inquiry", "The military admitted it inadvertently fired on the United Nations post and said an inquiry into the shelling that killed two peacekeepers was under way.", 2 * time.Hour}
	drift := groupingStory{"courier", "drift", "Military opens inquiry into inadvertently firing on fishing boat", "The navy said it inadvertently fired on a fishing boat off the coast and opened an inquiry into the incident, which injured no one.", time.Hour}
	return []groupingStory{first, second, third, drift}
}()

// Words most of a feed's summaries share are boilerplate: two stories
// whose summaries share only that, and whose headlines share little, stay
// apart however small the shelf.
func TestStoryGroupingIgnoresSummaryBoilerplate(t *testing.T) {
	t.Parallel()
	boilerplate := "This story first appeared on the Harbor Bulletin. Read the full report on our website and share it with your neighbors. Comments are open to subscribers."
	var stories []groupingStory
	for i, title := range []string{"Harbor ferry winter schedule", "Harbor library winter hours", "Harbor school winter break dates", "Harbor market winter stalls", "Harbor rink winter opening", "Harbor pool winter closure"} {
		feed := "bulletin-east"
		if i%2 == 1 {
			feed = "bulletin-west"
		}
		stories = append(stories, groupingStory{feed, fmt.Sprint("b", i), title, boilerplate, time.Duration(i+1) * time.Hour})
	}
	s, ids := groupingFixture(t, stories...)
	seen := map[int64]string{}
	for i := range stories {
		key := fmt.Sprint("b", i)
		group := storyGroupOf(t, s, ids[key])
		if other, ok := seen[group]; ok {
			t.Fatalf("%s grouped with %s on boilerplate", key, other)
		}
		seen[group] = key
	}
}

func TestDropSummaryBoilerplate(t *testing.T) {
	t.Parallel()
	story := func(feed int64, body string) repeatCandidate {
		return repeatCandidate{feed: feed, bodyStems: headlineStems(body)}
	}
	stories := []repeatCandidate{
		story(1, "ferry delayed by storm appeared first on bulletin"),
		story(1, "library reopens appeared first on bulletin"),
		story(1, "market hours change appeared first on bulletin"),
		story(2, "ferry delayed by storm appeared first on bulletin"),
		story(2, "library reopens appeared first on bulletin"),
	}
	dropSummaryBoilerplate(stories)
	for _, word := range []string{"appear", "first", "bulletin"} {
		if stories[0].bodyStems[word] {
			t.Errorf("boilerplate %q kept in a feed with enough stories", word)
		}
		if !stories[3].bodyStems[word] {
			t.Errorf("%q dropped from a feed with too few stories to tell", word)
		}
	}
	if !stories[0].bodyStems["ferry"] || !stories[1].bodyStems["library"] {
		t.Error("story words were dropped")
	}
}

// Regrouping the whole shelf in one pass, as an upgrade does, finds the
// same groups as refreshes one feed at a time.
func TestStoryGroupingRegroupMatchesRefresh(t *testing.T) {
	t.Parallel()
	s, ids := groupingFixture(t, peacekeeperStories...)
	if _, err := s.DB.Exec("DELETE FROM story_variants"); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := regroupRecentStories(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	anchor := storyGroupOf(t, s, ids["first"])
	if storyGroupOf(t, s, ids["second"]) != anchor || storyGroupOf(t, s, ids["third"]) != anchor {
		t.Fatal("one-pass regroup split the coverage")
	}
	if storyGroupOf(t, s, ids["drift"]) == anchor {
		t.Fatal("one-pass regroup let a group drift")
	}
}

// Feed text is untrusted: hostile headlines and summaries must not break
// grouping or the refresh that runs it.
func TestStoryGroupingAdversarialText(t *testing.T) {
	t.Parallel()
	huge := strings.Repeat("Velasquez murder charge agent ", 2000)
	stories := []groupingStory{
		{"wire", "huge", huge, huge, 2 * time.Hour},
		{"daily", "huge2", huge, huge, time.Hour},
		{"herald", "empty", "", "", time.Hour},
		{"courier", "punct", "!!! ??? ...", "— — —", time.Hour},
		{"wire", "control", "Velasquez\x00charge\u202eagent\u200b", "\x07\x1b[31m", time.Hour},
		{"daily", "marks", "Ве́ласкес обвинение 橋の工事 n't 's ’s", "n't n't 's", time.Hour},
		{"herald", "numbers", "9999999999999999999999 1e400 NaN -0", "0x41 ½ ٣", time.Hour},
	}
	s, ids := groupingFixture(t, stories...)
	for key, id := range ids {
		if storyGroupOf(t, s, id) <= 0 {
			t.Errorf("%s has no group", key)
		}
	}
}

func BenchmarkMatchStoryVersions(b *testing.B) {
	s := testStore(b)
	now := time.Now().Unix()
	var feeds []Feed
	for i := range 8 {
		f := Feed{URL: fmt.Sprintf("https://bench%d.example.org/feed", i), Title: fmt.Sprint("bench", i)}
		if err := s.Subscribe(b.Context(), 2, []Feed{f}, false); err != nil {
			b.Fatal(err)
		}
		if err := s.DB.QueryRow("SELECT id FROM feeds WHERE url=?", f.URL).Scan(&f.ID); err != nil {
			b.Fatal(err)
		}
		feeds = append(feeds, f)
	}
	words := strings.Fields("harbor ferry court senate trump storm council police study judge tariff summit election budget river bridge school hospital union strike vote")
	for i, f := range feeds {
		var entries []Entry
		for j := range 250 {
			title := fmt.Sprintf("%s %s %s %s report %d", words[(i+j)%len(words)], words[(j*3)%len(words)], words[(j*7)%len(words)], words[(i*5+j)%len(words)], j)
			entries = append(entries, Entry{Key: fmt.Sprint(j), Title: title, Body: strings.Repeat(title+" ", 8), URL: fmt.Sprintf("https://bench%d.example.org/%d", i, j), Published: now - int64(j*60)})
		}
		if err := s.ApplyFetch(b.Context(), f, FetchResult{Feed: ParsedFeed{Title: f.Title, Entries: entries}}); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for b.Loop() {
		tx, err := s.DB.BeginTx(b.Context(), nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := regroupRecentStories(b.Context(), tx); err != nil {
			b.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	}
}
