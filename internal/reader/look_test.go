// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	skyFeed  = "https://sky.example.net/feed"
	loafFeed = "https://loaf.example.net/feed"
)

// Two subjects, told without the words of the interests they belong to.
var (
	skyStories = []Entry{
		{Title: "Webb telescope spots the most distant galaxy yet", Body: "Astronomers used the NASA telescope to study light from far away galaxies."},
		{Title: "Hubble telescope’s new view of a dying star", Body: "The nebula glows in images from NASA’s orbiting observatory, say astronomers."},
	}
	loafStories = []Entry{
		{Title: "The baker’s guide to sourdough", Body: "Flour, yeast and salt make a dough. Let the loaves rise and bake them until golden."},
		{Title: "A letter from the editor", Body: "Thank you for reading this year."},
	}
)

// lookWorld has two directory sources that nobody follows, and a source that
// members 2 and 3 follow with a story on each subject.
func lookWorld(t *testing.T) (*harness, Feed) {
	t.Helper()
	h := webHarness(t)
	h.app.Fetcher.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Error("the page asked for", r.URL)
		return nil, fmt.Errorf("network")
	})
	now := time.Now()
	h.app.Catalog = []Suggestion{
		{Title: "Sky notes", URL: skyFeed, Category: "Science", Language: "English"},
		{Title: "Loaf letter", URL: loafFeed, Category: "Science", Language: "English"},
	}
	for address, stories := range map[string][]Entry{skyFeed: skyStories, loafFeed: loafStories} {
		list := slices.Clone(stories)
		for i := range list {
			list[i].Key = strconv.Itoa(i)
			list[i].URL = strings.TrimSuffix(address, "feed") + strconv.Itoa(i)
			list[i].Published = now.Add(-time.Duration(i+1) * time.Hour).Unix()
		}
		tasteExec(t, h.store, "INSERT INTO catalog_profiles(url) VALUES(?)", address)
		if err := h.store.saveProfileStories(t.Context(), address, list, "", "", now); err != nil {
			t.Fatal(err)
		}
	}
	h.app.forgetProfiles()
	paper := recommendationSource(t, h.store, 2, "paper", false)
	if err := h.store.Subscribe(t.Context(), 3, []Feed{{URL: paper.URL}}, false); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Space telescopes explained", "Bread baking in winter", "Parking fees go up"} {
		recommendationStory(t, h.store, paper.ID, 0, s, now.Add(-3*time.Hour))
	}
	return h, paper
}

func lookTitles(t *testing.T, h *harness, uid int64) []string {
	t.Helper()
	v, err := h.app.lookStories(t.Context(), uid, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	titles := make([]string, len(v.Stories))
	for i, s := range v.Stories {
		titles[i] = s.Title
	}
	slices.Sort(titles)
	return titles
}

func lookInterests(t *testing.T, h *harness, uid int64, phrases ...string) {
	t.Helper()
	for _, phrase := range phrases {
		if err := h.store.saveInterest(t.Context(), uid, phrase); err != nil {
			t.Fatal(err)
		}
	}
}

func lookID(t *testing.T, h *harness, title string) string {
	t.Helper()
	var id int64
	if err := h.store.DB.QueryRow("SELECT id FROM entries WHERE title=?", title).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10)
}

func TestLookMixesFollowedAndOtherPlaces(t *testing.T) {
	t.Parallel()
	h, _ := lookWorld(t)
	lookInterests(t, h, 2, "space telescopes")
	w := h.request(2, "GET", lookPath, nil)
	body := w.Body.String()
	if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal(w.Code, w.Header())
	}
	for _, want := range []string{
		"Space telescopes explained", "Mentions “space telescopes” in the headline",
		"Webb telescope spots", "Looks like it’s about “space telescopes”", "You don’t follow this source",
		`<input type="hidden" name="pick" value="` + skyFeed + `">`, `action="/discover/follow"`, "Follow this source",
		"Less like this", `href="https://sky.example.net/0"`, `aria-current="page">Worth a look`, "That’s all of them.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, no := range []string{"sourdough", "Bread baking in winter", "Parking fees", "Next page", "data-auto-read", "/read-page"} {
		if strings.Contains(body, no) {
			t.Errorf("shows %q", no)
		}
	}
	// Following the source is one press, and its stories stop being new.
	h.app.Fetcher.Client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, fmt.Errorf("network") })
	if w := h.request(2, "POST", "/discover/follow", url.Values{"pick": {skyFeed}}); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := lookTitles(t, h, 2); !slices.Equal(got, []string{"Space telescopes explained"}) {
		t.Errorf("after following: %q", got)
	}
}

// The same stories make a different list for each member, and nothing one does
// reaches the other's.
func TestLookIsEachMembersOwn(t *testing.T) {
	t.Parallel()
	h, _ := lookWorld(t)
	lookInterests(t, h, 2, "space telescopes")
	lookInterests(t, h, 3, "bread baking")
	sky, bread := lookTitles(t, h, 2), lookTitles(t, h, 3)
	if len(sky) != 3 || len(bread) != 2 {
		t.Fatalf("%q\n%q", sky, bread)
	}
	for _, title := range sky {
		if slices.Contains(bread, title) {
			t.Errorf("both have %q", title)
		}
	}
	// With the same interests, what each wants less of still sets them apart.
	lookInterests(t, h, 3, "space telescopes")
	both := lookTitles(t, h, 3)
	form := url.Values{"kind": {"less"}, "url": {"https://sky.example.net/0"}, "title": {skyStories[0].Title}, "source": {"Sky notes"}, "source_key": {skyFeed}}
	w := h.request(3, "POST", lookChoicesPath, form)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := lookTitles(t, h, 2); !slices.Equal(got, sky) {
		t.Errorf("another member's choice changed the list: %q", got)
	}
	if got := lookTitles(t, h, 3); slices.Contains(got, skyStories[0].Title) || len(got) >= len(both) || !slices.Contains(got, "Bread baking in winter") {
		t.Errorf("the choice did nothing, or too much: %q", got)
	}
	if page := h.request(2, "GET", lookChoicesPath, nil).Body.String(); strings.Contains(page, "Webb telescope") {
		t.Error("another member's choices are shown")
	}
	id := strings.TrimPrefix(w.Header().Get("Location"), lookPath+"?did=")
	if w := h.request(2, "POST", lookChoicesPath+"/"+id+"/undo", nil); w.Code != 404 {
		t.Error("undid another member's choice", w.Code)
	}
	if page := h.request(2, "GET", lookPath+"?did="+id, nil); page.Code != 200 || strings.Contains(page.Body.String(), "look-did") {
		t.Error("told a member about another's choice")
	}
	if w := h.request(3, "POST", lookChoicesPath+"/"+id+"/undo", url.Values{"from": {"choices"}}); w.Code != 303 || w.Header().Get("Location") != lookChoicesPath+"?notice=look-undone" {
		t.Error("could not undo", w.Code)
	}
	if got := lookTitles(t, h, 3); !slices.Equal(got, both) {
		t.Errorf("undoing did not bring the list back: %q", got)
	}
}

func TestLookForANewMember(t *testing.T) {
	t.Parallel()
	h, paper := lookWorld(t)
	if err := h.store.Unsubscribe(t.Context(), 3, paper.ID, false); err != nil {
		t.Fatal(err)
	}
	w := h.request(3, "GET", lookPath, nil)
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "look-story\"") || !strings.Contains(body, "Add an interest or two") || !strings.Contains(body, `id="reading-interest"`) || strings.Count(body, `id="saved-interests"`) != 1 {
		t.Fatal("a new member is not asked for interests", w.Code)
	}
	// One interest is enough, before following anything.
	if w := h.request(3, "POST", "/sources/search/save", url.Values{"interest": {"space telescopes"}, "from": {"interests"}}); w.Header().Get("Location") != lookPath+"#saved-interests" {
		t.Fatal(w.Code, w.Header())
	}
	if got := lookTitles(t, h, 3); len(got) == 0 || slices.Contains(got, "Space telescopes explained") {
		t.Errorf("%q", got)
	}
}

func TestLessLikeThisLeavesEverythingElseAlone(t *testing.T) {
	t.Parallel()
	h, _ := lookWorld(t)
	lookInterests(t, h, 2, "space telescopes")
	state := func() string {
		var unread, read, skipped, follows int
		if err := h.store.DB.QueryRow("SELECT (SELECT count(*) FROM states WHERE read=1),(SELECT count(*) FROM states WHERE skipped=1),(SELECT count(*) FROM subscriptions)").Scan(&read, &skipped, &follows); err != nil {
			t.Fatal(err)
		}
		list, _, err := h.store.Entries(t.Context(), 2, Filter{View: "unread"})
		if err != nil {
			t.Fatal(err)
		}
		unread = len(list)
		return fmt.Sprint(unread, read, skipped, follows, h.request(2, "GET", "/reading", nil).Code)
	}
	before := state()
	id := lookID(t, h, "Space telescopes explained")
	w := h.request(2, "POST", lookChoicesPath, url.Values{"kind": {"less"}, "entry": {id}})
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	page := h.request(2, "GET", w.Header().Get("Location"), nil).Body.String()
	if !strings.Contains(page, "“Space telescopes explained” is off this page") || !strings.Contains(page, ">Undo<") || !strings.Contains(page, "Nothing from paper here") || !strings.Contains(page, `href="/worth-a-look/choices"`) {
		t.Error("the page does not say what the choice did")
	}
	if slices.Contains(lookTitles(t, h, 2), "Space telescopes explained") {
		t.Error("the story is still there")
	}
	if after := state(); after != before {
		t.Errorf("before %s, after %s", before, after)
	}
	// Choosing twice is one choice.
	again := h.request(2, "POST", lookChoicesPath, url.Values{"kind": {"less"}, "entry": {id}})
	if again.Header().Get("Location") != w.Header().Get("Location") {
		t.Error("a second choice was made")
	}
	// A whole source, only when asked for.
	if w := h.request(2, "POST", lookChoicesPath, url.Values{"kind": {"source"}, "source_key": {skyFeed}, "source": {"Sky notes"}}); w.Code != 303 {
		t.Fatal(w.Code)
	}
	if got := lookTitles(t, h, 2); len(got) != 0 {
		t.Errorf("%q", got)
	}
	review := h.request(2, "GET", lookChoicesPath, nil).Body.String()
	if !strings.Contains(review, "Nothing from Sky notes") || !strings.Contains(review, "Less like “Space telescopes explained”") {
		t.Error("the choices can't be looked over")
	}
}

func TestLookKeepsMutesSkipsAndWhatMembersHave(t *testing.T) {
	t.Parallel()
	h, paper := lookWorld(t)
	lookInterests(t, h, 2, "space telescopes")
	all := lookTitles(t, h, 2)
	webb := skyStories[0].Title
	if len(all) != 3 || !slices.Contains(all, webb) {
		t.Fatalf("%q", all)
	}
	without := func(name, make, undo string, args ...any) {
		t.Helper()
		tasteExec(t, h.store, make, args...)
		if got := lookTitles(t, h, 2); slices.Contains(got, webb) {
			t.Errorf("%s: still there", name)
		}
		tasteExec(t, h.store, undo)
		if got := lookTitles(t, h, 2); !slices.Equal(got, all) {
			t.Errorf("%s: %q did not come back", name, got)
		}
	}
	if err := h.store.muteTopic(t.Context(), 2, "galaxy", "galaxy"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(lookTitles(t, h, 2), webb) {
		t.Error("a muted topic was shown")
	}
	tasteExec(t, h.store, "DELETE FROM muted_topics")
	without("no link", "UPDATE catalog_profile_stories SET link='' WHERE key='0'", "UPDATE catalog_profile_stories SET link='https://sky.example.net/0' WHERE key='0' AND url='"+skyFeed+"'")
	without("too old", "UPDATE catalog_profile_stories SET published=published-15*86400 WHERE key='0'", "UPDATE catalog_profile_stories SET published=published+15*86400 WHERE key='0'")
	without("skipped", "INSERT INTO look_choices(user_id,kind,key,title,opening,source,source_key,created) VALUES(2,'skip','https://sky.example.net/0','','','','',1)", "DELETE FROM look_choices")
	without("already had", "INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(?,'copy','Elsewhere','https://sky.example.net/0?utm_source=feed','',?)", "DELETE FROM entries WHERE key='copy'", paper.ID, time.Now().Unix())
	if err := h.store.addMutedKeyword(t.Context(), 2, "galaxy", false, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(lookTitles(t, h, 2), webb) {
		t.Error("a word muted everywhere was shown")
	}
	tasteExec(t, h.store, "DELETE FROM muted_keywords")
	for _, change := range []func(*Suggestion){func(s *Suggestion) { s.Language = "Japanese" }, func(s *Suggestion) { s.Category = "Not enabled" }} {
		old := h.app.Catalog
		h.app.Catalog = slices.Clone(old)
		change(&h.app.Catalog[0])
		if slices.Contains(lookTitles(t, h, 2), webb) {
			t.Error("shows a source the directory would not")
		}
		h.app.Catalog = old
	}
	// Skipping and muting followed stories work as they do elsewhere.
	id, _ := strconv.ParseInt(lookID(t, h, "Space telescopes explained"), 10, 64)
	for _, field := range []string{"skipped", "read", "saved"} {
		if err := h.store.SetState(t.Context(), 2, id, field, true); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(lookTitles(t, h, 2), "Space telescopes explained") {
			t.Errorf("a story that is %s is shown", field)
		}
		if err := h.store.SetState(t.Context(), 2, id, field, false); err != nil {
			t.Fatal(err)
		}
	}
}

// A word with two meanings is settled by the member, for them alone.
func TestLookUsesTheMeaningAMemberGave(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	paper := recommendationSource(t, h.store, 2, "paper", false)
	if err := h.store.Subscribe(t.Context(), 3, []Feed{{URL: paper.URL}}, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	probe := "A probe reaches Mercury"
	river := "Mercury found in river fish"
	for title, body := range map[string]string{probe: "The spacecraft will orbit the planet and map its craters.", river: "Water pollution from old gold mines reached the fish, a health study says."} {
		tasteExec(t, h.store, "INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(?,?,?,?,?,?)", paper.ID, title, title, "https://paper.example.net/"+url.PathEscape(title), body, now.Add(-time.Hour).Unix())
	}
	lookInterests(t, h, 2, "mercury")
	lookInterests(t, h, 3, "mercury")
	set := func(about string) int {
		return h.request(2, "POST", "/interests/about", url.Values{"interest": {"mercury"}, "about": {about}}).Code
	}
	for about, want := range map[string]string{"planet": probe, "fish": river} {
		if code := set(about); code != 303 {
			t.Fatal(code)
		}
		if got := lookTitles(t, h, 2); !slices.Equal(got, []string{want}) {
			t.Errorf("%s: %q", about, got)
		}
		if page := h.request(2, "GET", lookPath, nil).Body.String(); !strings.Contains(page, "Mentions “mercury” ("+about+") in the headline") {
			t.Errorf("%s: the reason leaves out the meaning", about)
		}
	}
	if got := lookTitles(t, h, 3); len(got) != 2 {
		t.Errorf("another member's meaning was used: %q", got)
	}
	if set(" "); len(lookTitles(t, h, 2)) != 2 {
		t.Error("the meaning can't be taken back")
	}
	for name, form := range map[string]url.Values{
		"long": {"interest": {"mercury"}, "about": {strings.Repeat("a", 61)}}, "two": {"interest": {"mercury"}, "about": {"a", "b"}},
		"none": {"interest": {"mercury"}}, "marks": {"interest": {"mercury"}, "about": {"--"}}, "no interest": {"about": {"a"}}, "null": {"interest": {"mercury"}, "about": {"a\x00"}},
	} {
		if w := h.request(2, "POST", "/interests/about", form); w.Code != 400 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := h.request(2, "POST", "/interests/about", url.Values{"interest": {"not saved"}, "about": {"a"}}); w.Code != 404 {
		t.Error(w.Code)
	}
}

func TestLookShowsWhatSeveralSourcesLinkTo(t *testing.T) {
	t.Parallel()
	h, _ := lookWorld(t)
	now := time.Now().Unix()
	for i, host := range []string{"one-example.org", "two-example.org"} {
		f := recommendationSource(t, h.store, 2, host, false)
		tasteExec(t, h.store, "UPDATE feeds SET url=? WHERE id=?", "https://"+host+"/feed", f.ID)
		f.URL = "https://" + host + "/feed"
		story := repeatStory(host, "Notes "+strconv.Itoa(i), now-60)
		story.URL = "https://" + host + "/notes"
		story.BodyHTML = `<a href="https://world-example.org/lenses">A visit to the lens maker</a><a href="https://world-example.org/x">this one</a><a href="https://github.com/a/b">A tool for cutting lenses</a><a href="https://world-example.org/">The home of lens makers</a>`
		if i == 0 {
			story.BodyHTML += `<a href="https://lone-example.org/story">Only one links to this</a>`
		}
		applyRepeatStories(t, h.store, f, story)
	}
	body := h.request(2, "GET", lookPath, nil).Body.String()
	if !strings.Contains(body, "A visit to the lens maker") || !strings.Contains(body, "2 of your sources link to it: two-example.org and one-example.org") ||
		!strings.Contains(body, `action="/discover/compare"`) || !strings.Contains(body, `name="website" value="1"`) || !strings.Contains(body, `name="pick" value="https://world-example.org"`) {
		t.Error("the shared link is missing or can't be followed")
	}
	for _, no := range []string{"Only one links", "this one", "A tool for cutting", "The home of"} {
		if strings.Contains(body, no) {
			t.Errorf("shows %q", no)
		}
	}
	if strings.Contains(h.request(3, "GET", lookPath, nil).Body.String(), "lens maker") {
		t.Error("another member sees what these sources link to")
	}
	recommendationSource(t, h.store, 2, "lenses", false)
	tasteExec(t, h.store, "UPDATE feeds SET url='https://world-example.org/feed' WHERE title='lenses'")
	if slices.Contains(lookTitles(t, h, 2), "A visit to the lens maker") {
		t.Error("a followed site is called new")
	}
}

func TestLookUsesFrontPagesOnlyWhenTheyAreOn(t *testing.T) {
	t.Parallel()
	h, _ := lookWorld(t)
	lookInterests(t, h, 2, "space telescopes")
	now := time.Now().UTC()
	frontAdd(t, h.store, frontHN, "7", now, "Building space telescopes at home", "https://maker-example.org/telescope", 300)
	frontAdd(t, h.store, frontHN, "8", now, "Parking fees explained", "https://parking-example.org/fees", 900)
	const title = "Building space telescopes at home"
	if slices.Contains(lookTitles(t, h, 2), title) {
		t.Fatal("front pages are off")
	}
	if err := h.store.SetFrontPages(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	body := h.request(2, "GET", lookPath, nil).Body.String()
	if !strings.Contains(body, title) || !strings.Contains(body, "From Hacker News") || strings.Contains(body, "Parking fees explained") {
		t.Error("the front page story about the interest is missing, or another is there")
	}
	var picks int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM frontpage_picks").Scan(&picks); err != nil || picks != 0 {
		t.Error("looking changed the front pages", picks, err)
	}
}

func TestLookChoicesRefuseBadInput(t *testing.T) {
	t.Parallel()
	h, _ := lookWorld(t)
	good := func() url.Values {
		return url.Values{"kind": {"less"}, "url": {"https://sky.example.net/0"}, "title": {"T"}, "source": {"S"}, "source_key": {skyFeed}}
	}
	for name, change := range map[string]func(url.Values){
		"no kind":         func(v url.Values) { v.Del("kind") },
		"another kind":    func(v url.Values) { v.Set("kind", "everything") },
		"two kinds":       func(v url.Values) { v.Add("kind", "skip") },
		"script address":  func(v url.Values) { v.Set("url", "javascript:alert(1)") },
		"local address":   func(v url.Values) { v.Set("url", "http://127.0.0.1/") },
		"no source":       func(v url.Values) { v.Del("source_key") },
		"long title":      func(v url.Values) { v.Set("title", strings.Repeat("t", 2049)) },
		"null":            func(v url.Values) { v.Set("title", "a\x00b") },
		"entry not a one": func(v url.Values) { v.Set("entry", "one") },
		"negative entry":  func(v url.Values) { v.Set("entry", "-1") },
		"skip of entry":   func(v url.Values) { v.Set("entry", "1"); v.Set("kind", "skip") },
	} {
		form := good()
		change(form)
		if w := h.request(2, "POST", lookChoicesPath, form); w.Code != 400 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	private := recommendationSource(t, h.store, 1, "private", false)
	id := recommendationStory(t, h.store, private.ID, 0, "Not for member two", time.Now())
	if w := h.request(2, "POST", lookChoicesPath, url.Values{"kind": {"less"}, "entry": {strconv.FormatInt(id, 10)}}); w.Code != 404 {
		t.Error("named a story the member can't see", w.Code)
	}
	form := good()
	form.Set("title", `<img src=x onerror=alert(1)>Hello & "bye"`)
	form.Set("source", strings.Repeat("é", 900))
	w := h.request(2, "POST", lookChoicesPath, form)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if page := h.request(2, "GET", w.Header().Get("Location"), nil).Body.String(); strings.Contains(page, "<img src=x") {
		t.Error("a title became markup")
	}
	for _, query := range []string{"?did=x", "?did=1&did=2", "?did=99999999999999999999", "?did=%zz"} {
		if w := h.request(2, "GET", lookPath+query, nil); w.Code != 400 {
			t.Errorf("%s: %d", query, w.Code)
		}
	}
	if w := h.request(2, "GET", lookPath+"?did=-5", nil); w.Code != 200 {
		t.Error(w.Code)
	}
	for _, id := range []string{"0", "x", "-1", "999999"} {
		if w := h.request(2, "POST", lookChoicesPath+"/"+id+"/undo", nil); w.Code != 404 {
			t.Errorf("undo %s: %d", id, w.Code)
		}
	}
}

func TestLookOpeningEndsBetweenWords(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{"short": "short", strings.Repeat("harbor ", 60): strings.TrimSpace(strings.Repeat("harbor ", 34)) + "…", strings.Repeat("é", 300): strings.Repeat("é", 240) + "…"} {
		if got := lookOpening(body); got != want {
			t.Errorf("%q", got)
		}
	}
}

func TestLookRoutes(t *testing.T) {
	t.Parallel()
	h, _ := lookWorld(t)
	for _, c := range []struct {
		method, path string
		member, none int
	}{
		{"GET", lookPath, 200, 303}, {"GET", lookChoicesPath, 200, 303}, {"POST", lookPath, 405, 303},
		{"POST", lookChoicesPath, 400, 303}, {"POST", lookChoicesPath + "/1/undo", 404, 303}, {"GET", lookChoicesPath + "/1/undo", 405, 303},
		{"POST", "/interests/about", 400, 303}, {"GET", "/answers", 404, 303},
	} {
		if w := h.request(2, c.method, c.path, nil); w.Code != c.member {
			t.Errorf("%s %s: %d for a member, want %d", c.method, c.path, w.Code, c.member)
		}
		if w := h.request(0, c.method, c.path, nil); w.Code == 200 || w.Code == 404 && c.path != "/answers" {
			t.Errorf("%s %s: %d for nobody", c.method, c.path, w.Code)
		}
	}
	for _, path := range []string{lookChoicesPath, lookChoicesPath + "/1/undo", "/interests/about"} {
		if w := h.request(2, "POST", path, url.Values{"csrf": {"wrong"}}); w.Code != 403 {
			t.Errorf("%s without its token: %d", path, w.Code)
		}
	}
}

func TestLookChoicesHaveALimitAndSkipsExpire(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now()
	add := func(kind string, i int, at time.Time) error {
		_, err := s.keepLookChoice(t.Context(), 2, lookChoice{Kind: kind, Key: fmt.Sprint(i)}, at)
		return err
	}
	for i := range maxLookChoices {
		if err := add(lessLike, i, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := add(skipNew, 1, now.Add(-skipsKept-time.Hour)); err != nil {
		t.Fatal(err)
	}
	// A choice that is refused changes nothing, not even old skips.
	if err := add(lessLike, maxLookChoices, now); err != errLookChoiceLimit {
		t.Error(err)
	}
	count := func(kind string) (n int) {
		if err := s.DB.QueryRow("SELECT count(*) FROM look_choices WHERE kind=?", kind).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count(lessLike) != maxLookChoices || count(skipNew) != 1 {
		t.Error("a refused choice left something behind")
	}
	if err := add(skipNew, 2, now); err != nil || count(skipNew) != 1 {
		t.Error("an old skip was kept", err)
	}
	if _, err := s.keepLookChoice(t.Context(), 3, lookChoice{Kind: lessLike, Key: "1"}, now); err != nil {
		t.Error("one member's choices count against another", err)
	}
	// A failure in the middle leaves the old skips where they were.
	tasteExec(t, s, "UPDATE look_choices SET created=1 WHERE kind='skip'; CREATE TRIGGER no_more BEFORE INSERT ON look_choices BEGIN SELECT RAISE(ABORT,'no'); END")
	if err := add(skipNew, 3, now); err == nil || count(skipNew) != 1 {
		t.Error("a failed choice changed the others", err)
	}
	tasteExec(t, s, "DELETE FROM users WHERE id=3")
	var left int
	if err := s.DB.QueryRow("SELECT count(*) FROM look_choices WHERE user_id=3").Scan(&left); err != nil || left != 0 {
		t.Error("choices outlived their member")
	}
}

// Whatever a member's choices are, each leaves out at most its own story and a
// few others, and none adds a story or changes its order without reason.
func TestLookChoicesProperty(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	net, err := h.app.lookReader(t.Context(), 2, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	words := strings.Fields("comet galaxy star moon orbit bread flour oven yeast salt parking council tax road bridge")
	random := rand.New(rand.NewPCG(3, 7))
	for range 60 {
		var stories []lookStory
		for i := range 120 {
			title := ""
			for range 1 + random.IntN(3) {
				title += words[random.IntN(5+5*random.IntN(3))] + " "
			}
			s := lookStory{Key: fmt.Sprint(i), SourceKey: fmt.Sprint("s", random.IntN(4)), rank: random.Float64() * 5, sense: net.net.Sense(title, "")}
			s.Title = title
			stories = append(stories, s)
		}
		var choices []lookChoice
		for range random.IntN(4) {
			s := stories[random.IntN(len(stories))]
			choices = append(choices, lookChoice{Kind: lessLike, Key: s.Key, sense: s.sense})
		}
		got := applyLookChoices(slices.Clone(stories), choices)
		if len(got) < len(stories)-len(choices)*(1+leftOutMost) || len(choices) == 0 && len(got) != len(stories) {
			t.Fatalf("%d choices left %d of %d stories", len(choices), len(got), len(stories))
		}
		for _, s := range got {
			before := stories[slices.IndexFunc(stories, func(o lookStory) bool { return o.Key == s.Key })]
			if s.rank > before.rank || s.rank < before.rank-lowerBy-1e-9 {
				t.Fatalf("rank went from %f to %f", before.rank, s.rank)
			}
			for _, c := range choices {
				if s.Key == c.Key {
					t.Fatal("a story the member turned down is still there")
				}
			}
		}
		out := chooseStories(got)
		news, sources := 0, map[string]int{}
		for i, s := range out {
			sources[s.SourceKey]++
			if s.ID == 0 {
				news++
			}
			if i > 0 && out[i-1].rank < s.rank {
				t.Fatal("not in order")
			}
			if sources[s.SourceKey] > lookPerSource || news > lookNew || i >= lookLimit {
				t.Fatal("the page is not varied or too long")
			}
		}
	}
}

func TestChooseStoriesIsVaried(t *testing.T) {
	t.Parallel()
	add := func(n int, id int64, subject string, learned bool, rank float64) (out []lookStory) {
		for i := range n {
			s := lookStory{Key: fmt.Sprint(id, subject, i), SourceKey: fmt.Sprint(id, subject, i), subject: subject, learned: learned, rank: rank - float64(i)/100}
			if s.ID = id; id != 0 {
				s.ID += int64(i)
			}
			out = append(out, s)
		}
		return out
	}
	count := func(list []lookStory, is func(lookStory) bool) (n int) {
		for _, s := range list {
			if is(s) {
				n++
			}
		}
		return n
	}
	known := func(s lookStory) bool { return s.ID != 0 }
	// Followed stories that rank higher still leave room for new ones.
	got := chooseStories(append(add(20, 1, "a", false, 9), add(20, 0, "a", false, 2)...))
	if len(got) != lookLimit || count(got, known) != lookKnown {
		t.Errorf("%d stories, %d followed", len(got), count(got, known))
	}
	// With nothing new to show, followed ones fill the page. New ones never do.
	if got := chooseStories(add(20, 1, "a", false, 9)); len(got) != lookLimit {
		t.Error(len(got))
	}
	if got := chooseStories(add(20, 0, "a", false, 9)); len(got) != lookNew {
		t.Error(len(got))
	}
	// Several interests share the page, and other reasons stay a side dish.
	got = chooseStories(slices.Concat(add(9, 1, "a", false, 9), add(9, 100, "b", false, 5), add(9, 200, "c", false, 4), add(9, 0, "", false, 8)))
	if a, side := count(got, func(s lookStory) bool { return s.subject == "a" }), count(got, func(s lookStory) bool { return s.subject == "" }); a != lookPerInterest || side != lookAside {
		t.Errorf("%d about a, %d for another reason", a, side)
	}
	learned := func(s lookStory) bool { return s.learned }
	if got := chooseStories(append(add(9, 1, "a", true, 9), add(9, 100, "b", false, 1)...)); count(got, learned) != lookLearned {
		t.Error("learned topics crowd out saved ones", count(got, learned))
	}
	if got := chooseStories(add(9, 1, "a", true, 9)); count(got, learned) != 9 {
		t.Error("learned topics are held back with nothing saved", count(got, learned))
	}
	if got := chooseStories(nil); len(got) != 0 {
		t.Error(got)
	}
}

func TestSensesAreReadInTheBackground(t *testing.T) {
	t.Parallel()
	h, _ := lookWorld(t)
	if err := h.app.readSenses(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	have := len(h.app.senses.recent)
	if have != 7 {
		t.Errorf("read %d stories", have)
	}
	lookInterests(t, h, 2, "space telescopes")
	lookTitles(t, h, 2)
	if n := len(h.app.senses.recent); n != have {
		t.Errorf("the page had to read %d more", n-have)
	}
	net, _ := h.app.lookReader(t.Context(), 2, time.Now())
	if a, b := h.app.senses.of(net.net, "Boats", ""), h.app.senses.of(net.net, "Bread", ""); a == b {
		t.Error("a changed story kept its sense")
	}
	c := newSenseCache()
	for i := range sensesKept + 5 {
		c.recent[uint64(i)] = c.of(net.net, "", "")
	}
	c.of(net.net, "one more", "")
	if len(c.recent) > 1 || len(c.old) < sensesKept {
		t.Error("the cache does not turn over", len(c.recent), len(c.old))
	}
}

func TestDirectoryCheckKeepsLinks(t *testing.T) {
	t.Parallel()
	h, server, source := profileHarness(t)
	now := time.Now()
	server.reply = func(*http.Request) (int, string) {
		return 200, `<rss version="2.0"><channel><title>S</title><item><guid>1</guid><title>One</title><link>https://source.example.org/one</link><pubDate>` + now.Add(-time.Hour).Format(time.RFC1123Z) + `</pubDate></item></channel></rss>`
	}
	if _, err := h.app.refreshProfiles(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	var link string
	if err := h.store.DB.QueryRow("SELECT link FROM catalog_profile_stories WHERE url=?", source).Scan(&link); err != nil || link != "https://source.example.org/one" {
		t.Errorf("%q %v", link, err)
	}
	for raw, want := range map[string]string{"javascript:alert(1)": "", "": "", "http://127.0.0.1/x": "", "https://a-example.org/x": "https://a-example.org/x"} {
		if got := storyLink(raw); got != want {
			t.Errorf("%q: %q", raw, got)
		}
	}
}

func TestLookSchema(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	const insert = "INSERT INTO look_choices(user_id,kind,key,title,opening,source,source_key,created) VALUES("
	for _, values := range []string{"2,'more','k','','','','',1", "2,'less','','','','','',1", "99,'less','k','','','','',1", "2,'less','k',NULL,'','','',1",
		"2,'less','" + strings.Repeat("k", 2049) + "','','','','',1", "2,'less','k','" + strings.Repeat("t", 501) + "','','','',1", "2,'less','k','','" + strings.Repeat("o", 1001) + "','','',1", "2,'less','k','','','" + strings.Repeat("s", 201) + "','',1"} {
		if _, err := s.DB.Exec(insert + values + ")"); err == nil {
			t.Errorf("accepted %.40s", values)
		}
	}
	tasteExec(t, s, insert+"2,'less','k','','','','',1)")
	if _, err := s.DB.Exec(insert + "2,'less','k','','','','',2)"); err == nil {
		t.Error("the same choice twice")
	}
	if _, err := s.DB.Exec("INSERT INTO saved_interests(user_id,phrase,about) VALUES(2,'x','" + strings.Repeat("a", 61) + "')"); err == nil {
		t.Error("accepted a long meaning")
	}
}

func TestLookMigrationFromSchema36(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	want := schemaDump(t, s.DB)
	tasteExec(t, s, `DROP TABLE look_choices; ALTER TABLE catalog_profile_stories DROP COLUMN link; ALTER TABLE saved_interests DROP COLUMN about;
INSERT INTO saved_interests(user_id,phrase) VALUES(2,'radio');
INSERT INTO catalog_profiles(url,checked,etag,modified) VALUES('https://a-example.org/feed',5,'"tag"','then');
INSERT INTO catalog_profile_stories(url,key,title,body,published) VALUES('https://a-example.org/feed','1','Kept','',1);
CREATE TRIGGER stop BEFORE UPDATE ON catalog_profiles BEGIN SELECT RAISE(ABORT,'no'); END; PRAGMA user_version=36`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// An upgrade that fails changes nothing.
	if broken, err := OpenStore(s.Directory); err == nil {
		_ = broken.Close()
		t.Fatal("the upgrade did not fail")
	}
	repair, err := sql.Open("sqlite", databaseURI(filepath.Join(s.Directory, "reader.db")))
	if err != nil {
		t.Fatal(err)
	}
	var version, columns int
	if err := repair.QueryRow("SELECT (SELECT user_version FROM pragma_user_version),(SELECT count(*) FROM pragma_table_info('saved_interests') WHERE name='about')").Scan(&version, &columns); err != nil || version != 36 || columns != 0 {
		t.Errorf("a failed upgrade left version %d and %d columns: %v", version, columns, err)
	}
	if _, err := repair.Exec("DROP TRIGGER stop"); err != nil {
		t.Fatal(err)
	}
	_ = repair.Close()
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	got := schemaDump(t, upgraded.DB)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("upgraded schema differs:\n got %q\nwant %q", got, want)
	}
	var row string
	if err := upgraded.DB.QueryRow(`SELECT p.checked||'|'||p.etag||'|'||p.modified||'|'||s.title||'|'||s.link||'|'||(SELECT phrase||about FROM saved_interests) FROM catalog_profiles p JOIN catalog_profile_stories s ON s.url=p.url`).Scan(&row); err != nil || row != "5|||Kept||radio" {
		t.Errorf("%q %v", row, err)
	}
}
