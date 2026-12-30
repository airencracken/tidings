// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/tidings/internal/names"
)

func follow(t *testing.T, h *harness, uid int64, name string) string {
	t.Helper()
	w := h.request(uid, http.MethodPost, "/names/follow", url.Values{"name": {name}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/following/names/") {
		t.Fatalf("follow %q: %d %q", name, w.Code, w.Header().Get("Location"))
	}
	return w.Header().Get("Location")
}

func TestFollowAName(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	if page := shelfTitles(t, h, 2, "/names"); !strings.Contains(page, `aria-label="Follow Osaka"`) {
		t.Fatal("Who's in the news does not offer to follow")
	}
	path := follow(t, h, 2, "  Osaka ")
	if again := follow(t, h, 2, "osaka"); again != path {
		t.Errorf("following twice made %q and %q", path, again)
	}
	page := shelfTitles(t, h, 2, path)
	for _, want := range []string{"<h1>Osaka</h1>", "2 unread", "weather and games, part 0", "weather and games, part 1", "Stop following", "return_to=" + url.QueryEscape(path)} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(page, "Mentioned in") || strings.Index(page, "part 0") > strings.Index(page, "part 1") {
		t.Error("stories about the name are out of place")
	}
	if page := shelfTitles(t, h, 2, "/following"); !strings.Contains(page, "2 unread stories · Latest: weather and games, part 0") {
		t.Error("the index does not show the name")
	}
	if err := h.store.SetState(t.Context(), 2, ids[0], "read", true); err != nil {
		t.Fatal(err)
	}
	if page := shelfTitles(t, h, 2, "/following"); !strings.Contains(page, "1 unread story ·") {
		t.Error("a read story still counts")
	}
	for _, at := range []string{"/names", fmt.Sprintf("/story/%d", ids[0])} {
		if page := shelfTitles(t, h, 2, at); !strings.Contains(page, `<a href="`+path+`">Following`) {
			t.Errorf("%s offers the name again", at)
		}
	}
	if page := shelfTitles(t, h, 2, fmt.Sprintf("/story/%d?return_to=%s", ids[0], url.QueryEscape(path))); !strings.Contains(page, "the name you follow") {
		t.Error("the story does not lead back")
	}
	// Skipped stories leave, like everywhere else.
	if err := h.store.SetState(t.Context(), 2, ids[1], "skipped", true); err != nil {
		t.Fatal(err)
	}
	if page := shelfTitles(t, h, 2, path); strings.Contains(page, "part 1") {
		t.Error("a skipped story is shown")
	}
	if w := h.request(2, http.MethodPost, path+"/remove", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/following" {
		t.Fatalf("remove: %d", w.Code)
	}
	if w := h.request(2, http.MethodGet, path, nil); w.Code != http.StatusNotFound {
		t.Errorf("removed follow: %d", w.Code)
	}
}

func TestFollowedNamesArePrivate(t *testing.T) {
	t.Parallel()
	h, _ := nameWorld(t)
	path := follow(t, h, 2, "Osaka")
	if w := h.request(3, http.MethodGet, path, nil); w.Code != http.StatusNotFound {
		t.Errorf("another member reads it: %d", w.Code)
	}
	if w := h.request(3, http.MethodPost, path+"/remove", nil); w.Code != http.StatusNotFound {
		t.Errorf("another member removes it: %d", w.Code)
	}
	if page := shelfTitles(t, h, 3, "/following"); strings.Contains(page, "Osaka") {
		t.Error("another member's follow is listed")
	}
	// The same name for someone without those sources shows none of them.
	if page := shelfTitles(t, h, 3, follow(t, h, 3, "Osaka")); strings.Contains(page, "weather and games") || !strings.Contains(page, "No stories yet") {
		t.Error("stories from another member's sources")
	}
	if page := shelfTitles(t, h, 2, path); !strings.Contains(page, "<h1>Osaka</h1>") {
		t.Error("the owner lost the follow")
	}
	tasteExec(t, h.store, "DELETE FROM users WHERE id=3")
	var left int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM followed_names").Scan(&left); err != nil || left != 1 {
		t.Errorf("%d follows left, %v", left, err)
	}
}

func TestFollowedNameHonorsCorrections(t *testing.T) {
	t.Parallel()
	h, ids := nameWorld(t)
	path := follow(t, h, 2, "Osaka")
	if w := h.request(2, http.MethodPost, "/names/fix", nameFixForm(ids[0], "Osaka", "same", "Greater Osaka")); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if page := shelfTitles(t, h, 2, path); !strings.Contains(page, "2 unread") {
		t.Error("a follow made before the correction lost its stories")
	}
	whole := follow(t, h, 2, "osaka")
	if page := shelfTitles(t, h, 2, whole); whole == path || !strings.Contains(page, "<h1>Greater Osaka</h1>") || !strings.Contains(page, "2 unread") {
		t.Error("the corrected name is not the one followed")
	}
	if w := h.request(2, http.MethodPost, "/names/fix", nameFixForm(ids[0], "Nintendo", "none", "")); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if page := shelfTitles(t, h, 2, follow(t, h, 2, "Nintendo")); !strings.Contains(page, "No stories yet") {
		t.Error("words marked as no name have stories")
	}
}

func TestFollowNameRefusals(t *testing.T) {
	t.Parallel()
	h, _ := nameWorld(t)
	for _, form := range []url.Values{nil, {"name": {""}}, {"name": {"a", "b"}}, {"name": {"--"}}, {"name": {"a\nb"}}, {"name": {"\xff"}}, {"name": {strings.Repeat("a", 101)}}} {
		if w := h.request(2, http.MethodPost, "/names/follow", form); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", form, w.Code)
		}
	}
	for _, path := range []string{"/following/names/0", "/following/names/x", "/following/names/99"} {
		if w := h.request(2, http.MethodGet, path, nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d", path, w.Code)
		}
		if w := h.request(2, http.MethodPost, path+"/remove", nil); w.Code != http.StatusNotFound {
			t.Errorf("POST %s: %d", path, w.Code)
		}
	}
	evil := `<script>alert(1)</script>`
	if page := shelfTitles(t, h, 2, follow(t, h, 2, evil)); strings.Contains(page, evil) {
		t.Error("a name is not escaped")
	}
}

func TestFollowNameLimit(t *testing.T) {
	t.Parallel()
	s := webHarness(t).store
	for i := range maxFollowedNames {
		if _, err := s.followName(t.Context(), 2, fmt.Sprintf("Name %d", i), time.Now()); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := s.followName(t.Context(), 2, "One More", time.Now()); !errors.Is(err, errNameFollowLimit) {
		t.Errorf("over the limit: %v", err)
	}
	if _, err := s.followName(t.Context(), 2, "name 3", time.Now()); err != nil {
		t.Errorf("a name already followed: %v", err)
	}
	if _, err := s.followName(t.Context(), 3, "One More", time.Now()); err != nil {
		t.Errorf("another member: %v", err)
	}
}

func TestFillFollowedName(t *testing.T) {
	t.Parallel()
	story := func(id int64, title, text string, read bool) namedStory {
		return namedStory{mention: mention{ID: id, Story: title}, text: title + "\n" + text, read: read}
	}
	stories := []namedStory{
		story(1, "htmx is out", "", false),
		story(2, "other", "htmx, htmx and htmx", true),
		story(3, "passing", "it uses htmx here", false),
		story(4, "none", "htmxish", false),
	}
	ids := func(rows []nameStoryRow) (out []int64) {
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	f := followedName{Name: "htmx", key: "htmx"}
	f.fill(stories, nil, nil)
	if !slices.Equal(ids(f.About), []int64{1, 2}) || !slices.Equal(ids(f.Mentions), []int64{3}) || f.Unread != 1 {
		t.Errorf("words Tidings missed: about %v, mentions %v, unread %d", ids(f.About), ids(f.Mentions), f.Unread)
	}
	// A headline that only matches in another case is not the name.
	f = followedName{Name: "Sun", key: "sun"}
	f.fill([]namedStory{story(1, "the sun is out", "", false)}, nil, nil)
	if len(f.About)+len(f.Mentions) != 0 {
		t.Error("a common word counts as the name")
	}
	f = followedName{Name: "htmx", key: "htmx"}
	f.fill(stories, nil, map[string]names.Fix{"htmx": {Name: "htmx", Kind: names.None}})
	if len(f.About)+len(f.Mentions) != 0 {
		t.Error("a name corrected away has stories")
	}
	// A follow from before a correction finds the stories under the new name.
	f = followedName{Name: "htmx", key: "htmx"}
	f.fill(stories, map[string]*newsName{"hypermedia": {key: "hypermedia", stories: map[int64]bool{4: true}}}, map[string]names.Fix{"htmx": {Name: "htmx", SameAs: "Hypermedia"}})
	if len(f.About) != 0 || !slices.Equal(ids(f.Mentions), []int64{4}) {
		t.Errorf("a corrected name: about %v, mentions %v", ids(f.About), ids(f.Mentions))
	}
	// A surname counted with the whole name is still found.
	all := map[string]*newsName{"ada lovelace": {key: "ada lovelace", also: []string{"lovelace"}, stories: map[int64]bool{2: true, 3: true}, about: map[int64]bool{2: true}}}
	f = followedName{Name: "Lovelace", key: "lovelace"}
	f.fill(stories, all, nil)
	if !slices.Equal(ids(f.About), []int64{2}) || !slices.Equal(ids(f.Mentions), []int64{3}) || f.Unread != 0 {
		t.Errorf("a joined name: about %v, mentions %v", ids(f.About), ids(f.Mentions))
	}
	if got := followOf(map[string]int64{"lovelace": 7}, all["ada lovelace"]); got != 7 {
		t.Errorf("follow of a joined name: %d", got)
	}
	many := make([]namedStory, maxFollowedNameStories+5)
	for i := range many {
		many[i] = story(int64(i+1), "htmx", "", false)
	}
	f = followedName{Name: "htmx", key: "htmx"}
	f.fill(many, nil, nil)
	if len(f.About) != maxFollowedNameStories || f.Unread != len(many) {
		t.Errorf("%d shown, %d unread", len(f.About), f.Unread)
	}
}

func TestJoinKeepsKeysAndAbout(t *testing.T) {
	t.Parallel()
	n := func(key string, id int64, also ...string) *newsName {
		return &newsName{key: key, also: also, publishers: map[string]bool{}, stories: map[int64]bool{id: true}, about: map[int64]bool{id: true}}
	}
	whole := n("a b", 1)
	whole.join(n("b", 2, "c"))
	if !slices.Equal(whole.also, []string{"b", "c"}) || !whole.about[1] || !whole.about[2] {
		t.Errorf("also %q, about %v", whole.also, whole.about)
	}
}

func TestFollowedNameSchema(t *testing.T) {
	t.Parallel()
	s := webHarness(t).store
	for _, values := range []string{"2,'','x',1", "2,'x','',1", "99,'x','x',1", "2,'x',NULL,1", "2,'" + strings.Repeat("k", 201) + "','x',1", "2,'x','" + strings.Repeat("n", 101) + "',1"} {
		if _, err := s.DB.Exec("INSERT INTO followed_names(user_id,key,name,created) VALUES(" + values + ")"); err == nil {
			t.Errorf("accepted %.40s", values)
		}
	}
	tasteExec(t, s, "INSERT INTO followed_names(user_id,key,name,created) VALUES(2,'x','X',1)")
	if _, err := s.DB.Exec("INSERT INTO followed_names(user_id,key,name,created) VALUES(2,'x','Y',1)"); err == nil {
		t.Error("a name can be followed twice")
	}
}

func TestFollowedNamesMigrationFromSchema35(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	want := schemaDump(t, s.DB)
	tasteExec(t, s, "DROP TABLE followed_names; DROP TABLE story_splits; PRAGMA user_version=35")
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

func FuzzCountName(f *testing.F) {
	f.Add("Osaka, Osaka", "Osaka")
	f.Add("aaa a", "a")
	f.Fuzz(func(t *testing.T, text, name string) {
		got := countName(text, name)
		if got < 0 || got > len(text) || (got > 0) != (names.Locate(text, name) >= 0) {
			t.Errorf("%d", got)
		}
	})
}
