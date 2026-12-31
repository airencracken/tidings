// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/airencracken/tidings/internal/names"
)

const osakaStory = "Heavy rain is expected in Osaka and nearby towns on Tuesday. The company said on Monday that Nintendo will open a new studio next year. " +
	"Heavy rain is expected in Osaka and nearby towns on Friday. The company said on Tuesday that Nintendo will move. " +
	"Heavy rain is expected in Osaka and nearby towns on Sunday. The company said on Friday that Nintendo will stay."

// nameStory adds one story to a source.
func nameStory(t *testing.T, s *Store, feed int64, title, body string, published time.Time) int64 {
	t.Helper()
	id := recommendationStory(t, s, feed, 0, title, published)
	tasteExec(t, s, "UPDATE entries SET body=? WHERE id=?", body, id)
	return id
}

// nameWorld gives alice two sources with a story each.
func nameWorld(t *testing.T) (*harness, []int64) {
	t.Helper()
	h := webHarness(t)
	now := time.Now()
	var ids []int64
	for i := range 2 {
		f := testSource(t, h.store, 2, fmt.Sprintf("paper-%d", i), false)
		tasteExec(t, h.store, "UPDATE feeds SET url=? WHERE id=?", fmt.Sprintf("https://paper-%d.example/feed", i), f.ID)
		ids = append(ids, nameStory(t, h.store, f.ID, fmt.Sprintf("weather and games, part %d", i), osakaStory, now.Add(-time.Duration(i+1)*time.Hour)))
	}
	return h, ids
}

func nameFixForm(entry int64, name, kind, same string) url.Values {
	return url.Values{"entry": {strconv.FormatInt(entry, 10)}, "name": {name}, "kind": {kind}, "same_as": {same}, "return_to": {"/news?days=7"}}
}

func TestNewsNamesPage(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	page := shelfTitles(t, h, 2, "/news")
	for _, want := range []string{"In the news", `news-name-title">Osaka</span>`, `news-name-title">Nintendo</span>`, "2 sources, 2 stories", `aria-label="2 stories in two weeks, most in the last day"`, `Comes up with <a href="/?view=search&amp;q=Nintendo">Nintendo</a>`, fmt.Sprintf(`href="/story/%d"`, ids[0]), `name="interest" value="Osaka"`, "not enough history"} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %q", want)
		}
	}
	if page := shelfTitles(t, h, 2, "/news?days=1&order=most"); !strings.Contains(page, ">Osaka</span>") {
		t.Error("the last day is empty")
	}
	// Another member who follows neither source sees neither name.
	if page := shelfTitles(t, h, 3, "/news"); strings.Contains(page, "Osaka") || !strings.Contains(page, "No names yet") {
		t.Error("names from another member's sources")
	}
	if err := h.store.saveInterest(t.Context(), 2, "osaka"); err != nil {
		t.Fatal(err)
	}
	if page := shelfTitles(t, h, 2, "/news"); !strings.Contains(page, "In your interests") {
		t.Error("a saved interest is offered again")
	}
	// Skipped stories stop counting.
	if err := h.store.SetState(t.Context(), 2, ids[0], "skipped", true); err != nil {
		t.Fatal(err)
	}
	if page := shelfTitles(t, h, 2, "/news"); strings.Contains(page, ">Osaka</span>") {
		t.Error("one source is enough")
	}
	for _, bad := range []string{"days=30", "days=7&days=1", "kind=person", "order=x", "page=2", "days=%zz"} {
		if w := h.request(2, http.MethodGet, "/news?"+bad, nil); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
}

// What is written about more than usual comes before what always is.
func TestNewsNamesPutsTheUnusualFirst(t *testing.T) {
	t.Parallel()
	h, _ := nameWorld(t)
	var feed int64
	if err := h.store.DB.QueryRow("SELECT id FROM feeds WHERE url='https://paper-0.example/feed'").Scan(&feed); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		nameStory(t, h.store, feed, fmt.Sprintf("old rain %d", i), "Heavy rain is expected in Osaka and nearby towns on Tuesday.", time.Now().AddDate(0, 0, -9-i))
	}
	tasteExec(t, h.store, "UPDATE entries SET title=title||' in Kyushu',body=body||' Heavy snow is expected in Kyushu and nearby towns on Friday.' WHERE published>?", time.Now().Add(-3*time.Hour).Unix())
	nameStory(t, h.store, feed, "rain again", "Heavy rain is expected in Osaka and nearby towns on Tuesday.", time.Now().Add(-4*time.Hour))
	page := shelfTitles(t, h, 2, "/news")
	osaka, nintendo := strings.Index(page, ">Osaka</span>"), strings.Index(page, ">Kyushu</span>")
	if nintendo < 0 || osaka < nintendo || !strings.Contains(page, "Usually none") || !strings.Contains(page, "Usually about 6") {
		t.Errorf("Kyushu at %d, Osaka at %d", nintendo, osaka)
	}
}

// A place or a thing is no "who".
func TestWhoIsApartFromWhat(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	for _, path := range []string{"/news", fmt.Sprintf("/story/%d", ids[0])} {
		page := shelfTitles(t, h, 2, path)
		tag := map[bool]string{true: "</a>", false: "</span>"}[path != "/news"]
		nintendo, part, osaka := strings.Index(page, ">Nintendo"+tag), strings.Index(page, ">Things and places</h"), strings.Index(page, ">Osaka"+tag)
		if nintendo < 0 || part < nintendo || osaka < part {
			t.Errorf("%s: Nintendo %d, things %d, Osaka %d", path, nintendo, part, osaka)
		}
	}
	tasteExec(t, h.store, "UPDATE entries SET title='rain over Osaka',body='Heavy rain is expected in Osaka and nearby towns on Tuesday.'")
	if page := shelfTitles(t, h, 2, fmt.Sprintf("/story/%d", ids[0])); !strings.Contains(page, ">In this story</h2>") || strings.Contains(page, "Who’s") {
		t.Error("a story about a place asks who is in it")
	}
	if page := shelfTitles(t, h, 2, "/news"); strings.Count(page, "None in this time.") != 2 {
		t.Error("an empty column does not say so")
	}
}

func TestNewsKeepsItsOldAddress(t *testing.T) {
	t.Parallel()
	h, _ := nameWorld(t)
	for old, want := range map[string]string{"/names": "/news", "/names?days=1&order=most": "/news?days=1&order=most", "/names?to=//evil.example/": "/news?to=//evil.example/"} {
		w := h.request(2, http.MethodGet, old, nil)
		if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != want {
			t.Errorf("%s: %d to %q, want %q", old, w.Code, w.Header().Get("Location"), want)
		}
	}
	if w := h.request(2, http.MethodGet, "/names/review", nil); w.Code != http.StatusOK {
		t.Error("reviewing names moved too:", w.Code)
	}
	if page := shelfTitles(t, h, 2, "/"); !strings.Contains(page, `href="/news"`) || strings.Contains(page, `href="/names"`) {
		t.Error("the shelves do not link to the new address")
	}
}

func TestNameFixesApplyAtOnce(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	story := fmt.Sprintf("/story/%d", ids[0])
	if page := shelfTitles(t, h, 2, story); !strings.Contains(page, ">In this story</h2>") || !strings.Contains(page, `>Osaka</a> <small>Place</small>`) || !strings.Contains(page, "/static/names.js") {
		t.Fatal("the story does not list its names")
	}
	fix := func(form url.Values, want string) {
		t.Helper()
		if w := h.request(2, http.MethodPost, "/names/fix", form); w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
			t.Fatalf("%v: %d %q", form, w.Code, w.Header().Get("Location"))
		}
	}
	fix(nameFixForm(ids[0], "Osaka", "none", ""), "/news?days=7&notice=fixed")
	form := nameFixForm(ids[0], "Nintendo", "thing", "")
	form.Set("return_to", story)
	fix(form, story+"#names")
	form = nameFixForm(ids[0], "studio", "place", "")
	form.Set("return_to", "https://evil.example/")
	fix(form, "/news?notice=fixed")
	for _, path := range []string{story, "/news"} {
		page := strings.ReplaceAll(shelfTitles(t, h, 2, path), "</span>", "</a>")
		if strings.Contains(page, ">Osaka</a>") || !strings.Contains(page, ">studio</a>") || strings.Contains(page, ">Nintendo</a> <small>Organization") {
			t.Errorf("%s ignores the corrections", path)
		}
	}
	// They are this member's alone.
	tasteExec(t, h.store, "INSERT INTO subscriptions(user_id,feed_id) SELECT 3,feed_id FROM subscriptions WHERE user_id=2")
	if page := shelfTitles(t, h, 3, "/news"); !strings.Contains(page, ">Osaka</span>") || strings.Contains(page, ">studio</span>") {
		t.Error("another member's corrections apply")
	}
	review := shelfTitles(t, h, 2, "/names/review")
	for _, want := range []string{"is not a name", "Heavy rain is expected in <mark>Osaka</mark> and nearby towns", "Download 3 corrections"} {
		if !strings.Contains(review, want) {
			t.Errorf("review is missing %q", want)
		}
	}
	fixes, err := h.store.nameFixes(t.Context(), 2)
	if err != nil || len(fixes) != 3 || !fixes[0].missed || fixes[1].missed {
		t.Fatalf("%v %+v", err, fixes)
	}
	undo := fmt.Sprintf("/names/fixes/%d/remove", fixes[2].ID)
	if w := h.request(3, http.MethodPost, undo, nil); w.Code != http.StatusNotFound {
		t.Errorf("another member's undo: %d", w.Code)
	}
	if w := h.request(2, http.MethodPost, undo, nil); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if page := shelfTitles(t, h, 2, "/news"); !strings.Contains(page, ">Osaka</span>") {
		t.Error("undo did nothing")
	}
}

func TestSameNames(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	save := func(name, same string) error {
		return h.store.saveNameFix(t.Context(), 2, ids[0], name, "same", same, time.Now())
	}
	if err := errors.Join(save("Osaka", "Osaka City"), save("Nintendo", "Osaka")); err != nil {
		t.Fatal(err)
	}
	// A correction follows an earlier one, and earlier ones follow it.
	if err := save("Osaka City", "Greater Osaka"); err != nil {
		t.Fatal(err)
	}
	fixes, err := h.store.nameFixes(t.Context(), 2)
	if err != nil || len(fixes) != 3 {
		t.Fatal(err, fixes)
	}
	for _, f := range fixes {
		if f.SameAs != "Greater Osaka" {
			t.Errorf("%s is the same as %s", f.Name, f.SameAs)
		}
	}
	if err := save("Osaka", "osaka"); !errors.Is(err, errNameSame) {
		t.Errorf("a name the same as itself: %v", err)
	}
	// Turning it around must not leave a loop.
	if err := save("Greater Osaka", "Osaka"); !errors.Is(err, errNameSame) {
		t.Errorf("a loop: %v", err)
	}
	if page := shelfTitles(t, h, 2, "/news"); strings.Count(page, ">Greater Osaka</span>") != 1 || strings.Contains(page, ">Nintendo</span>") {
		t.Error("the names were not joined")
	}
}

func TestNameFixRefusals(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	good := func() url.Values { return nameFixForm(ids[0], "Osaka", "place", "") }
	for name, change := range map[string]func(url.Values){
		"no name":        func(f url.Values) { f.Set("name", " ") },
		"long name":      func(f url.Values) { f.Set("name", strings.Repeat("a", 101)) },
		"two lines":      func(f url.Values) { f.Set("name", "Osaka\nCity") },
		"broken text":    func(f url.Values) { f.Set("name", "Osaka\xff") },
		"only signs":     func(f url.Values) { f.Set("name", "<>!") },
		"not there":      func(f url.Values) { f.Set("name", "Kyoto") },
		"part of word":   func(f url.Values) { f.Set("name", "Ninten") },
		"nothing chosen": func(f url.Values) { f.Set("kind", "") },
		"bad kind":       func(f url.Values) { f.Set("kind", "animal") },
		"same as none":   func(f url.Values) { f.Set("kind", "same") },
		"two kinds":      func(f url.Values) { f.Add("kind", "thing") },
		"two others":     func(f url.Values) { f.Add("same_as", "x") },
		"no story":       func(f url.Values) { f.Del("entry") },
		"story zero":     func(f url.Values) { f.Set("entry", "0") },
		"huge story":     func(f url.Values) { f.Set("entry", "9223372036854775808") },
	} {
		form := good()
		change(form)
		if w := h.request(2, http.MethodPost, "/names/fix", form); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	// A story the member cannot read says nothing about what is in it.
	if w := h.request(3, http.MethodPost, "/names/fix", good()); w.Code != http.StatusNotFound {
		t.Errorf("another member's story: %d", w.Code)
	}
	form := good()
	form.Set("csrf", "bad")
	if w := h.request(2, http.MethodPost, "/names/fix", form); w.Code == http.StatusSeeOther {
		t.Error("saved without a token")
	}
	for _, path := range []string{"/news", "/names/review", "/names/fixes.jsonl"} {
		if w := h.request(0, http.MethodGet, path, nil); w.Code == http.StatusOK {
			t.Errorf("%s is open to anyone", path)
		}
	}
	var n int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM name_fixes").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d corrections kept, %v", n, err)
	}
}

func TestNameFixLimits(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	tasteExec(t, h.store, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<200)
 INSERT INTO name_fixes(user_id,key,name,kind,missed,created) SELECT 2,'m'||i,'m'||i,4,1,1 FROM n`)
	save := func(name string) error {
		return h.store.saveNameFix(t.Context(), 2, ids[0], name, "thing", "", time.Now())
	}
	if err := save("studio"); !errors.Is(err, errNameFixLimit) {
		t.Errorf("one missed name too many: %v", err)
	}
	if err := save("Osaka"); err != nil {
		t.Errorf("a found name counts as missed: %v", err)
	}
	tasteExec(t, h.store, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<1799)
 INSERT INTO name_fixes(user_id,key,name,kind,created) SELECT 2,'k'||i,'k'||i,4,1 FROM n`)
	if err := save("Nintendo"); !errors.Is(err, errNameFixLimit) {
		t.Errorf("one correction too many: %v", err)
	}
	if err := save("Osaka"); err != nil {
		t.Errorf("changing one at the limit: %v", err)
	}
}

func TestDownloadNameFixes(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	for _, f := range [][3]string{{"Osaka", "place", ""}, {"Nintendo", "same", "Nintendo Co"}} {
		if err := h.store.saveNameFix(t.Context(), 2, ids[0], f[0], f[1], f[2], time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	w := h.request(2, http.MethodGet, "/names/fixes.jsonl", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatal(w.Code, w.Header())
	}
	lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n")
	if len(lines) != 2 {
		t.Fatal(lines)
	}
	for i, want := range []string{"Osaka", "Nintendo"} {
		var row map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &row); err != nil {
			t.Fatal(err)
		}
		if got := row["sentence"].(string)[int(row["start"].(float64)):int(row["end"].(float64))]; got != want || row["name"] != want {
			t.Errorf("%q marks %q", lines[i], got)
		}
	}
	if !strings.Contains(lines[1], `"kind":"same","same_as":"Nintendo Co"`) {
		t.Error(lines[1])
	}
	if w := h.request(3, http.MethodGet, "/names/fixes.jsonl", nil); strings.TrimSpace(w.Body.String()) != "" {
		t.Error("another member's corrections")
	}
}

func TestNamesEscapePublisherText(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	tasteExec(t, h.store, "UPDATE entries SET body='They met Osaka<script>alert(1)</script> today.' WHERE id=?", ids[0])
	if err := h.store.saveNameFix(t.Context(), 2, ids[0], "Osaka<script>alert(1)", "thing", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/names/review", fmt.Sprintf("/story/%d", ids[0])} {
		if strings.Contains(shelfTitles(t, h, 2, path), "<script>alert") {
			t.Errorf("%s runs a publisher's script", path)
		}
	}
}

func TestJoinReversed(t *testing.T) {
	t.Parallel()
	person := func(key string, stories int) *newsName {
		return &newsName{Name: key, key: key, Stories: stories, Entry: 1, publishers: map[string]bool{key: true}, stories: map[int64]bool{}, Publishers: 1, Sources: []mention{{Publisher: key}}}
	}
	all := map[string]*newsName{"takaichi sanae": person("takaichi sanae", 1), "sanae takaichi": person("sanae takaichi", 3), "new york city": person("new york city", 1), "duran duran": person("duran duran", 2)}
	joinReversed(all, nil)
	got := all["sanae takaichi"]
	if len(all) != 3 || got == nil || got.Stories != 4 || got.Publishers != 2 || len(got.Sources) != 2 || all["duran duran"] == nil {
		t.Errorf("%v %+v", len(all), got)
	}
	all = map[string]*newsName{"a b": person("a b", 1), "b a": person("b a", 3)}
	joinReversed(all, map[string]names.Fix{"a b": {}})
	if len(all) != 2 {
		t.Error("a corrected name was joined to another")
	}
}

// A story uses what the member's other stories say about a name, once that is
// known, and only that member's.
func TestStoryNamesUseOtherStories(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	tasteExec(t, h.store, "UPDATE entries SET body='Quillby is here. See Quillby.' WHERE id=?", ids[0])
	person := make([]names.Chances, 9)
	for i := range person {
		person[i] = names.Chances{.01, .96, .01, .01, .01}
	}
	h.app.nameCache.keepUses(3, map[string]*newsName{"quillby": {uses: person}}, time.Now())
	path := fmt.Sprintf("/story/%d", ids[0])
	if page := shelfTitles(t, h, 2, path); strings.Contains(page, ">Quillby</a> <small>Person") {
		t.Error("another member's stories were used")
	}
	h.app.wg.Wait()
	if h.app.nameCache.uses[2].uses["united states"] != nil || len(h.app.nameCache.uses[2].uses) == 0 {
		t.Error("opening a story did not read the recent ones")
	}
	h.app.nameCache.keepUses(2, map[string]*newsName{"quillby": {uses: person}}, time.Now())
	if page := shelfTitles(t, h, 2, path); !strings.Contains(page, ">Quillby</a> <small>Person") {
		t.Error("the member's other stories were not used")
	}
}

func TestJoinSurnames(t *testing.T) {
	t.Parallel()
	sure, firm := []names.Chances{{.02, .92, .02, .02, .02}}, []names.Chances{{.02, .02, .92, .02, .02}}
	build := func(sizes map[string]int, firms ...string) map[string]*newsName {
		all := map[string]*newsName{}
		for key, size := range sizes {
			all[key] = &newsName{Name: key, key: key, Stories: size, uses: sure, publishers: map[string]bool{key: true}, stories: map[int64]bool{}}
			if slices.Contains(firms, key) {
				all[key].uses = firm
			}
		}
		return all
	}
	all := build(map[string]int{"trump": 9, "donald trump": 12, "ivanka trump": 2})
	joinSurnames(all, nil)
	if all["trump"] != nil || all["donald trump"].Stories != 21 || all["donald trump"].Publishers != 2 || all["ivanka trump"].Stories != 2 {
		t.Errorf("%v", all)
	}
	for name, all := range map[string]map[string]*newsName{
		"two well-known people": build(map[string]int{"kennedy": 5, "john kennedy": 4, "robert kennedy": 3}),
		"a company":             build(map[string]int{"ford": 5, "henry ford": 4}, "ford"),
		"a single story":        build(map[string]int{"smith": 5, "ann smith": 1}),
	} {
		before := len(all)
		if joinSurnames(all, nil); len(all) != before {
			t.Errorf("%s: joined", name)
		}
	}
	all = build(map[string]int{"trump": 9, "donald trump": 12})
	if joinSurnames(all, map[string]names.Fix{"trump": {Name: "Trump", Kind: names.Person}}); len(all) != 2 {
		t.Error("a corrected name was joined")
	}
}

// A name that stories only mention in passing is not in the news, and the
// headline beside a name is of the story most about it.
func TestPassingMentionsAreNotNews(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	if page := shelfTitles(t, h, 2, "/news"); !strings.Contains(page, `news-name-why">weather and games, part 0<`) {
		t.Error("no headline says why Osaka is there")
	}
	tasteExec(t, h.store, "UPDATE entries SET body='Heavy rain is expected in Osaka and nearby towns on Tuesday.'")
	if page := shelfTitles(t, h, 2, "/news"); strings.Contains(page, ">Osaka</span>") {
		t.Error("a passing mention is news")
	}
	tasteExec(t, h.store, "UPDATE entries SET title='rain soaks osaka again' WHERE id=?", ids[1])
	if page := shelfTitles(t, h, 2, "/news"); !strings.Contains(page, `news-name-why">rain soaks osaka again<`) {
		t.Error("the headline about Osaka is not shown")
	}
	for _, x := range []struct {
		title, key string
		want       bool
	}{{"Altman’s plan", "sam altman", true}, {"Sega wins", "sega", true}, {"Segas win", "sega", false}, {"Sam wins", "sam altman", false}, {"The city", "new york city", true}, {"I am in", "claude am", false}} {
		if got := inHeadline(x.title, x.key); got != x.want {
			t.Errorf("%q in %q: %v", x.key, x.title, got)
		}
	}
}

func TestNameBarsAndCompany(t *testing.T) {
	t.Parallel()
	name := func(key string, day, count int, ids ...int64) newsName {
		n := newsName{Name: key, key: key, stories: map[int64]bool{}}
		n.perDay[day] = count
		for _, id := range ids {
			n.stories[id] = true
		}
		return n
	}
	v := namesView{People: []newsName{name("a", 13, 1, 1, 2, 3), name("b", 12, 9, 1, 2)}, What: []newsName{name("c", 0, 6, 1, 2, 3), name("d", 5, 2, 3)}}
	v.meet()
	if got := strings.Join(v.People[0].With, " "); got != "c b" {
		t.Errorf("a comes up with %q", got)
	}
	if v.What[1].With != nil {
		t.Errorf("one shared story is company: %q", v.What[1].With)
	}
	if low, high := v.People[0].Bars[13].Height, v.People[1].Bars[12].Height; len(v.People[0].Bars) != nameBars || low != 7 || high != 20 || v.People[0].Bars[0].Height != 0 {
		t.Errorf("bars %d and %d high", low, high)
	}
	for i, want := range []string{"1 story in two weeks, most in the last day", "9 stories in two weeks, most yesterday"} {
		if got := v.People[i].Trend(); got != want {
			t.Error(got)
		}
	}
	if got := v.What[0].Trend(); got != "6 stories in two weeks, most 13 days ago" {
		t.Error(got)
	}
}

func TestNameCache(t *testing.T) {
	t.Parallel()
	net, err := names.Default()
	if err != nil {
		t.Fatal(err)
	}
	var c nameCache
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for id := range int64(20) {
				if got := c.read(net, id, osakaStory); len(got) != 2 {
					t.Errorf("%+v", got)
				}
			}
		})
	}
	wg.Wait()
	// A story that changed is read again.
	if got := c.read(net, 1, "Heavy rain is expected in Kyoto today."); len(got) != 1 || got[0].Name != "Kyoto" {
		t.Errorf("%+v", got)
	}
	for id := range int64(4*maxNameStories + 5) {
		c.found[id] = cachedNames{}
	}
	if c.read(net, 1, osakaStory); len(c.found) != 1 {
		t.Errorf("the cache holds %d stories", len(c.found))
	}
}

func TestNameFixSchema(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	add := func(columns, values string) error {
		_, err := s.DB.Exec("INSERT INTO name_fixes(user_id,key,name,kind,created" + columns + ") VALUES(" + values + ")")
		return err
	}
	if err := add("", "2,'a','A',1,1"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]string{
		{"", "2,'a','A',2,1"}, {"", "99,'b','B',1,1"}, {"", "2,'','B',1,1"}, {"", "2,'b','',1,1"}, {"", "2,'b','B',5,1"}, {",missed", "2,'b','B',1,1,2"},
		{",same_key,same_as", "2,'b','B',0,1,'b','B'"}, {",same_as", "2,'b','B',0,1,'C'"}, {",start,stop", "2,'b','B',1,1,5,4"}, {",sentence", "2,'b','B',1,1,'" + strings.Repeat("x", 601) + "'"},
	} {
		if add(bad[0], bad[1]) == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	tasteExec(t, s, "DELETE FROM users WHERE id=2")
	var n int
	if err := s.DB.QueryRow("SELECT count(*) FROM name_fixes").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d corrections outlive their member, %v", n, err)
	}
}

func TestNamesMigrationFromSchema33(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	want := schemaDump(t, s.DB)
	tasteExec(t, s, "DROP TABLE name_fixes; PRAGMA user_version=33")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	if got := schemaDump(t, upgraded.DB); !slices.Equal(got, want) {
		t.Errorf("upgraded schema differs:\n got %q\nwant %q", got, want)
	}
}

// A correction that fails partway leaves the earlier ones as they were.
func TestNameFixIsAllOrNothing(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	if err := h.store.saveNameFix(t.Context(), 2, ids[0], "Nintendo", "same", "Osaka", time.Now()); err != nil {
		t.Fatal(err)
	}
	tasteExec(t, h.store, "CREATE TRIGGER stop_fix BEFORE INSERT ON name_fixes BEGIN SELECT raise(ABORT,'stop'); END")
	if err := h.store.saveNameFix(t.Context(), 2, ids[0], "Osaka", "same", "Kansai", time.Now()); err == nil {
		t.Fatal("the trigger did nothing")
	}
	var same string
	if err := h.store.DB.QueryRow("SELECT same_as FROM name_fixes WHERE user_id=2").Scan(&same); err != nil || same != "Osaka" {
		t.Errorf("%q %v", same, err)
	}
	if err := h.store.saveNameFix(t.Context(), 2, 1<<40, "Osaka", "thing", "", time.Now()); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("a story that is not there: %v", err)
	}
}
