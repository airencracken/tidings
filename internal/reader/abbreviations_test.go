// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

func TestSpelledOut(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"Sales of electric vehicles (EVs) rose.":                            "EV=electric vehicle",
		"The Federal Communications Commission (FCC) met.":                  "FCC=federal communication commission",
		"A free-trade agreement (FTA) was signed":                           "FTA=free trade agreement",
		"The driver's knowledge test (DKT) is new":                          "DKT=driver knowledge test",
		"It uses the Internet of Things (IoT).":                             "IoT=internet of thing",
		"NASA's SLS (Space Launch System) flew":                             "SLS=space launch system",
		"The FCC (the Federal Communications Commission) met":               "FCC=federal communication commission",
		"She lives in the city (NYC) and likes it (OK)":                     "",
		"They bought it. Electric. Vehicles (EV)":                           "",
		"An apple (A) and a pear (PEAR)":                                    "",
		"Everyone wants the (THE) last word (LW)":                           "LW=last word",
		"Text without any":                                                  "",
		"Electric vehicles (EV) and extended validation (EV) certificates.": "EV=electric vehicle EV=extended validation",
	} {
		var got []string
		for _, a := range spelledOut(text) {
			got = append(got, a.Short+"="+a.Words)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestInCapitals(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text, short string
		want        bool
	}{
		{"Why it matters to us", "IT", false}, {"The IT department wrote back", "IT", true}, {"US and UK sign", "US", true},
		{"Tell us who did it", "WHO", false}, {"What the WHO says about flu", "WHO", true}, {"WHO WILL PAY FOR IT ALL", "WHO", false},
		{"WHO WILL PAY FOR IT ALL", "IT", false}, {"A rat in the kitchen", "RAT", false}, {"New RAT found in an app", "RAT", true},
		{"AI", "AI", true}, {"OpenAI and FAIR", "AI", false}, {"Two AIs talk", "AI", true}, {"The AI’s answer", "AI", true}, {"AIsle seats for all", "AI", false},
		{"Éclair AIé", "AI", false}, {"OpenAI has a new AI model", "AI", true}, {"", "AI", false},
	} {
		if got := inCapitals(c.text, c.short); got != c.want {
			t.Errorf("%q in %q: %v", c.short, c.text, got)
		}
	}
}

func TestAgreedAbbreviations(t *testing.T) {
	t.Parallel()
	sites := func(names ...string) map[string]bool {
		out := map[string]bool{}
		for _, name := range names {
			out[name] = true
		}
		return out
	}
	name := func(short, phrase string) abbreviation { return abbreviation{short, nameKey(phrase), phrase} }
	got := agreedAbbreviations(map[abbreviation]map[string]bool{
		name("EV", "electric vehicle"): sites("a"), name("EV", "Electric Vehicles"): sites("b", "c"), name("EV", "electric-vehicle"): sites("a"),
		name("EV", "extended validation"):    sites("d"),
		name("CA", "certificate authority"):  sites("a", "b"),
		name("CA", "certificate authority "): sites("a"),
		name("CA", "conservation area"):      sites("c", "d"),
		name("OTA", "over the air"):          sites("a"),
	})
	if len(got) != 1 || got[0].Short != "EV" || got[0].Phrase != "Electric Vehicles" {
		t.Errorf("%+v", got)
	}
}

// Feed text can be anything. Reading it stays quick and within its limits.
func TestSpelledOutHostileText(t *testing.T) {
	t.Parallel()
	started := time.Now()
	for _, text := range []string{
		strings.Repeat("(", 1<<20), strings.Repeat("(AB)", 1<<18), strings.Repeat("a b (AB) ", 1<<17), "a " + strings.Repeat("b-", 1<<19) + " (AB)",
		"AB (" + strings.Repeat("a b ", 1<<18) + ")", strings.Repeat("A", 1<<20), strings.Repeat("\xff(AB) ", 1<<17), strings.Repeat("ab’s ", 1<<17), "x\x00y (XY)",
	} {
		if got := spelledOut(text); len(got) > spelledMost {
			t.Errorf("%d from one story", len(got))
		}
		inCapitals(text, "AB")
	}
	// It takes about half a second. The limit leaves room for a busy computer,
	// but work that grows with the square of the text would go far over it.
	if took := time.Since(started); took > 30*time.Second {
		t.Errorf("took %v", took)
	}
}

func FuzzSpelledOut(f *testing.F) {
	for _, text := range []string{"electric vehicles (EVs)", "SLS (Space Launch System)", "((((", "(AB) a b (AB)", "\xffa b (AB)", "é è (ÉÈ)", "a-b-c (ABC)"} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		found := spelledOut(text)
		if len(found) > spelledMost {
			t.Fatal("too many")
		}
		for _, a := range found {
			if len(a.Short) < 2 || len(a.Short) > 8 || len(a.Words) < 3 || len(a.Words) > 100 || len(a.Phrase) > 100 || !strings.Contains(text, a.Short) {
				t.Errorf("%+v from %q", a, text)
			}
			inCapitals(text, a.Short)
		}
	})
}

// The full name leads to the short one, and the other way around.
func TestOtherFormsGoBothWays(t *testing.T) {
	t.Parallel()
	check := func(a, b, c uint8) bool {
		words := []string{"alpha", "bravo", "cobalt", "delta", "echo", "foxtrot", "golf"}
		phrase := words[int(a)%7] + " " + words[int(b)%7] + " " + words[int(c)%7]
		found := spelledOut("The " + phrase + " (" + strings.ToUpper(string([]byte{words[int(a)%7][0], words[int(b)%7][0], words[int(c)%7][0]})) + ") is here")
		if len(found) != 1 {
			return false
		}
		short, long := otherForms(found, phrase+"s"), otherForms(found, strings.ToLower(found[0].Short)+"s")
		return len(short) == 1 && short[0] == otherForm{Shown: found[0].Short} && len(long) == 1 && long[0].Words == phrase && otherForms(found, phrase+" club") == nil
	}
	if err := quick.Check(check, nil); err != nil {
		t.Error(err)
	}
}

func siteFeed(t *testing.T, s *Store, uid int64, site string, household bool) Feed {
	t.Helper()
	f := Feed{URL: "https://" + site + "-example.org/feed", Title: site}
	if err := s.Subscribe(t.Context(), uid, []Feed{f}, household); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow("SELECT id FROM feeds WHERE url=?", f.URL).Scan(&f.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

func sourceStory(t *testing.T, s *Store, feed Feed, owner any, title, body string) int64 {
	t.Helper()
	var id int64
	if err := s.DB.QueryRow("INSERT INTO entries(feed_id,key,title,url,body,published,import_owner) SELECT ?,count(*)||'-'||?,?,?||count(*),?,?-count(*),? FROM entries RETURNING id",
		feed.ID, title, title, "https://"+feed.Title+"-example.org/", body, time.Now().Unix()-60, owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func knownShort(t *testing.T, h *harness, uid int64) string {
	t.Helper()
	if err := h.app.learnMutes(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	known, err := knownAbbreviations(t.Context(), h.store.DB, uid)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range known {
		out = append(out, a.Short)
	}
	return strings.Join(out, " ")
}

// What a member learns comes only from what they can read themselves.
func TestAbbreviationsStayWithTheirReaders(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	const spelled = "The electric vehicle (EV) is here."
	one, two, theirs := siteFeed(t, s, 2, "one", false), siteFeed(t, s, 2, "two", false), siteFeed(t, s, 3, "theirs", false)
	house := siteFeed(t, s, 1, "house", true)
	if err := s.Subscribe(t.Context(), 3, []Feed{{URL: one.URL}}, false); err != nil {
		t.Fatal(err)
	}
	sourceStory(t, s, one, nil, "A", spelled)
	sourceStory(t, s, one, nil, "B", spelled)
	sourceStory(t, s, two, 2, "Imported", spelled)
	if got := knownShort(t, h, 2); got != "" {
		t.Errorf("one source or an import taught %q", got)
	}
	sourceStory(t, s, theirs, nil, "C", spelled)
	if a, b := knownShort(t, h, 2), knownShort(t, h, 3); a != "" || b != "EV" {
		t.Errorf("learned %q and %q", a, b)
	}
	sourceStory(t, s, house, nil, "D", spelled)
	if got := knownShort(t, h, 2); got != "" {
		t.Errorf("learned %q from a household table they are not at", got)
	}
	tasteExec(t, s, "UPDATE users SET group_optin=1 WHERE id=2")
	if got := knownShort(t, h, 2); got != "EV" {
		t.Errorf("the household's source taught %q", got)
	}
	// Two meanings with that support cancel each other.
	sourceStory(t, s, one, nil, "E", "An extended validation (EV) certificate")
	sourceStory(t, s, house, nil, "F", "An extended validation (EV) certificate")
	if a, b := knownShort(t, h, 2), knownShort(t, h, 3); a != "" || b != "EV" {
		t.Errorf("with two meanings: %q and %q", a, b)
	}
	// Leaving a source takes back what it taught.
	tasteExec(t, s, "DELETE FROM subscriptions WHERE user_id=3 AND feed_id=?", theirs.ID)
	if got := knownShort(t, h, 3); got != "" {
		t.Errorf("still knows %q", got)
	}
}

func TestAbbreviationsMatchInterestsAndMutes(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	one, two := siteFeed(t, s, 2, "one", false), siteFeed(t, s, 2, "two", false)
	tasteExec(t, s, "INSERT INTO saved_interests(user_id,phrase) VALUES(2,'electric vehicles'),(2,'FCC')")
	// Muted before anything is known, and after.
	if err := s.muteTopic(t.Context(), 2, "world health organization", "World Health Organization"); err != nil {
		t.Fatal(err)
	}
	for _, feed := range []Feed{one, two} {
		sourceStory(t, s, feed, nil, "Notes from "+feed.Title, "Electric vehicles (EVs), the Federal Communications Commission (FCC), the World Health Organization (WHO) and artificial intelligence (AI).")
	}
	if got := knownShort(t, h, 2); got != "AI EV FCC WHO" {
		t.Fatal(got)
	}
	if err := s.muteTopic(t.Context(), 2, "ai", "AI"); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Cheaper EVs are coming", "The federal communications commission meets", "What the WHO says about sleep", "Who says sleep matters", "Artificial intelligence at the zoo", "Nothing much today"} {
		feed := one
		if strings.Contains(title, "federal") {
			feed = two
		}
		sourceStory(t, s, feed, nil, title, "Plain text.")
	}
	var shown []string
	for _, e := range entries(t, s, 2, "all") {
		shown = append(shown, e.Title)
	}
	slices.Sort(shown)
	if want := []string{"Cheaper EVs are coming", "Notes from one", "Notes from two", "Nothing much today", "The federal communications commission meets", "Who says sleep matters"}; !slices.Equal(shown, want) {
		t.Errorf("shelf: %q", shown)
	}
	// Two stories from a source at most, so these don't take the places.
	tasteExec(t, s, "INSERT INTO states(user_id,entry_id,read) SELECT 2,id,1 FROM entries WHERE title LIKE 'Notes%'")
	look, err := h.app.lookStories(t.Context(), 2, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, story := range look.Stories {
		reasons[story.Title] = story.RecommendationReason
	}
	if got := reasons["Cheaper EVs are coming"]; got != "Mentions “EV”, short for “electric vehicles”, in the headline" {
		t.Errorf("%q", got)
	}
	if got := reasons["The federal communications commission meets"]; got != "Mentions “Federal Communications Commission”, the full name of “FCC”, in the headline" {
		t.Errorf("%q", got)
	}
	old, err := s.recommendations(t.Context(), 2, Filter{View: interestView}, time.Now())
	if err != nil || !slices.ContainsFunc(old, func(e Entry) bool {
		return e.RecommendationReason == "Matches “EV”, short for “electric vehicles”, in the headline"
	}) {
		t.Errorf("%+v %v", old, err)
	}
	mutes, err := s.topicMutes(t.Context(), 2)
	if err != nil || !mutes.hide("What the WHO says", "", "") || mutes.hide("Who says so", "", "") || !mutes.hide("Artificial intelligence for all", "", "") {
		t.Errorf("stories from elsewhere: %+v %v", mutes, err)
	}
	if page := h.request(2, "GET", lookPath, nil).Body.String(); !strings.Contains(page, "also “WHO”") || !strings.Contains(page, "also “artificial intelligence”") {
		t.Error("the page doesn't say which other names it knows")
	}
}

func TestAbbreviationsAreReadOnceAndKeptWithinLimits(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	feed := siteFeed(t, s, 2, "one", false)
	for i := range sourceAbbreviations/spelledMost + 5 {
		var body strings.Builder
		for j := range spelledMost + 3 {
			n := i*20 + j
			a, b := string(rune('a'+n%26)), string(rune('a'+n/26%26))
			c := string(rune('a' + n/676))
			fmt.Fprintf(&body, "The %sx %sx %sx (%s) here. ", a, b, c, strings.ToUpper(a+b+c))
		}
		sourceStory(t, s, feed, nil, "Story", body.String())
	}
	if err := h.app.readAbbreviations(t.Context()); err != nil {
		t.Fatal(err)
	}
	var kept int
	var last, newest int64
	if err := s.DB.QueryRow("SELECT count(*),max(seen),(SELECT max(id) FROM entries) FROM abbreviations").Scan(&kept, &last, &newest); err != nil || kept != sourceAbbreviations || last != newest || h.app.abbreviationsRead != newest {
		t.Errorf("kept %d, last %d, newest %d, read %d: %v", kept, last, newest, h.app.abbreviationsRead, err)
	}
	tasteExec(t, s, "DELETE FROM abbreviations")
	if err := h.app.readAbbreviations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM abbreviations").Scan(&kept); err != nil || kept != 0 {
		t.Errorf("read the same stories again: %d %v", kept, err)
	}
}

func TestLearnAbbreviationsIsAtomic(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	for _, site := range []string{"one", "two"} {
		sourceStory(t, s, siteFeed(t, s, 2, site, false), nil, "A", "The electric vehicle (EV) is here.")
	}
	if err := s.muteTopic(t.Context(), 2, "ev", "EV"); err != nil {
		t.Fatal(err)
	}
	tasteExec(t, s, "CREATE TRIGGER stop BEFORE UPDATE ON muted_topics BEGIN SELECT RAISE(ABORT,'no'); END")
	if err := h.app.learnMutes(t.Context(), time.Now()); err == nil {
		t.Fatal("no error")
	}
	if known, err := knownAbbreviations(t.Context(), s.DB, 2); err != nil || len(known) != 0 {
		t.Errorf("kept half of it: %v %v", known, err)
	}
	tasteExec(t, s, "DROP TRIGGER stop")
	if got := knownShort(t, h, 2); got != "EV" {
		t.Error(got)
	}
}
