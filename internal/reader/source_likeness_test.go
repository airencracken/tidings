// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// likeWorld follows real directory sources for member 2.
func likeWorld(t *testing.T, titles ...string) *harness {
	t.Helper()
	h := webHarness(t)
	for _, title := range titles {
		i := slices.IndexFunc(h.app.Catalog, func(s Suggestion) bool { return s.Title == title })
		if i < 0 {
			t.Fatalf("%s is not in the directory", title)
		}
		tasteExec(t, h.store, "INSERT INTO feeds(url,title) VALUES(?,?)", h.app.Catalog[i].URL, title)
		tasteExec(t, h.store, "INSERT INTO subscriptions(user_id,feed_id) SELECT 2,id FROM feeds WHERE title=?", title)
	}
	return h
}

func cards(t *testing.T, h *harness, uid int64) []string {
	t.Helper()
	w := h.request(uid, http.MethodGet, "/discover?language=English", nil)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	return strings.Split(w.Body.String(), `class="paper finder-card"`)[1:]
}

func TestDiscoverComparesWithTheClosestSources(t *testing.T) {
	t.Parallel()
	h := likeWorld(t, "Krebs on Security", "BleepingComputer", "Tokyo Cheapo", "Phoronix")
	page := cards(t, h, 2)
	all := strings.Join(page, "")
	for _, want := range []string{"Close to Krebs on Security", "Close to Tokyo Cheapo", "Close to Phoronix"} {
		if !strings.Contains(strings.ReplaceAll(all, "Close to BleepingComputer and Krebs on Security", "Close to Krebs on Security"), want) {
			t.Errorf("no suggestion says %q", want)
		}
	}
	// The first few are not all for the same one of their sources.
	reasons := map[string]bool{}
	for _, card := range page[:6] {
		_, reason, _ := strings.Cut(card, "Close to ")
		reason, _, _ = strings.Cut(reason, "<")
		first, _, _ := strings.Cut(reason, " and ")
		reasons[first] = true
	}
	if len(reasons) < 3 {
		t.Errorf("the first six are for %v", reasons)
	}
	if strings.Contains(strings.Join(cards(t, h, 3), ""), "Close to Krebs") {
		t.Error("another member's sources were used")
	}
}

func TestDiscoverLeavesOutSourcesMostlySkipped(t *testing.T) {
	t.Parallel()
	h := likeWorld(t, "Krebs on Security", "Tokyo Cheapo")
	now := time.Now()
	for i := range likeLeast {
		tasteExec(t, h.store, "INSERT INTO entries(feed_id,key,title,url,body,published) SELECT id,?,?,?,'',? FROM feeds WHERE title='Tokyo Cheapo'",
			fmt.Sprint(i), fmt.Sprintf("Day trip %d", i), fmt.Sprintf("https://cheapo.example/%d", i), now.Add(-time.Hour).Unix())
	}
	mine := func() (names []string) {
		set, err := h.app.profiles(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		all, err := h.app.readerSources(t.Context(), 2, set.places, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range all {
			names = append(names, r.Title)
		}
		return names
	}
	both := []string{"Krebs on Security", "Tokyo Cheapo"}
	if got := mine(); !slices.Equal(got, both) {
		t.Fatalf("%q", got)
	}
	// Someone else's skips change nothing.
	tasteExec(t, h.store, "INSERT INTO states(user_id,entry_id,skipped) SELECT 3,id,1 FROM entries")
	if got := mine(); !slices.Equal(got, both) {
		t.Errorf("another member's skips left %q", got)
	}
	tasteExec(t, h.store, "INSERT INTO states(user_id,entry_id,skipped) SELECT 2,id,1 FROM entries")
	if got := mine(); !slices.Equal(got, both[:1]) {
		t.Errorf("after skipping everything: %q", got)
	}
	tasteExec(t, h.store, "UPDATE states SET skipped=0,read=1 WHERE user_id=2")
	if got := mine(); !slices.Equal(got, both) {
		t.Errorf("after reading everything: %q", got)
	}
}

func TestDiscoverKnowsASourceAtAnotherAddress(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	i := slices.IndexFunc(h.app.Catalog, func(s Suggestion) bool { return s.Title == "Krebs on Security" })
	url, now := h.app.Catalog[i].URL, time.Now()
	headlines := catalogProfiles()[url].Headlines
	feed := recommendationSource(t, h.store, 2, "krebs-mirror", false)
	other := recommendationSource(t, h.store, 2, "roundup", false)
	found := func(uid int64) bool {
		got, err := h.store.followedElsewhere(t.Context(), uid, catalogProfiles(), now)
		if err != nil {
			t.Fatal(err)
		}
		return got[url]
	}
	recommendationStory(t, h.store, feed.ID, 0, headlines[0], now.Add(-time.Hour))
	recommendationStory(t, h.store, other.ID, 0, headlines[1], now.Add(-time.Hour))
	if found(2) {
		t.Error("one headline each in two feeds counted as the same source")
	}
	recommendationStory(t, h.store, feed.ID, 0, headlines[1], now.Add(-time.Hour))
	if !found(2) {
		t.Error("the same headlines were not recognized")
	}
	if found(3) {
		t.Error("another member's feeds counted")
	}
	page := h.request(2, http.MethodGet, "/discover?language=English&q=Krebs", nil).Body.String()
	if strings.Contains(page, ">Krebs on Security<") {
		t.Error("a source already followed was suggested")
	}
	if page := h.request(3, http.MethodGet, "/discover?language=English&q=Krebs", nil).Body.String(); !strings.Contains(page, "Krebs on Security") {
		t.Error("it is missing for someone who does not follow it")
	}
}

// A source outside the directory is placed by its own stories, and again when
// it has new ones. Private imports never place it.
func TestSourcesOutsideTheDirectoryArePlaced(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	now := time.Now()
	feed := recommendationSource(t, h.store, 2, "my-corner", false)
	add := func(from int, title string) {
		for i := range likeLeast {
			recommendationStory(t, h.store, feed.ID, 0, fmt.Sprintf("%s %d", title, from+i), now.Add(-time.Duration(20-from-i)*time.Hour))
		}
	}
	set, err := h.app.profiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	place := func() []readerSource {
		mine, err := h.app.readerSources(t.Context(), 2, set.places, now)
		if err != nil {
			t.Fatal(err)
		}
		return mine
	}
	if got := place(); len(got) != 0 {
		t.Fatal("a source without stories was placed")
	}
	add(0, "Ransomware attackers exploit a firewall vulnerability")
	first := place()
	if len(first) != 1 {
		t.Fatalf("%d placed", len(first))
	}
	if again := place(); again[0].sourceSense != first[0].sourceSense {
		t.Error("an unchanged source was placed twice")
	}
	security := h.app.Catalog[slices.IndexFunc(h.app.Catalog, func(s Suggestion) bool { return s.Title == "BleepingComputer" })].URL
	if near, names := set.places.closest(security, first); near < standsOut || !slices.Equal(names, []string{"my-corner"}) {
		t.Errorf("a security source is %.1f like a security site, for %q", near, names)
	}
	add(10, "Lemon cake recipe with butter and sugar")
	if later := place(); later[0].sense == first[0].sense {
		t.Error("new stories did not move the source")
	}
	tasteExec(t, h.store, "UPDATE entries SET import_owner=3")
	if got := place(); len(got) != 0 {
		t.Error("another member's imports placed a source")
	}
}

// Finding hidden sources again is what the comparison is for: across the
// directory, it must do clearly better than the words of everything followed.
func TestLikenessFindsHiddenSources(t *testing.T) {
	t.Parallel()
	catalog, err := loadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	profiles, space := catalogProfiles(), catalogSpace()
	m := newSourceMap(profiles, space)
	if len(m.all) < len(catalog)*3/4 {
		t.Fatalf("only %d of %d directory sources are on the map; run make catalog-profiles", len(m.all), len(catalog))
	}
	byCategory := map[string][]string{}
	var categories []string
	for _, item := range catalog {
		if m.at[item.URL] == nil {
			continue
		}
		if byCategory[item.Category] == nil {
			categories = append(categories, item.Category)
		}
		byCategory[item.Category] = append(byCategory[item.Category], item.URL)
	}
	slices.Sort(categories)
	categories = slices.DeleteFunc(categories, func(c string) bool { return len(byCategory[c]) < 8 })
	var now, before []int
	for r := range 10 {
		var follow []string
		for k := range 4 {
			from := byCategory[categories[(r*7+k*5)%len(categories)]]
			for i := range 6 {
				follow = append(follow, from[(r+i*len(from)/6)%len(from)])
			}
		}
		slices.Sort(follow)
		follow = slices.Compact(follow)
		for h := 0; h < len(follow); h += 3 {
			var mine []readerSource
			words := termVector{}
			for i, url := range follow {
				if i == h {
					continue
				}
				mine = append(mine, readerSource{0, url, m.at[url]})
				for stem, w := range profiles[url].vector() {
					words[stem] += w
				}
			}
			words = space.weigh(words)
			place := func(score func(url string) float64) int {
				own, rank := score(follow[h]), 1
				for url := range m.at {
					if !slices.Contains(follow, url) && score(url) > own {
						rank++
					}
				}
				return rank
			}
			now = append(now, place(func(url string) float64 { near, _ := m.closest(url, mine); return near }))
			before = append(before, place(func(url string) float64 { return cosine(words, m.at[url].words) }))
		}
	}
	slices.Sort(now)
	slices.Sort(before)
	middle, was := now[len(now)/2], before[len(before)/2]
	t.Logf("typical place of a hidden source: %d, by words alone %d", middle, was)
	if middle*4 > was*3 {
		t.Errorf("a hidden source typically comes %d, against %d by words alone", middle, was)
	}
}

// Someone who opens only the space stories of broad sites wants space sources,
// not more broad sites.
func TestDiscoverFollowsWhatIsReadOnBroadSites(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	now := time.Now()
	space := []string{"Rocket launch carries a satellite to orbit", "Astronomers find a planet around a distant star", "NASA delays the crewed Moon mission", "Mars rover finds signs of ancient water", "Space telescope sees the earliest galaxies", "Astronauts return from the space station"}
	rest := []string{"Bank raises interest rates again", "Striker scores twice in the cup final", "New phone has a brighter screen", "Senate votes on the budget bill", "Recipe for a slow roast dinner", "Film festival names its winner", "Laptop deals for the holidays", "Mayor opens the new bridge"}
	for f := range 3 {
		feed := recommendationSource(t, h.store, 2, fmt.Sprintf("daily-%d", f), false)
		for i, title := range slices.Concat(space, rest) {
			id := recommendationStory(t, h.store, feed.ID, 0, fmt.Sprintf("%s, part %d", title, f+1), now.Add(-time.Duration(i+1)*time.Hour))
			if i < len(space) {
				tasteExec(t, h.store, "INSERT INTO story_visits(user_id,entry_id,opened) VALUES(2,?,?)", id, now.Add(-time.Minute).Unix())
			}
		}
	}
	fits := 0
	page := cards(t, h, 2)
	for _, card := range page[:8] {
		if strings.Contains(card, "Space ·") {
			fits++
		}
	}
	if fits < 5 {
		t.Errorf("%d of the first eight suggestions are about space", fits)
	}
	if strings.Contains(strings.Join(cards(t, h, 3), ""), "Close to daily-") {
		t.Error("another member's reading was used")
	}
}

func TestDiscoverUsesHouseholdSourcesOnlyForThoseWhoJoined(t *testing.T) {
	t.Parallel()
	h := likeWorld(t, "Krebs on Security")
	tasteExec(t, h.store, "DELETE FROM subscriptions")
	tasteExec(t, h.store, "INSERT INTO group_feeds(feed_id) SELECT id FROM feeds WHERE title='Krebs on Security'")
	for _, joined := range []int{0, 1} {
		tasteExec(t, h.store, "UPDATE users SET group_optin=? WHERE id=2", joined)
		if got := strings.Contains(strings.Join(cards(t, h, 2), ""), "Close to Krebs on Security"); got != (joined == 1) {
			t.Errorf("joined %d: suggestions from household sources: %v", joined, got)
		}
	}
}

// What was read and what is followed can point at different sources. A card
// still names only the closest two.
func TestFitsNameTheClosestTwo(t *testing.T) {
	t.Parallel()
	m := newSourceMap(catalogProfiles(), catalogSpace())
	at := func(site string) *sourceSense {
		for url, s := range m.at {
			if strings.Contains(url, site) {
				return s
			}
		}
		t.Fatal("not in the directory:", site)
		return nil
	}
	mine := []readerSource{{1, "One", at("krebsonsecurity.com")}, {2, "Two", at("bleepingcomputer.com")}, {3, "Three", at("universetoday.com")}, {4, "Four", at("nintendolife.com")}}
	taste := readingTaste{fromReading: true, like: termVector{}}
	for _, feed := range []int64{3, 4} {
		for _, title := range []string{"Ransomware gang breaches a hospital network", "Hackers exploit a zero-day vulnerability in VPN servers", "Malware steals passwords from infected browsers"} {
			taste.liked = append(taste.liked, likedStory{feed, Entry{Title: title}})
		}
	}
	read := 0
	for url, fit := range m.fits(mine, taste) {
		if len(fit.names) > closestSources {
			t.Fatalf("%s names %v", url, fit.names)
		}
		if slices.Contains(fit.names, "Three") && slices.Contains(fit.names, "Four") {
			read++
		}
	}
	if read == 0 {
		t.Error("no source is close to what was read")
	}
}

// Each measure can be missing, and none may give a score that is not a number.
func TestFitsWithLittleToGoOn(t *testing.T) {
	t.Parallel()
	m := newSourceMap(catalogProfiles(), catalogSpace())
	story := func(feed int64, title string) likedStory { return likedStory{feed, Entry{Title: title}} }
	one := []readerSource{{1, "One", m.all[0]}}
	for name, tc := range map[string]struct {
		mine  []readerSource
		taste readingTaste
		none  bool
	}{
		"nothing":               {none: true},
		"follows only":          {mine: one},
		"reading only":          {taste: readingTaste{fromReading: true, like: termVector{"rocket": 1}, liked: []likedStory{story(9, "Rocket launch")}}},
		"reading without words": {mine: one, taste: readingTaste{fromReading: true, liked: []likedStory{story(1, ""), story(1, "...")}}},
		"both":                  {mine: one, taste: readingTaste{fromReading: true, like: termVector{"rocket": 1}, liked: []likedStory{story(1, "Rocket launch"), story(1, "Moon mission")}}},
	} {
		fits := m.fits(tc.mine, tc.taste)
		if (fits == nil) != tc.none {
			t.Errorf("%s: %d fits", name, len(fits))
		}
		for url, fit := range fits {
			if math.IsNaN(fit.score) || math.IsInf(fit.score, 0) || len(fit.names) > closestSources {
				t.Fatalf("%s: %s scored %+v", name, url, fit)
			}
		}
	}
	var none *sourceMap
	if none.fits(one, readingTaste{}) != nil {
		t.Error("no map gave fits")
	}
}

func TestVariedMixesSubjects(t *testing.T) {
	t.Parallel()
	at := func(subject string, scores ...int) (out []finding) {
		for _, n := range scores {
			out = append(out, finding{subject: subject, score: n})
		}
		return out
	}
	matches := slices.Concat(at("security", 50, 48, 47, 20), at("japan", 45, 30), at("cake", 5))
	var order []string
	for _, m := range varied(matches) {
		order = append(order, fmt.Sprint(m.subject, m.score))
	}
	if want := []string{"security50", "japan45", "security48", "security47", "japan30", "cake5", "security20"}; !slices.Equal(order, want) {
		t.Errorf("got %q", order)
	}
	if got := varied(nil); len(got) != 0 {
		t.Error("something came of nothing")
	}
}

func TestLikenessProperties(t *testing.T) {
	t.Parallel()
	m := newSourceMap(catalogProfiles(), catalogSpace())
	for i := range 200 {
		a, b := m.all[i*3%len(m.all)], m.all[i*17%len(m.all)]
		ab, ba := m.alike(a, b), m.alike(b, a)
		if math.IsNaN(ab) || math.IsInf(ab, 0) || math.Abs(ab-ba) > 1e-9 {
			t.Fatalf("%v one way and %v the other", ab, ba)
		}
		if a != b && m.alike(a, a) <= ab {
			t.Errorf("%d is more like another than itself", i)
		}
	}
	// A hub, a little like everything, gains nothing from it.
	off := 0.0
	hub := slices.MaxFunc(m.all, func(a, b *sourceSense) int { return cmp.Compare(a.usual[0], b.usual[0]) })
	for _, s := range append(m.all[:50:50], hub) {
		total := 0.0
		for _, other := range m.all {
			total += m.alike(s, other) / float64(len(m.all))
		}
		off += math.Abs(total) / 51
	}
	if off > 0.15 {
		t.Errorf("sources are typically %.2f like everything", off)
	}
	var none *sourceMap
	if near, names := none.closest("x", nil); near != 0 || names != nil {
		t.Error("no map found something close")
	}
	empty := newSourceMap(nil, newProfileSpace(nil))
	if empty.place(make([]Entry, 9)) != nil {
		t.Error("an empty directory placed a source")
	}
}

// Profiles an older version made, or an older net, keep the shipped place.
func TestOldProfilesKeepTheShippedPlace(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	url := h.app.Catalog[0].URL
	for _, sense := range []string{``, `,"sense":"00000000:AAAA"`, `,"sense":"nonsense"`} {
		tasteExec(t, h.store, "INSERT INTO catalog_profiles(url,profile) VALUES(?,?) ON CONFLICT(url) DO UPDATE SET profile=excluded.profile",
			url, `{"terms":[{"word":"gardening","weight":0.9}],"weekly":1,"headlines":[],"stories":9,"profiled":"2026-12-17"`+sense+`}`)
		h.app.forgetProfiles()
		set, err := h.app.profiles(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if p := set.profiles[url]; p.Sense == "" || p.Sense != catalogProfiles()[url].Sense || p.Terms[0].Word != "gardening" {
			t.Errorf("%q left %+v", sense, p)
		}
	}
}

func TestLandingStaysQuickWithManySources(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	h := webHarness(t)
	for i, item := range h.app.Catalog {
		if i%3 == 0 {
			tasteExec(t, h.store, "INSERT OR IGNORE INTO feeds(url,title) VALUES(?,?)", item.URL, item.Title)
		}
	}
	tasteExec(t, h.store, "INSERT OR IGNORE INTO subscriptions(user_id,feed_id) SELECT 2,id FROM feeds")
	start := time.Now()
	set, err := h.app.profiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	built := time.Since(start)
	start = time.Now()
	if len(cards(t, h, 2)) == 0 {
		t.Fatal("no suggestions")
	}
	t.Logf("map of %d in %v, page in %v", len(set.places.all), built, time.Since(start))
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the page took %v", took)
	}
}
