// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// referenceEntryWhere and referenceEntriesQuery are the shelf queries as
// they were before the scale work: one EXISTS pair per story for access, a
// window over every story group, and no prefilters. They are the oracle the
// faster queries must agree with.
func referenceEntryWhere(uid int64, f Filter) (string, []any) {
	where := visible
	args := []any{uid, uid}
	switch f.View {
	case storySearchView:
		where = "(" + where + " OR coalesce(st.saved,0)=1)"
	case "saved":
		where = "(coalesce(st.saved,0)=1)"
		args = nil
	case "skipped":
		where += " AND coalesce(st.skipped,0)=1"
	case sourceReviewView:
		where += " AND coalesce(st.skipped,0)=0"
	case "unread", "", interestView:
		where += " AND coalesce(st.read,0)=0 AND coalesce(st.skipped,0)=0"
		where, args = withoutHandledStoryVersions(where, args, uid, true)
	default:
		where += " AND coalesce(st.skipped,0)=0"
		where, args = withoutHandledStoryVersions(where, args, uid, false)
	}
	switch f.View {
	case storySearchView, "saved", "skipped":
	default:
		where += " AND NOT " + storyMuted
		args = append(args, uid, uid, uid, uid, uid)
		if f.View == sourceReviewView {
			where += " AND " + outsideSourceKeeps
		} else {
			where += " AND NOT " + outsideSourceKeeps
		}
		args = append(args, uid)
	}
	if f.View == "group" {
		where += " AND EXISTS(SELECT 1 FROM group_feeds g WHERE g.feed_id=e.feed_id)"
	}
	if f.View == storySearchView {
		where, args = storyQueryWhere(where, args, f.Query, uid)
		where += storyStatusClause(f.SearchStatus)
	} else if f.Query != "" {
		where += " AND instr(lower(e.title || ' ' || e.body),lower(?))>0"
		args = append(args, f.Query)
	}
	if f.FeedID > 0 {
		where += " AND e.feed_id=?"
		args = append(args, f.FeedID)
	}
	if f.Tag != "" {
		where += ` AND (EXISTS(SELECT 1 FROM subscription_tags t WHERE t.user_id=? AND t.feed_id=e.feed_id AND t.tag=?) OR EXISTS(SELECT 1 FROM household_tags t JOIN users u ON u.id=? WHERE u.group_optin=1 AND t.feed_id=e.feed_id AND t.tag=?))`
		args = append(args, uid, f.Tag, uid, f.Tag)
	}
	if f.GroupID > 0 {
		where += " AND " + groupMatch
		args = append(args, f.GroupID, uid, uid)
	}
	if f.CursorID > 0 {
		op := "<"
		if f.Reverse {
			op = ">"
		}
		where += " AND (e.published,e.id)" + op + "(?,?)"
		args = append(args, f.CursorPublished, f.CursorID)
	}
	return where, args
}

func referenceEntriesQuery(uid int64, f Filter) (string, []any) {
	where, args := referenceEntryWhere(uid, f)
	order := "DESC"
	offset := f.Page * 30
	if f.CursorID > 0 {
		offset = 0
		if f.Reverse {
			order = "ASC"
		}
	}
	cte, versions, versionJoin := "", "'[]'", ""
	var params []any
	if f.View != "saved" && f.View != "skipped" && f.View != sourceReviewView {
		g := f
		g.CursorID = 0
		groupWhere, groupArgs := referenceEntryWhere(uid, g)
		cte = `WITH grouped_entries AS (
  SELECT entry_id,anchor_id FROM story_variants
  UNION SELECT anchor_id,anchor_id FROM story_variants
), story_versions AS (
  SELECT e.id,e.title,f.title AS source,g.anchor_id,
    row_number() OVER (PARTITION BY g.anchor_id ORDER BY e.published DESC,e.id DESC) AS position
  FROM grouped_entries g JOIN entries e ON e.id=g.entry_id JOIN feeds f ON f.id=e.feed_id
  LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
  WHERE ` + groupWhere + `
)`
		params = append([]any{uid}, groupArgs...)
		versions, versionJoin = rankedStoryVersions, " LEFT JOIN story_versions sv ON sv.id=e.id"
		where += " AND coalesce(sv.position,1)=1"
	}
	read := `coalesce(st.read,0)`
	if f.View == "all" || f.View == "group" {
		read = `(` + read + ` OR (sv.anchor_id IS NOT NULL AND ` + storyVersionHasState("marker.read=1") + `))`
		params = append(params, uid, uid, uid)
	}
	q := cte + ` SELECT e.id,` + read + `,coalesce(st.saved,0),coalesce(st.skipped,0),` + versions + ` FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?` + versionJoin + ` WHERE ` + where + ` ORDER BY e.published ` + order + `,e.id ` + order + ` LIMIT 31 OFFSET ?`
	params = append(append(params, uid), args...)
	return q, append(params, offset)
}

// shelfRows reduces a shelf to comparable rows.
func shelfRows(t *testing.T, db *sql.DB, q string, args []any) []string {
	t.Helper()
	rows, err := db.Query(q, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id int64
		var read, saved, skipped bool
		var versions string
		if err := rows.Scan(&id, &read, &saved, &skipped, &versions); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d read=%v saved=%v skipped=%v versions=%s", id, read, saved, skipped, versions))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// currentShelfRows runs today's query, keeping the same columns as the
// reference.
func currentShelfRows(t *testing.T, s *Store, uid int64, f Filter) []string {
	t.Helper()
	entries, _, err := s.Entries(t.Context(), uid, f)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		versions := "[]"
		if len(e.OtherVersions) > 0 {
			var parts []string
			for _, v := range e.OtherVersions {
				parts = append(parts, fmt.Sprintf(`{"id":%d,"title":%q,"source":%q}`, v.ID, v.Title, v.Source))
			}
			versions = "[" + strings.Join(parts, ",") + "]"
		}
		out = append(out, fmt.Sprintf("%d read=%v saved=%v skipped=%v versions=%s", e.ID, e.Read, e.Saved, e.Skipped, versions))
	}
	return out
}

// randomHousehold fills a store with a small random household: sources a
// member follows, household sources, sources nobody they know follows,
// story versions across sources, imported private copies, marks, rules and
// groups.
func randomHousehold(t *testing.T, s *Store, rng *rand.Rand) map[int64][]int64 {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	words := []string{"harbour", "storm", "garden", "river", "council", "thunder", "bridge", "market"}
	exec(`UPDATE users SET group_optin=? WHERE id=2`, rng.IntN(2))
	exec(`UPDATE users SET group_optin=? WHERE id=3`, rng.IntN(2))
	const feeds = 8
	for id := 1; id <= feeds; id++ {
		exec(`INSERT INTO feeds(id,url,title) VALUES(?,?,?)`, id, fmt.Sprintf("https://f%d.example.org/", id), fmt.Sprintf("Feed %d", id))
		switch rng.IntN(4) {
		case 0:
			exec(`INSERT INTO group_feeds(feed_id) VALUES(?)`, id)
			exec(`INSERT INTO household_tags(feed_id,tag,position) VALUES(?,?,0)`, id, fmt.Sprint("t", id%3))
		case 1:
			// Nobody's source but still in the database.
		default:
		}
		for _, uid := range []int64{2, 3} {
			if rng.IntN(2) == 0 {
				exec(`INSERT INTO subscriptions(user_id,feed_id) VALUES(?,?)`, uid, id)
				exec(`INSERT INTO subscription_tags(user_id,feed_id,tag,position) VALUES(?,?,?,0)`, uid, id, fmt.Sprint("t", rng.IntN(3)))
				if rng.IntN(4) == 0 {
					exec(`INSERT INTO source_mutes(user_id,feed_id,phrases) VALUES(?,?,?)`, uid, id, fmt.Sprintf(`["%s"]`, words[rng.IntN(len(words))]))
				}
				if rng.IntN(5) == 0 {
					exec(`INSERT INTO source_keeps(user_id,feed_id,phrases) VALUES(?,?,?)`, uid, id, fmt.Sprintf(`["%s"]`, words[rng.IntN(len(words))]))
				}
			}
		}
	}
	stories := 40 + rng.IntN(60)
	for id := 1; id <= stories; id++ {
		title := words[rng.IntN(len(words))] + " " + words[rng.IntN(len(words))]
		var owner any
		if rng.IntN(12) == 0 {
			owner = int64(2 + rng.IntN(2))
		}
		exec(`INSERT INTO entries(id,feed_id,key,title,url,body,published,import_owner) VALUES(?,?,?,?,?,?,?,?)`,
			id, 1+rng.IntN(feeds), fmt.Sprint("k", id), title, fmt.Sprintf("https://example.org/%d", id), "Body about the "+words[rng.IntN(len(words))], 1000+rng.IntN(50), owner)
		if rng.IntN(3) == 0 {
			exec(`INSERT INTO story_topics(entry_id,labels) VALUES(?,?)`, id, fmt.Sprintf(`["%s"]`, words[rng.IntN(len(words))]))
		}
		for _, uid := range []int64{2, 3} {
			if rng.IntN(3) == 0 {
				exec(`INSERT INTO states(user_id,entry_id,read,saved,skipped) VALUES(?,?,?,?,?)`, uid, id, rng.IntN(2), rng.IntN(2), rng.IntN(4)/3)
			}
		}
	}
	// Story groups: anchors with one to three versions, all public.
	used := map[int]bool{}
	for range stories / 6 {
		anchor := 1 + rng.IntN(stories)
		if used[anchor] {
			continue
		}
		var private bool
		if err := s.DB.QueryRow(`SELECT import_owner IS NOT NULL FROM entries WHERE id=?`, anchor).Scan(&private); err != nil {
			t.Fatal(err)
		}
		if private {
			continue
		}
		used[anchor] = true
		for range 1 + rng.IntN(3) {
			member := 1 + rng.IntN(stories)
			if used[member] {
				continue
			}
			if _, err := s.DB.Exec(`INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)`, member, anchor); err == nil {
				used[member] = true
			}
		}
	}
	for _, uid := range []int64{2, 3} {
		if rng.IntN(2) == 0 {
			exec(`INSERT INTO muted_topics(user_id,topic,phrase) VALUES(?,?,?)`, uid, words[rng.IntN(len(words))], "x")
		}
	}
	exec(`INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) SELECT user_id,entry_id,'Full copy mentions lantern','<p></p>',1 FROM states WHERE saved=1 AND entry_id%2=0`)
	groups := map[int64][]int64{}
	for _, uid := range []int64{2, 3} {
		for i, tag := range []string{"", "t1"} {
			res, err := s.DB.Exec(`INSERT INTO feed_groups(user_id,name,tag) VALUES(?,?,?)`, uid, fmt.Sprint("G", i), tag)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			if tag == "" {
				exec(`INSERT INTO feed_group_members(group_id,feed_id) SELECT ?,id FROM feeds WHERE id%3=?`, id, rng.IntN(3))
			}
			groups[uid] = append(groups[uid], id)
		}
	}
	res, err := s.DB.Exec(`INSERT INTO feed_groups(user_id,name,tag) VALUES(NULL,'Household','t2')`)
	if err != nil {
		t.Fatal(err)
	}
	household, _ := res.LastInsertId()
	groups[0] = []int64{household}
	return groups
}

// TestShelfQueriesMatchReference checks the faster shelf queries against the
// original ones over many random households, for every shelf and filter.
func TestShelfQueriesMatchReference(t *testing.T) {
	for seed := range uint64(24) {
		s := testStore(t)
		rng := rand.New(rand.NewPCG(seed, 23))
		groups := randomHousehold(t, s, rng)
		for _, uid := range []int64{2, 3} {
			other := int64(5 - uid)
			filters := []Filter{
				{View: "unread"}, {View: "all"}, {View: "saved"}, {View: "skipped"}, {View: "group"}, {View: sourceReviewView},
				{View: "all", Tag: "t1"}, {View: "unread", Tag: "t2"}, {View: "all", FeedID: 3},
				{View: "all", GroupID: groups[uid][0]}, {View: "unread", GroupID: groups[uid][1]}, {View: "all", GroupID: groups[0][0]},
				{View: "all", GroupID: groups[other][0]},
				{View: storySearchView, Query: "storm"}, {View: storySearchView, Query: "lantern"}, {View: storySearchView, Query: "harbour", SearchStatus: "saved"},
				{View: storySearchView, Query: "river", SearchStatus: "skipped"}, {View: storySearchView, Query: "garden", SearchStatus: "unread"},
				{View: "all", CursorPublished: 1025, CursorID: 50}, {View: "all", CursorPublished: 1025, CursorID: 50, Reverse: true}, {View: "unread", Page: 1},
			}
			for _, f := range filters {
				q, args := referenceEntriesQuery(uid, f)
				want := shelfRows(t, s.DB, q, args)
				got := currentShelfRows(t, s, uid, f)
				if len(want) > 30 {
					want = want[:30]
				}
				if f.Reverse {
					slices.Reverse(want)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("seed %d member %d filter %+v:\n got %v\nwant %v", seed, uid, f, got, want)
				}
			}
		}
	}
}

// TestStoryRulesSkipStoriesAlreadyRead guards the order of the unread
// shelf's tests: a member who has read everything must not pay for the mute
// rules on every story.
func TestStoryRulesSkipStoriesAlreadyRead(t *testing.T) {
	s := testStore(t)
	if _, err := s.DB.Exec(`INSERT INTO feeds(id,url,title) VALUES(1,'https://example.org/f','F');
INSERT INTO subscriptions(user_id,feed_id) VALUES(2,1);
INSERT INTO source_mutes(user_id,feed_id,phrases) VALUES(2,1,'["storm"]');
INSERT INTO muted_topics(user_id,topic,phrase) VALUES(2,'thunder','thunder');
WITH RECURSIVE seq(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM seq WHERE x<200)
INSERT INTO entries(feed_id,key,title,url,body,published) SELECT 1,printf('k%d',x),'A calm day','https://example.org/s','Body',x FROM seq;
INSERT INTO states(user_id,entry_id,read) SELECT 2,id,1 FROM entries`); err != nil {
		t.Fatal(err)
	}
	before := storyRuleChecks.Load()
	entries, _, err := s.Entries(t.Context(), 2, Filter{View: "unread"})
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	if checks := storyRuleChecks.Load() - before; checks != 0 {
		t.Fatalf("mute rules ran %d times for stories already read", checks)
	}
	// The rules still run, and still hide, for unread stories.
	if _, err := s.DB.Exec(`UPDATE states SET read=0 WHERE entry_id<=5; UPDATE entries SET title='A storm' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	entries, _, err = s.Entries(t.Context(), 2, Filter{View: "unread"})
	if err != nil || len(entries) != 4 || storyRuleChecks.Load() == before {
		t.Fatal(len(entries), err)
	}
	for _, e := range entries {
		if e.ID == 1 {
			t.Fatal("muted story shown")
		}
	}
}

// TestShelfPlansUseIndexes checks the plans the scale work depends on, on a
// fresh database without statistics, as an upgrade leaves it.
func TestShelfPlansUseIndexes(t *testing.T) {
	s := testStore(t)
	plan := func(f Filter) string {
		q, args := entriesQuery(2, f)
		rows, err := s.DB.Query("EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			out.WriteString(detail + "\n")
		}
		return out.String()
	}
	if p := plan(Filter{View: "saved"}); !strings.Contains(p, "states_saved") || strings.Contains(p, "SCAN e") {
		t.Errorf("saved shelf plan:\n%s", p)
	}
	if p := plan(Filter{View: "skipped"}); !strings.Contains(p, "states_skipped") || strings.Contains(p, "SCAN e") {
		t.Errorf("skipped shelf plan:\n%s", p)
	}
	for _, f := range []Filter{{View: "unread"}, {View: "all"}, {View: "group"}} {
		if p := plan(f); strings.Contains(p, "MATERIALIZE") || !strings.Contains(p, "SCAN e USING INDEX entries_date") {
			t.Errorf("%s shelf plan:\n%s", f.View, p)
		}
	}
}

func TestSchema23AddsShelfIndexesAtomically(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "reader")
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DROP INDEX states_saved; DROP INDEX states_skipped; PRAGMA user_version=21`); err != nil {
		t.Fatal(err)
	}
	// Something in the way makes the upgrade fail; nothing may change.
	if _, err := s.DB.Exec(`CREATE TABLE states_skipped(x)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if broken, err := OpenStore(dir); err == nil {
		_ = broken.Close()
		t.Fatal("upgrade succeeded over a conflicting object")
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "reader.db"))
	if err != nil {
		t.Fatal(err)
	}
	var version, indexes int
	if err := db.QueryRow(`SELECT (SELECT user_version FROM pragma_user_version),(SELECT count(*) FROM sqlite_schema WHERE name='states_saved')`).Scan(&version, &indexes); err != nil {
		t.Fatal(err)
	}
	if version != 21 || indexes != 0 {
		t.Fatalf("failed upgrade left version %d and %d indexes", version, indexes)
	}
	if _, err := db.Exec(`DROP TABLE states_skipped`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	if err := upgraded.DB.QueryRow(`SELECT (SELECT user_version FROM pragma_user_version),(SELECT count(*) FROM sqlite_schema WHERE type='index' AND name IN ('states_saved','states_skipped'))`).Scan(&version, &indexes); err != nil {
		t.Fatal(err)
	}
	if version != currentSchema || indexes != 2 {
		t.Fatalf("upgrade gave version %d with %d indexes", version, indexes)
	}
}
