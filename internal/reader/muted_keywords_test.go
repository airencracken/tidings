// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"time"
	"unicode"
)

func keywordRules(t testing.TB, rules ...any) string {
	t.Helper()
	var list [][2]any
	for i := 0; i < len(rules); i += 2 {
		words := interestWords(rules[i].(string))
		summary := 0
		if rules[i+1].(bool) {
			summary = 1
		}
		list = append(list, [2]any{words, summary})
	}
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMutedKeywordsMatchWholeWordsAcrossScripts(t *testing.T) {
	for _, c := range []struct {
		phrase, title, body string
		summary, want       bool
	}{
		{"cup", "World Cup final tonight", "", false, true},
		{"cup", "A new cupboard design", "", false, false},
		{"cup", "Cups of tea", "", false, false},
		{"CUP", "world cup", "", false, true},
		{"world cup", "The World  Cup: day one", "", false, true},
		{"world cup", "World news and a cup", "", false, false},
		{"new york", "New York-based startup", "", false, true},
		{"york", "Yorkshire puddings", "", false, false},
		{"Ångström", "ÅNGSTRÖM units explained", "", false, true},
		{"café", "Café opens", "", false, true},
		{"naïve", "naive approach", "", false, false},
		{"c++", "C++ 26 is out", "", false, true},
		{"東京", "東京都の天気", "", false, true},
		{"東京", "大阪の天気", "", false, false},
		{"election", "Weather today", "The election results are in.", false, false},
		{"election", "Weather today", "The election results are in.", true, true},
		{"election", "Weather today", "Re-elections soon.", true, false},
		{"straße", "STRASSE closed", "", false, false},
		{"Москва", "москва сегодня", "", false, true},
		{"d'art", "Objets d'art for sale", "", false, true},
	} {
		if got := keywordsMute(c.title, c.body, keywordRules(t, c.phrase, c.summary)); got != c.want {
			t.Errorf("%q in %q / %q (summary %v): got %v", c.phrase, c.title, c.body, c.summary, got)
		}
	}
	if keywordsMute("anything", "", "not json") || keywordsMute("anything", "", `[[1,2]]`) || keywordsMute("anything", "", `[["",0]]`) {
		t.Fatal("malformed rules muted a story")
	}
}

func TestCleanMutedKeywordLimits(t *testing.T) {
	for _, c := range []struct {
		raw   string
		valid bool
	}{
		{"storm", true},
		{"  World   Cup ", true},
		{strings.Repeat("a", maxMutedKeywordLen), true},
		{strings.Repeat("a", maxMutedKeywordLen+1), false},
		{"one two three four five six", true},
		{"one two three four five six seven", false},
		{"", false},
		{"   ", false},
		{"!!! ??? ...", false},
		{"bad\x00word", false},
		{"bad\u0007word", false},
		{"\xff\xfe", false},
	} {
		phrase, words, err := cleanMutedKeyword(c.raw)
		if (err == nil) != c.valid {
			t.Errorf("%q: %v", c.raw, err)
		}
		if err == nil && (phrase != strings.Join(strings.Fields(c.raw), " ") || words == "") {
			t.Errorf("%q cleaned to %q / %q", c.raw, phrase, words)
		}
	}
}

// keywordOracle checks whole-word phrase matching by splitting on anything
// that is not a letter or digit.
func keywordOracle(phrase, text string) bool {
	split := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	}
	want, words := split(phrase), split(text)
	if len(want) == 0 {
		return false
	}
	for i := 0; i+len(want) <= len(words); i++ {
		if slices.Equal(words[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

func TestMutedKeywordsMatchOracleProperty(t *testing.T) {
	vocab := []string{"storm", "Storm", "storms", "rain", "RAIN", "harbour", "cup", "world", "Élan", "élan", "zeta"}
	seps := []string{" ", "  ", ", ", "-", ": ", "'", "/", ".", "!"}
	check := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 11))
		var title strings.Builder
		for i := range 1 + r.IntN(8) {
			if i > 0 {
				title.WriteString(seps[r.IntN(len(seps))])
			}
			title.WriteString(vocab[r.IntN(len(vocab))])
		}
		var phrase []string
		for range 1 + r.IntN(2) {
			phrase = append(phrase, vocab[r.IntN(len(vocab))])
		}
		p := strings.Join(phrase, " ")
		return keywordsMute(title.String(), "", keywordRules(t, p, false)) == keywordOracle(p, title.String())
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 3000}); err != nil {
		t.Fatal(err)
	}
}

func FuzzMutedKeyword(f *testing.F) {
	for _, seed := range [][2]string{{"storm", "A storm arrives"}, {"c++", "C++"}, {"東京", "東京都"}, {`"]`, `x"]y`}, {"\xff", "\xfe"}} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, phrase, title string) {
		_, words, err := cleanMutedKeyword(phrase)
		if err != nil {
			return
		}
		data, _ := json.Marshal([][2]any{{words, 1}})
		_ = keywordsMute(title, title, string(data))
	})
}

// muteFixture gives alice (2) two sources in a group and bob (3) the same
// first source, with stories about storms and gardens.
func muteFixture(t *testing.T) (*harness, Feed, Feed, int64) {
	t.Helper()
	h := webHarness(t)
	s := h.store
	weather := recommendationSource(t, s, 2, "weather-desk", false)
	garden := recommendationSource(t, s, 2, "garden-desk", false)
	for _, uid := range []int64{1, 3} {
		if err := s.Subscribe(t.Context(), uid, []Feed{{URL: weather.URL}}, false); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	applyRepeatStories(t, s, weather,
		Entry{Key: "w1", Title: "Storm warning for the coast", URL: "https://example.org/w1", Body: "Bring in the boats.", Published: now - 10},
		Entry{Key: "w2", Title: "Sunny spells", URL: "https://example.org/w2", Body: "A storm may follow later.", Published: now - 20},
		Entry{Key: "w3", Title: "Brainstorming the forecast", URL: "https://example.org/w3", Body: "Nothing to see.", Published: now - 30})
	applyRepeatStories(t, s, garden,
		Entry{Key: "g1", Title: "Storm damage in the orchard", URL: "https://example.org/g1", Body: "Branches down.", Published: now - 15},
		Entry{Key: "g2", Title: "Planting bulbs", URL: "https://example.org/g2", Body: "Before the frost.", Published: now - 25})
	group, err := s.CreateGroup(t.Context(), User{ID: 2}, "Outdoors", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO feed_group_members(group_id,feed_id) VALUES(?,?)`, group, garden.ID); err != nil {
		t.Fatal(err)
	}
	return h, weather, garden, group
}

func shelfTitles(t *testing.T, h *harness, uid int64, path string) string {
	t.Helper()
	w := h.request(uid, http.MethodGet, path, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d", path, w.Code)
	}
	return w.Body.String()
}

func TestMutedWordsThroughRouter(t *testing.T) {
	h, weather, _, group := muteFixture(t)
	page := shelfTitles(t, h, 2, "/mutes")
	if !strings.Contains(page, `action="/mutes"`) || !strings.Contains(page, "Outdoors") || !strings.Contains(page, "weather-desk") {
		t.Fatal("mutes page lacks the form or scopes")
	}
	if !strings.Contains(shelfTitles(t, h, 2, "/"), `href="/mutes"`) {
		t.Fatal("reading table does not link to muted words")
	}
	if w := h.request(2, http.MethodPost, "/mutes", url.Values{"csrf": {"bad"}, "phrase": {"storm"}}); w.Code == http.StatusSeeOther {
		t.Fatal("muted without CSRF")
	}
	if w := h.request(2, http.MethodPost, "/mutes", url.Values{"phrase": {"Storm"}, "scope": {"everywhere"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("mute: %d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{"/", "/?view=all", fmt.Sprintf("/?group=%d", group), fmt.Sprintf("/?view=all&feed=%d", weather.ID)} {
		body := shelfTitles(t, h, 2, path)
		if strings.Contains(body, "Storm warning") || strings.Contains(body, "Storm damage") {
			t.Errorf("%s shows a muted headline", path)
		}
		if !strings.Contains(body, "Sunny spells") && !strings.Contains(path, "group") {
			t.Errorf("%s hid a story muted only in its summary", path)
		}
	}
	all := shelfTitles(t, h, 2, "/?view=all")
	if !strings.Contains(all, "Brainstorming the forecast") {
		t.Fatal("whole-word mute hid a longer word")
	}
	if !strings.Contains(all, `href="/?muted=1&amp;view=all">2 muted</a>`) {
		t.Fatal("shelf does not say how many stories were muted")
	}
	muted := shelfTitles(t, h, 2, "/?view=all&muted=1")
	if !strings.Contains(muted, "Storm warning") || !strings.Contains(muted, "Storm damage") || strings.Contains(muted, "Planting bulbs") || !strings.Contains(muted, "hidden by your") {
		t.Fatal("muted view does not show exactly the muted stories")
	}
	// The host and bob follow the same source and muted nothing.
	for _, uid := range []int64{1, 3} {
		if !strings.Contains(shelfTitles(t, h, uid, "/?view=all"), "Storm warning") {
			t.Fatalf("alice's mute hid member %d's story", uid)
		}
	}
	// Saved stories and search still show everything.
	storm := repeatID(t, h.store, weather, "w1")
	if err := h.store.SetState(t.Context(), 2, storm, "saved", true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shelfTitles(t, h, 2, "/?view=saved"), "Storm warning") || !strings.Contains(shelfTitles(t, h, 2, "/?view=search&q=storm"), "Storm warning") {
		t.Fatal("muted words hid a saved story or a search result")
	}
	// Removing the mute brings the stories back; bob cannot remove alice's.
	keywords, err := h.store.mutedKeywords(t.Context(), 2)
	if err != nil || len(keywords) != 1 || keywords[0].Phrase != "Storm" || !keywords[0].Everywhere {
		t.Fatal(keywords, err)
	}
	for _, uid := range []int64{1, 3} {
		if w := h.request(uid, http.MethodPost, fmt.Sprintf("/mutes/%d/remove", keywords[0].ID), nil); w.Code != http.StatusNotFound {
			t.Fatalf("member %d removed alice's mute: %d", uid, w.Code)
		}
	}
	if w := h.request(2, http.MethodPost, fmt.Sprintf("/mutes/%d/remove", keywords[0].ID), nil); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if !strings.Contains(shelfTitles(t, h, 2, "/?view=all"), "Storm damage") {
		t.Fatal("unmuting did not bring the story back")
	}
}

func TestMutedWordsSummaryAndScopes(t *testing.T) {
	h, weather, garden, group := muteFixture(t)
	s := h.store
	// Muting in summaries too hides the sunny story whose summary mentions it.
	if err := s.addMutedKeyword(t.Context(), 2, "storm", true, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(shelfTitles(t, h, 2, "/?view=all"), "Sunny spells") {
		t.Fatal("summary mute did not hide the story")
	}
	if _, err := s.DB.Exec(`DELETE FROM muted_keywords`); err != nil {
		t.Fatal(err)
	}
	// Scoped to the group: only the garden story goes.
	if err := s.addMutedKeyword(t.Context(), 2, "storm", false, false, nil, []int64{group}); err != nil {
		t.Fatal(err)
	}
	all := shelfTitles(t, h, 2, "/?view=all")
	if strings.Contains(all, "Storm damage") || !strings.Contains(all, "Storm warning") {
		t.Fatal("group-scoped mute applied to the wrong sources")
	}
	if _, err := s.DB.Exec(`DELETE FROM muted_keywords`); err != nil {
		t.Fatal(err)
	}
	// Scoped to a source.
	if err := s.addMutedKeyword(t.Context(), 2, "storm", false, false, []int64{weather.ID}, nil); err != nil {
		t.Fatal(err)
	}
	all = shelfTitles(t, h, 2, "/?view=all")
	if !strings.Contains(all, "Storm damage") || strings.Contains(all, "Storm warning") {
		t.Fatal("source-scoped mute applied to the wrong sources")
	}
	// A tag-based group scope follows the tag.
	if _, err := s.DB.Exec(`DELETE FROM muted_keywords`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO subscription_tags(user_id,feed_id,tag,position) VALUES(2,?,'yard',0)`, garden.ID); err != nil {
		t.Fatal(err)
	}
	tagGroup, err := s.CreateGroup(t.Context(), User{ID: 2}, "Yard", "yard", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.addMutedKeyword(t.Context(), 2, "storm", false, false, nil, []int64{tagGroup}); err != nil {
		t.Fatal(err)
	}
	if all = shelfTitles(t, h, 2, "/?view=all"); strings.Contains(all, "Storm damage") || !strings.Contains(all, "Storm warning") {
		t.Fatal("tag group scope applied to the wrong sources")
	}
	// The morning edition hides muted stories too.
	enableEdition(t, s, 2, 360)
	if _, err := s.DB.Exec(`UPDATE entries SET published=?`, editionStart(time.Now(), time.UTC, 360).Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if edition := shelfTitles(t, h, 2, "/edition"); strings.Contains(edition, "Storm damage") || !strings.Contains(edition, "Planting bulbs") {
		t.Fatal("edition shows a muted story")
	}
}

func TestMutedWordsRejectAdversarialInput(t *testing.T) {
	h, weather, _, group := muteFixture(t)
	bobGroup, err := h.store.CreateGroup(t.Context(), User{ID: 3}, "Bob's", "", false)
	if err != nil {
		t.Fatal(err)
	}
	other := recommendationSource(t, h.store, 3, "bob-only", false)
	for _, form := range []url.Values{
		{"phrase": {""}},
		{"phrase": {strings.Repeat("x", 61)}},
		{"phrase": {"a b c d e f g"}},
		{"phrase": {"..."}},
		{"phrase": {"storm", "rain"}},
		{"phrase": {"storm"}, "summary": {"yes"}},
		{"phrase": {"storm"}, "scope": {"somewhere"}},
		{"phrase": {"storm"}, "scope": {"chosen"}},
		{"phrase": {"storm"}, "scope": {"chosen"}, "group": {fmt.Sprint(bobGroup)}},
		{"phrase": {"storm"}, "scope": {"chosen"}, "feed": {fmt.Sprint(other.ID)}},
		{"phrase": {"storm"}, "scope": {"chosen"}, "feed": {"-4"}},
		{"phrase": {"storm"}, "scope": {"chosen"}, "group": {"x"}},
		{"phrase": {"storm"}, "scope": {"chosen"}, "feed": slices.Repeat([]string{fmt.Sprint(weather.ID)}, maxMutedScopes+1)},
	} {
		if w := h.request(2, http.MethodPost, "/mutes", form); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", form, w.Code)
		}
	}
	var n int
	if err := h.store.DB.QueryRow(`SELECT count(*) FROM muted_keywords`).Scan(&n); err != nil || n != 0 {
		t.Fatal("rejected input stored a mute", n, err)
	}
	// Quotes and markup are stored as text and escaped on the page.
	if err := h.store.addMutedKeyword(t.Context(), 2, `"]<b>x</b>`, false, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	if page := shelfTitles(t, h, 2, "/mutes"); strings.Contains(page, "<b>x</b>") || !strings.Contains(page, "&#34;]&lt;b&gt;x&lt;/b&gt;") {
		t.Fatal("phrase not escaped")
	}
	if err := h.store.addMutedKeyword(t.Context(), 2, `"]  <B>X</B>`, false, true, nil, nil); err != errMutedKeywordTwice {
		t.Fatal("duplicate phrase accepted", err)
	}
	for i := 1; i < maxMutedKeywords; i++ {
		if err := h.store.addMutedKeyword(t.Context(), 2, fmt.Sprintf("word%d", i), false, true, nil, nil); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := h.store.addMutedKeyword(t.Context(), 2, "one more", false, true, nil, nil); err != errMutedKeywordLimit {
		t.Fatal("limit not enforced", err)
	}
	if page := shelfTitles(t, h, 2, "/mutes"); strings.Contains(page, `action="/mutes" class`) || !strings.Contains(page, "the most Tidings keeps") {
		t.Fatal("full list still offers the form")
	}
	// Shelves where mutes do not apply refuse the muted view.
	for _, path := range []string{"/?view=saved&muted=1", "/?view=search&q=x&muted=1", "/?muted=2", "/?muted=1&muted=1"} {
		if w := h.request(2, http.MethodGet, path, nil); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	_ = group
}

func TestMutedCountIsBoundedAndCheapWithoutMutes(t *testing.T) {
	h := webHarness(t)
	f := recommendationSource(t, h.store, 2, "many", false)
	var stories []Entry
	for i := range maxMutedCount + 40 {
		stories = append(stories, Entry{Key: fmt.Sprint(i), Title: fmt.Sprintf("Storm %d", i), URL: fmt.Sprintf("https://example.org/m/%d", i), Published: int64(10000 + i)})
	}
	applyRepeatStories(t, h.store, f, stories...)
	if err := h.store.Subscribe(t.Context(), 3, []Feed{{URL: f.URL}}, false); err != nil {
		t.Fatal(err)
	}
	count, err := h.store.mutedCount(t.Context(), 2, Filter{View: "all"}, nil, false)
	if err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if err := h.store.addMutedKeyword(t.Context(), 2, "storm", false, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	if count, err = h.store.mutedCount(t.Context(), 2, Filter{View: "all"}, nil, false); err != nil || count != maxMutedCount {
		t.Fatal("count not capped", count, err)
	}
	if !strings.Contains(shelfTitles(t, h, 2, "/?view=all"), "100+ muted") {
		t.Fatal("capped count not shown as such")
	}
	// Bob has no muted words, so his shelves never count.
	before := keywordChecks.Load()
	if count, err = h.store.mutedCount(t.Context(), 3, Filter{View: "all"}, nil, false); err != nil || count != 0 || keywordChecks.Load() != before {
		t.Fatal("counting ran for a member without muted words", count, err)
	}
}

func TestMutedWordsSchemaAndAtomicity(t *testing.T) {
	h, weather, _, group := muteFixture(t)
	s := h.store
	for _, q := range []string{
		`INSERT INTO muted_keywords(user_id,phrase,words) VALUES(2,'','')`,
		`INSERT INTO muted_keywords(user_id,phrase,words,in_summary) VALUES(2,'a','a',2)`,
		`INSERT INTO muted_keywords(user_id,phrase,words) VALUES(99,'a','a')`,
	} {
		if _, err := s.DB.Exec(q); err == nil {
			t.Errorf("schema accepted %s", q)
		}
	}
	if err := s.addMutedKeyword(t.Context(), 2, "rain", false, false, []int64{weather.ID}, []int64{group}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO muted_keyword_scopes(keyword_id) SELECT id FROM muted_keywords`); err == nil {
		t.Fatal("scope without a source or group accepted")
	}
	if _, err := s.DB.Exec(`INSERT INTO muted_keyword_scopes(keyword_id,feed_id,group_id) SELECT id,?,? FROM muted_keywords`, weather.ID, group); err == nil {
		t.Fatal("scope with both a source and a group accepted")
	}
	// A failure while adding scopes stores nothing.
	if _, err := s.DB.Exec(`CREATE TRIGGER fail_scope BEFORE INSERT ON muted_keyword_scopes WHEN NEW.group_id IS NOT NULL BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.addMutedKeyword(t.Context(), 2, "hail", false, false, []int64{weather.ID}, []int64{group}); err == nil {
		t.Fatal("failing add accepted")
	}
	var keywords, scopes int
	if err := s.DB.QueryRow(`SELECT (SELECT count(*) FROM muted_keywords),(SELECT count(*) FROM muted_keyword_scopes)`).Scan(&keywords, &scopes); err != nil || keywords != 1 || scopes != 2 {
		t.Fatal("failed add left rows", keywords, scopes, err)
	}
	if _, err := s.DB.Exec(`DROP TRIGGER fail_scope`); err != nil {
		t.Fatal(err)
	}
	// Deleting a group drops its scope rows; the list says when none are left.
	if _, err := s.DB.Exec(`DELETE FROM feed_groups WHERE id=?`, group); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DELETE FROM subscriptions WHERE feed_id=?`, weather.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DELETE FROM feeds WHERE id=?`, weather.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(`SELECT count(*) FROM muted_keyword_scopes`).Scan(&scopes); err != nil || scopes != 0 {
		t.Fatal("scopes outlived their source and group", scopes, err)
	}
	if page := shelfTitles(t, h, 2, "/mutes"); !strings.Contains(page, "no sources left") {
		t.Fatal("orphaned mute not explained")
	}
	if _, err := s.DB.Exec(`DELETE FROM users WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(`SELECT count(*) FROM muted_keywords`).Scan(&keywords); err != nil || keywords != 0 {
		t.Fatal("mutes outlived the member", keywords, err)
	}
}
