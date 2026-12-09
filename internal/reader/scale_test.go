// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/comfylib/token"
)

// The scale test builds a household of scaleMembers members reading
// scaleSources sources with scaleStories stories, then times the main
// reading pages through the real router and prints the query plans behind
// them. It is slow, so it runs only on demand:
//
//	TIDINGS_SCALE=1 go test ./internal/reader -run '^TestScale' -v -timeout 30m
//
// or `make scale`. TIDINGS_SCALE_STORIES overrides the story count.
const (
	scaleMembers = 10
	scaleSources = 500
	scaleStories = 200000
	scaleSaved   = 1500
	scaleNotes   = 600
)

var scaleWords = []string{"harbour", "council", "garden", "railway", "library", "winter", "festival", "river", "market", "school",
	"bakery", "museum", "election", "bridge", "orchard", "theatre", "weather", "climate", "football", "budget",
	"housing", "hospital", "ferry", "cycling", "village", "concert", "science", "planet", "ocean", "forest",
	"recipe", "harvest", "storm", "lantern", "meadow", "quarry", "tram", "canal", "mill", "chapel",
	"cottage", "lighthouse", "copper", "willow", "falcon", "granite", "pepper", "violet", "thunder", "ember"}

type scaleFixture struct {
	h       *harness
	stories int
	groups  map[int64][]int64
	shelf   map[int64]string
}

func scaleStoryCount(t testing.TB) int {
	if raw := os.Getenv("TIDINGS_SCALE_STORIES"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1000 {
			t.Fatal("TIDINGS_SCALE_STORIES must be a number of at least 1000")
		}
		return n
	}
	return scaleStories
}

func scaleExec(t testing.TB, s *Store, q string, args ...any) {
	t.Helper()
	if _, err := s.DB.Exec(q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

// buildScale fills a store with a deterministic household.
func buildScale(t *testing.T, stories int) *scaleFixture {
	t.Helper()
	h := webHarness(t)
	s := h.store
	words, err := json.Marshal(scaleWords)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	started := time.Now()
	scaleExec(t, s, `UPDATE users SET group_optin=1`)
	for id := int64(4); id <= scaleMembers; id++ {
		var hash []byte
		if err := s.DB.QueryRow(`SELECT password FROM users WHERE id=1`).Scan(&hash); err != nil {
			t.Fatal(err)
		}
		scaleExec(t, s, `INSERT INTO users(id,username,password,group_optin) VALUES(?,?,?,?)`, id, fmt.Sprint("member", id), hash, id%3 != 0)
		raw := fmt.Sprintf("%064d", id)
		h.tokens[id] = raw
		scaleExec(t, s, `INSERT INTO sessions(token,user_id,expires) VALUES(?,?,?)`, token.Hash(raw), id, now+3600)
	}
	scaleExec(t, s, `WITH RECURSIVE seq(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM seq WHERE x<?)
INSERT INTO feeds(id,url,title,checked,next_check) SELECT x,printf('https://source%d.example.org/feed',x),printf('Source %d',x),?,? FROM seq`, scaleSources, now-600, now+1200)
	// The first fifth of the sources are household sources.
	scaleExec(t, s, `INSERT INTO group_feeds(feed_id) SELECT id FROM feeds WHERE id<=?`, scaleSources/5)
	scaleExec(t, s, `INSERT INTO household_tags(feed_id,tag,position) SELECT id,printf('tag%d',id%8),0 FROM feeds WHERE id<=?`, scaleSources/5)
	// Each member follows about a quarter of the other sources, overlapping.
	scaleExec(t, s, `INSERT INTO subscriptions(user_id,feed_id) SELECT u.id,f.id FROM users u JOIN feeds f WHERE f.id>? AND (f.id+u.id)%4=0`, scaleSources/5)
	scaleExec(t, s, `INSERT INTO subscription_tags(user_id,feed_id,tag,position) SELECT user_id,feed_id,printf('tag%d',feed_id%8),0 FROM subscriptions`)
	scaleExec(t, s, `INSERT INTO subscription_tags(user_id,feed_id,tag,position) SELECT user_id,feed_id,printf('extra%d',feed_id%5),1 FROM subscriptions WHERE feed_id%3=0`)
	// Stories are spread over the sources, newest first, every ten minutes
	// across the household.
	scaleExec(t, s, `WITH RECURSIVE seq(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM seq WHERE x<?1)
INSERT INTO entries(feed_id,key,title,url,body,body_html,published)
SELECT (x%?2)+1,printf('k%d',x),
 printf('The %s %s and the %s',json_extract(?3,printf('$[%d]',x%50)),json_extract(?3,printf('$[%d]',(x/50)%50)),json_extract(?3,printf('$[%d]',(x/7)%50))),
 printf('https://source%d.example.org/story/%d',(x%?2)+1,x),
 printf('%s %s %s. A story about the %s near the %s, told in a few sentences. %s',json_extract(?3,printf('$[%d]',(x/3)%50)),json_extract(?3,printf('$[%d]',(x/11)%50)),json_extract(?3,printf('$[%d]',(x/13)%50)),json_extract(?3,printf('$[%d]',(x/17)%50)),json_extract(?3,printf('$[%d]',(x/19)%50)),printf('%0300d',0)),
 '<p>Story body.</p>',?4-x*13 FROM seq`, stories, scaleSources, string(words), now)
	// Some stories have versions from another source, and topics.
	scaleExec(t, s, `INSERT INTO story_variants(entry_id,anchor_id) SELECT id,id-1 FROM entries WHERE id%40=1 AND id>1`)
	scaleExec(t, s, `INSERT INTO story_topics(entry_id,labels) SELECT id,json_array(json_extract(?,printf('$[%d]',id%50))) FROM entries WHERE id%5=0`, string(words))
	// Members have read most stories older than a day, saved some, and kept
	// highlights with notes on some saved stories.
	scaleExec(t, s, `INSERT INTO states(user_id,entry_id,read) SELECT sub.user_id,e.id,1 FROM subscriptions sub JOIN entries e ON e.feed_id=sub.feed_id WHERE e.published<? AND e.id%10<>0`, now-86400)
	scaleExec(t, s, `INSERT INTO states(user_id,entry_id,read) SELECT u.id,e.id,1 FROM users u JOIN entries e ON e.feed_id<=? WHERE u.group_optin=1 AND e.published<? AND e.id%10<>0 ON CONFLICT DO NOTHING`, scaleSources/5, now-86400)
	scaleExec(t, s, `WITH picked AS (SELECT sub.user_id AS user_id,e.id AS entry_id,row_number() OVER (PARTITION BY sub.user_id ORDER BY e.id) AS n
 FROM subscriptions sub JOIN entries e ON e.feed_id=sub.feed_id WHERE e.id%37=sub.user_id)
INSERT INTO states(user_id,entry_id,saved) SELECT user_id,entry_id,1 FROM picked WHERE n<=? ON CONFLICT(user_id,entry_id) DO UPDATE SET saved=1`, scaleSaved)
	scaleExec(t, s, `INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched)
SELECT user_id,entry_id,printf('Full text of the saved story with the word %s and much more. %s',json_extract(?,printf('$[%d]',entry_id%50)),printf('%02000d',0)),'<p>Full text.</p>',? FROM states WHERE saved=1 AND entry_id%3=0`, string(words), now)
	scaleExec(t, s, `WITH picked AS (SELECT user_id,entry_id,row_number() OVER (PARTITION BY user_id ORDER BY entry_id DESC) AS n FROM states WHERE saved=1)
INSERT INTO highlights(user_id,entry_id,quote,note,created,updated)
SELECT user_id,entry_id,printf('A passage about the %s',json_extract(?,printf('$[%d]',(entry_id/3)%50))),CASE WHEN n%2=0 THEN printf('Remember the %s',json_extract(?,printf('$[%d]',(entry_id/7)%50))) ELSE '' END,?,? FROM picked WHERE n<=?`,
		string(words), string(words), now, now, scaleNotes)
	scaleExec(t, s, `INSERT INTO story_visits(user_id,entry_id,opened) SELECT user_id,entry_id,? FROM states WHERE entry_id%50=0`, now)
	scaleExec(t, s, `INSERT INTO source_mutes(user_id,feed_id,phrases) SELECT user_id,feed_id,'["storm"]' FROM subscriptions WHERE feed_id%9=0`)
	scaleExec(t, s, `INSERT INTO muted_topics(user_id,topic,phrase) SELECT id,'thunder','thunder' FROM users WHERE id%2=0`)
	scaleExec(t, s, `INSERT INTO shared_stories(sender_id,recipient_id,entry_id,note,sent) SELECT 1+(id%3),4+(id%7),id,'',? FROM entries WHERE id%997=0`, now)
	scaleExec(t, s, `INSERT INTO listening_positions(user_id,entry_id,position,updated) SELECT user_id,entry_id,30,? FROM states WHERE saved=1 AND entry_id%11=0`, now)
	f := &scaleFixture{h: h, stories: stories, groups: map[int64][]int64{}, shelf: map[int64]string{}}
	for uid := int64(1); uid <= scaleMembers; uid++ {
		user := User{ID: uid, Owner: uid == 1}
		for i := range 4 {
			tag := ""
			if i%2 == 1 {
				tag = fmt.Sprintf("tag%d", i)
			}
			id, err := s.CreateGroup(context.Background(), user, fmt.Sprintf("Group %d", i), tag, false)
			if err != nil {
				t.Fatal(err)
			}
			if tag == "" {
				scaleExec(t, s, `INSERT INTO feed_group_members(group_id,feed_id) SELECT ?,feed_id FROM subscriptions WHERE user_id=? AND feed_id%7=? LIMIT 20`, id, uid, i)
			}
			f.groups[uid] = append(f.groups[uid], id)
		}
		raw, err := s.replaceReadingToken(context.Background(), uid, newReadingTokenGrant())
		if err != nil {
			t.Fatal(err)
		}
		f.shelf[uid] = raw
	}
	for i := range 2 {
		if _, err := s.CreateGroup(context.Background(), User{ID: 1, Owner: true}, fmt.Sprintf("Household %d", i), fmt.Sprintf("tag%d", i), true); err != nil {
			t.Fatal(err)
		}
	}
	// Tidings never runs ANALYZE, so by default the planner sees what a
	// production database gives it. TIDINGS_SCALE_ANALYZE adds statistics
	// to compare.
	if os.Getenv("TIDINGS_SCALE_ANALYZE") != "" {
		scaleExec(t, s, `ANALYZE`)
	}
	var count, states int
	if err := s.DB.QueryRow(`SELECT (SELECT count(*) FROM entries),(SELECT count(*) FROM states)`).Scan(&count, &states); err != nil {
		t.Fatal(err)
	}
	t.Logf("built %d members, %d sources, %d stories, %d reading states in %s", scaleMembers, scaleSources, count, states, time.Since(started).Round(time.Millisecond))
	return f
}

// scaleTime returns the median duration of runs requests.
func scaleTime(t *testing.T, runs int, request func() int) (time.Duration, int) {
	t.Helper()
	var took []time.Duration
	code := 0
	for range runs {
		start := time.Now()
		code = request()
		took = append(took, time.Since(start))
	}
	slices.Sort(took)
	return took[len(took)/2], code
}

func TestScaleReadingPages(t *testing.T) {
	if os.Getenv("TIDINGS_SCALE") == "" {
		t.Skip("set TIDINGS_SCALE=1 to run the scale test")
	}
	f := buildScale(t, scaleStoryCount(t))
	uid := int64(2)
	group := f.groups[uid][0]
	tagGroup := f.groups[uid][1]
	var household int64
	if err := f.h.store.DB.QueryRow(`SELECT id FROM feed_groups WHERE user_id IS NULL ORDER BY id LIMIT 1`).Scan(&household); err != nil {
		t.Fatal(err)
	}
	var story int64
	if err := f.h.store.DB.QueryRow(`SELECT entry_id FROM states WHERE user_id=? AND saved=1 ORDER BY entry_id DESC LIMIT 1`, uid).Scan(&story); err != nil {
		t.Fatal(err)
	}
	pages := []string{
		"/", "/?view=all", "/?view=all&page=40", "/?view=saved", "/?view=saved&page=20", "/?view=group", "/?view=skipped",
		"/?tag=tag3", fmt.Sprintf("/?group=%d", group), fmt.Sprintf("/?group=%d", tagGroup), fmt.Sprintf("/?group=%d", household),
		"/?view=search&q=lighthouse", "/?view=search&q=lighthouse+granite", "/?view=search&q=zzzz", "/?view=search&q=lighthouse&status=saved",
		"/?view=unclear", "/groups", fmt.Sprintf("/groups/%d", group), "/sources", "/sources?scope=household", "/highlights", "/listening", "/shared", "/following",
		fmt.Sprintf("/story/%d", story), "/api/v1/fetch-status", "/account",
	}
	pages = append(pages, scaleExtraPages(f, uid)...)
	t.Logf("%-55s %10s %s", "page (member 2)", "median", "status")
	for _, path := range pages {
		took, code := scaleTime(t, 5, func() int { return f.h.request(uid, http.MethodGet, path, nil).Code })
		t.Logf("%-55s %10s %d", path, took.Round(10*time.Microsecond), code)
		if code != http.StatusOK {
			t.Errorf("%s returned %d", path, code)
		}
	}
	for _, shelf := range []string{"unread", "saved", "shared"} {
		took, code := scaleTime(t, 5, func() int {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/reading-shelf?shelf="+shelf, nil)
			r.RemoteAddr = "127.0.0.1:1234"
			r.Header.Set("Authorization", "Bearer "+f.shelf[uid])
			w := httptest.NewRecorder()
			f.h.app.ServeHTTP(w, r)
			return w.Code
		})
		t.Logf("%-55s %10s %d", "/api/v1/reading-shelf?shelf="+shelf, took.Round(10*time.Microsecond), code)
		if code != http.StatusOK {
			t.Errorf("reading shelf %s returned %d", shelf, code)
		}
	}
	if os.Getenv("TIDINGS_SCALE_PLANS") != "" {
		for _, filter := range []Filter{{View: "unread"}, {View: "all"}, {View: "saved"}, {View: "group"}, {View: storySearchView, Query: "lighthouse"}, {GroupID: group, View: "all"}} {
			q, args := entriesQuery(uid, filter)
			t.Logf("plan for %+v:\n%s", filter, scalePlan(t, f.h.store, q, args...))
		}
		for _, extra := range scaleExtraPlans(f, uid) {
			t.Logf("plan for %s:\n%s", extra.name, scalePlan(t, f.h.store, extra.query, extra.args...))
		}
	}
}

type scaleQuery struct {
	name, query string
	args        []any
}

// scaleExtraPages and scaleExtraPlans name pages and queries added by later
// features, so they are measured with the rest.
func scaleExtraPages(f *scaleFixture, uid int64) []string {
	if err := f.h.store.saveEditionSettings(context.Background(), User{ID: uid}, editionSettings{Enabled: true, StartMinute: 360, EveryGroup: true}); err != nil {
		panic(err)
	}
	pages := []string{
		// The morning edition draws a few stories from each of the member's
		// groups.
		"/edition",
		// Saved search: a common word, a two-word search, a prefix, a note
		// word, and a word nothing contains.
		"/?view=saved&q=harbour", "/?view=saved&q=lantern+granite", "/?view=saved&q=harb",
		"/?view=saved&q=remember", "/?view=saved&q=zzzz", "/?view=saved&q=the&page=10",
	}
	// Muted words: unless TIDINGS_SCALE_NOMUTES is set, the member mutes
	// eight words, two only in chosen groups and one in summaries too, so
	// every shelf above pays for them and counts what they hid.
	if os.Getenv("TIDINGS_SCALE_NOMUTES") == "" {
		ctx := context.Background()
		for i, word := range []string{"storm", "election", "football", "budget", "thunder", "quarry", "falcon", "ember"} {
			var groups []int64
			if i < 2 {
				groups = f.groups[uid][:1]
			}
			if err := f.h.store.addMutedKeyword(ctx, uid, word, i == 2, len(groups) == 0, nil, groups); err != nil {
				panic(err)
			}
		}
		pages = append(pages, "/?view=all&muted=1", "/?muted=1")
	}
	return pages
}

func scaleExtraPlans(_ *scaleFixture, uid int64) []scaleQuery {
	return []scaleQuery{
		{"saved search", `SELECT i.entry_id,bm25(saved_search,4.0,1.0,2.0,2.0) FROM saved_search JOIN saved_search_items i ON i.id=saved_search.rowid WHERE saved_search MATCH ? AND i.user_id=?`, []any{`"harbour"*`, uid}},
	}
}

func scalePlan(t *testing.T, s *Store, q string, args ...any) string {
	t.Helper()
	rows, err := s.DB.Query("EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	depth := map[int]int{}
	var out strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		depth[id] = depth[parent] + 1
		out.WriteString(strings.Repeat("  ", depth[id]) + detail + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
