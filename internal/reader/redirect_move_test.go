// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// redirectingPublisher serves a feed at its final address and permanent
// redirects to it from the other paths in hops, keyed by host+path.
func redirectingPublisher(p *fakePublisher, hops map[string]string, temporary *atomic.Bool) {
	p.serve(func(w http.ResponseWriter, r *http.Request) {
		if next, ok := hops[r.Host+r.URL.Path]; ok {
			code := http.StatusMovedPermanently
			if temporary != nil && temporary.Load() {
				code = http.StatusFound
			}
			http.Redirect(w, r, next, code)
			return
		}
		w.Header().Set("ETag", `"fresh"`)
		_, _ = fmt.Fprint(w, rssFixture)
	})
}

func fetchTimes(t *testing.T, h *harness, uid int64, n int) {
	t.Helper()
	for range n {
		due(t, h.store)
		refreshMember(h, uid)
	}
}

func TestSameSitePermanentMoveUpdatesAddressAfterRepeats(t *testing.T) {
	h, p, f := politeHarness(t, "http://example.org/feed")
	var temporary atomic.Bool
	redirectingPublisher(p, map[string]string{
		"example.org/feed":     "http://www.example.org/feed",
		"www.example.org/feed": "http://www.example.org/rss",
	}, &temporary)
	fetchTimes(t, h, 2, movedChecks-1)
	address, _, _, _, _, _, _, movedTo, count := feedState(t, h.store, f.ID)
	if address != "http://example.org/feed" || movedTo != "http://www.example.org/rss" || count != movedChecks-1 {
		t.Fatalf("moved too early or not tracked: %q %q %d", address, movedTo, count)
	}
	// A temporary hop breaks the run.
	temporary.Store(true)
	fetchTimes(t, h, 2, 1)
	if address, _, _, _, _, _, _, movedTo, count = feedState(t, h.store, f.ID); address != "http://example.org/feed" || movedTo != "" || count != 0 {
		t.Fatalf("temporary redirect counted: %q %q %d", address, movedTo, count)
	}
	temporary.Store(false)
	var stories int
	if err := h.store.DB.QueryRow(`SELECT count(*) FROM entries WHERE feed_id=?`, f.ID).Scan(&stories); err != nil || stories == 0 {
		t.Fatal(stories, err)
	}
	fetchTimes(t, h, 2, movedChecks)
	var title, etag, modified string
	var next int64
	if err := h.store.DB.QueryRow(`SELECT url,title,etag,modified,next_check FROM feeds WHERE id=?`, f.ID).Scan(&address, &title, &etag, &modified, &next); err != nil {
		t.Fatal(err)
	}
	if address != "http://www.example.org/rss" || title != "www.example.org" || etag != "" || modified != "" || next != 0 {
		t.Fatalf("same-site move did not start afresh: %q %q %q %q %d", address, title, etag, modified, next)
	}
	var after int
	if err := h.store.DB.QueryRow(`SELECT count(*) FROM entries WHERE feed_id=?`, f.ID).Scan(&after); err != nil || after != stories {
		t.Fatal("stories did not stay with the moved source", after, err)
	}
	before := p.count("example.org/feed")
	fetchTimes(t, h, 2, 1)
	if p.count("example.org/feed") != before || p.count("www.example.org/rss") == 0 {
		t.Fatal("fetch still started at the old address")
	}
}

func TestCrossSitePermanentMoveWaitsForConfirmation(t *testing.T) {
	h, p, f := politeHarness(t, "http://old.example.org/feed")
	redirectingPublisher(p, map[string]string{"old.example.org/feed": "http://new.example.net/rss"}, nil)
	fetchTimes(t, h, 2, movedChecks+2)
	address, _, _, _, _, _, _, movedTo, count := feedState(t, h.store, f.ID)
	if address != "http://old.example.org/feed" || movedTo != "http://new.example.net/rss" || count != movedChecks {
		t.Fatalf("cross-site redirect moved the source: %q %q %d", address, movedTo, count)
	}
	page := h.request(2, http.MethodGet, "/sources", nil).Body.String()
	if !strings.Contains(page, "moved this feed permanently to") || !strings.Contains(page, fmt.Sprintf(`action="/sources/%d/move"`, f.ID)) || !strings.Contains(page, "Use the new address") {
		t.Fatal("sources page does not offer the new address")
	}
	detail := h.request(2, http.MethodGet, fmt.Sprintf("/source/%d", f.ID), nil).Body.String()
	if !strings.Contains(detail, "Use the new address") {
		t.Fatal("source page does not offer the new address")
	}
	// Without the form token nothing changes.
	r := h.request(2, http.MethodPost, fmt.Sprintf("/sources/%d/move", f.ID), url.Values{"csrf": {"wrong"}})
	if r.Code == http.StatusSeeOther {
		t.Fatal("move accepted without CSRF")
	}
	if address, _, _, _, _, _, _, _, _ = feedState(t, h.store, f.ID); address != "http://old.example.org/feed" {
		t.Fatal("move without CSRF changed the address")
	}
	// Another member who does not follow the source cannot move it.
	if r := h.request(3, http.MethodPost, fmt.Sprintf("/sources/%d/move", f.ID), nil); r.Code != http.StatusNotFound {
		t.Fatalf("stranger moved the source: %d", r.Code)
	}
	if r := h.request(2, http.MethodPost, fmt.Sprintf("/sources/%d/move", f.ID), nil); r.Code != http.StatusSeeOther {
		t.Fatalf("confirmed move failed: %d %s", r.Code, r.Body.String())
	}
	h.app.Wait()
	if err := h.store.DB.QueryRow(`SELECT url FROM feeds WHERE id=?`, f.ID).Scan(&address); err != nil {
		t.Fatal(err)
	}
	// The member was the only reader, so the row moved and kept its stories.
	if address != "http://new.example.net/rss" {
		t.Fatalf("confirmed move went to %q", address)
	}
}

func TestConfirmedMoveClearsValidators(t *testing.T) {
	s := testStore(t)
	f := testSource(t, s, 2, "validators", false)
	if _, err := s.DB.Exec(`UPDATE feeds SET etag='"old"',modified='Mon, 01 Jan 2024 00:00:00 GMT',title='Old title',moved_to='https://elsewhere.example.net/feed',moved_count=? WHERE id=?`, movedChecks, f.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.moveSource(t.Context(), User{ID: 2}, f.ID, false); err != nil {
		t.Fatal(err)
	}
	var address, title, etag, modified, movedTo string
	if err := s.DB.QueryRow(`SELECT url,title,etag,modified,moved_to FROM feeds WHERE id=?`, f.ID).Scan(&address, &title, &etag, &modified, &movedTo); err != nil {
		t.Fatal(err)
	}
	if address != "https://elsewhere.example.net/feed" || title != "elsewhere.example.net" || etag != "" || modified != "" || movedTo != "" {
		t.Fatalf("validators survived the move: %q %q %q %q %q", address, title, etag, modified, movedTo)
	}
	// Nothing left to accept.
	if err := s.moveSource(t.Context(), User{ID: 2}, f.ID, false); err != errNoMove {
		t.Fatal("second move accepted", err)
	}
}

func TestConfirmedMoveOfSharedSourceMovesOnlyTheMember(t *testing.T) {
	s := testStore(t)
	f := testSource(t, s, 2, "shared-move", false)
	if err := s.Subscribe(t.Context(), 3, []Feed{{URL: f.URL}}, false); err != nil {
		t.Fatal(err)
	}
	group, err := s.CreateGroup(t.Context(), User{ID: 2}, "Mine", "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO feed_group_members(group_id,feed_id) VALUES(?,?)`, []any{group, f.ID}},
		{`INSERT INTO source_mutes(user_id,feed_id,phrases) VALUES(2,?,'["storm"]')`, []any{f.ID}},
		{`UPDATE feeds SET moved_to='https://moved.example.net/feed',moved_count=? WHERE id=?`, []any{movedChecks, f.ID}},
	} {
		if _, err := s.DB.Exec(step.q, step.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.moveSource(t.Context(), User{ID: 2}, f.ID, false); err != nil {
		t.Fatal(err)
	}
	var oldURL string
	var newID int64
	if err := s.DB.QueryRow(`SELECT url FROM feeds WHERE id=?`, f.ID).Scan(&oldURL); err != nil || oldURL != f.URL {
		t.Fatal("another member's source changed address", oldURL, err)
	}
	if err := s.DB.QueryRow(`SELECT id FROM feeds WHERE url='https://moved.example.net/feed'`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	var mine, theirs, members, mutes, tags int
	if err := s.DB.QueryRow(`SELECT
 (SELECT count(*) FROM subscriptions WHERE user_id=2 AND feed_id=?1),
 (SELECT count(*) FROM subscriptions WHERE user_id=3 AND feed_id=?2),
 (SELECT count(*) FROM feed_group_members WHERE group_id=?3 AND feed_id=?1),
 (SELECT count(*) FROM source_mutes WHERE user_id=2 AND feed_id=?1),
 (SELECT count(*) FROM subscription_tags WHERE user_id=2 AND feed_id=?1)`, newID, f.ID, group).Scan(&mine, &theirs, &members, &mutes, &tags); err != nil {
		t.Fatal(err)
	}
	if mine != 1 || theirs != 1 || members != 1 || mutes != 1 || tags != 1 {
		t.Fatalf("move lost or leaked settings: mine=%d theirs=%d group=%d mutes=%d tags=%d", mine, theirs, members, mutes, tags)
	}
	var left int
	if err := s.DB.QueryRow(`SELECT count(*) FROM subscriptions WHERE user_id=2 AND feed_id=?`, f.ID).Scan(&left); err != nil || left != 0 {
		t.Fatal("old subscription kept", left, err)
	}
}

func TestMoveOntoExistingSourceMergesAtomically(t *testing.T) {
	s := testStore(t)
	f := testSource(t, s, 2, "collide-from", false)
	existing := testSource(t, s, 3, "collide-to", false)
	if _, err := s.DB.Exec(`UPDATE feeds SET moved_to=?,moved_count=? WHERE id=?`, existing.URL, movedChecks, f.ID); err != nil {
		t.Fatal(err)
	}
	var feedsBefore int
	if err := s.DB.QueryRow(`SELECT count(*) FROM feeds`).Scan(&feedsBefore); err != nil {
		t.Fatal(err)
	}
	// A failure part way through leaves everything as it was.
	if _, err := s.DB.Exec(`CREATE TRIGGER fail_merge BEFORE DELETE ON subscriptions BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.moveSource(t.Context(), User{ID: 2}, f.ID, false); err == nil {
		t.Fatal("failed merge accepted")
	}
	var onNew, onOld int
	if err := s.DB.QueryRow(`SELECT (SELECT count(*) FROM subscriptions WHERE user_id=2 AND feed_id=?),(SELECT count(*) FROM subscriptions WHERE user_id=2 AND feed_id=?)`, existing.ID, f.ID).Scan(&onNew, &onOld); err != nil {
		t.Fatal(err)
	}
	if onNew != 0 || onOld != 1 {
		t.Fatal("a failed merge left half a move", onNew, onOld)
	}
	if _, err := s.DB.Exec(`DROP TRIGGER fail_merge`); err != nil {
		t.Fatal(err)
	}
	if err := s.moveSource(t.Context(), User{ID: 2}, f.ID, false); err != nil {
		t.Fatal(err)
	}
	var feedsAfter int
	if err := s.DB.QueryRow(`SELECT count(*),(SELECT count(*) FROM subscriptions WHERE user_id=2 AND feed_id=?),(SELECT count(*) FROM subscriptions WHERE user_id=2 AND feed_id=?) FROM feeds`, existing.ID, f.ID).Scan(&feedsAfter, &onNew, &onOld); err != nil {
		t.Fatal(err)
	}
	if feedsAfter != feedsBefore || onNew != 1 || onOld != 0 {
		t.Fatalf("merge created a duplicate or lost the subscription: feeds %d->%d new=%d old=%d", feedsBefore, feedsAfter, onNew, onOld)
	}
}

func TestHouseholdMoveNeedsAnOwner(t *testing.T) {
	h := webHarness(t)
	f := testSource(t, h.store, 1, "household-move", true)
	// A member also follows it, so the household listing moves to a new row
	// and the member keeps reading the old address.
	if err := h.store.Subscribe(t.Context(), 2, []Feed{{URL: f.URL}}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec(`UPDATE users SET group_optin=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec(`UPDATE feeds SET moved_to='https://moved.example.net/household',moved_count=? WHERE id=?`, movedChecks, f.ID); err != nil {
		t.Fatal(err)
	}
	if r := h.request(2, http.MethodPost, fmt.Sprintf("/sources/%d/move", f.ID), url.Values{"scope": {"household"}}); r.Code != http.StatusForbidden {
		t.Fatalf("member moved a household source: %d", r.Code)
	}
	if body := h.request(2, http.MethodGet, "/sources?scope=household", nil).Body.String(); strings.Contains(body, "Use the new address") {
		t.Fatal("members are offered a household move")
	}
	if body := h.request(1, http.MethodGet, "/sources?scope=household", nil).Body.String(); !strings.Contains(body, "Use the new address") {
		t.Fatal("owner is not offered the household move")
	}
	if r := h.request(1, http.MethodPost, fmt.Sprintf("/sources/%d/move", f.ID), url.Values{"scope": {"household"}}); r.Code != http.StatusSeeOther {
		t.Fatalf("owner move failed: %d", r.Code)
	}
	h.app.Wait()
	var listed int
	if err := h.store.DB.QueryRow(`SELECT count(*) FROM group_feeds g JOIN feeds f ON f.id=g.feed_id WHERE f.url='https://moved.example.net/household'`).Scan(&listed); err != nil || listed != 1 {
		t.Fatal("household listing did not move", listed, err)
	}
	var kept, oldListed int
	if err := h.store.DB.QueryRow(`SELECT (SELECT count(*) FROM subscriptions WHERE user_id=2 AND feed_id=?1),(SELECT count(*) FROM group_feeds WHERE feed_id=?1)`, f.ID).Scan(&kept, &oldListed); err != nil || kept != 1 || oldListed != 0 {
		t.Fatal("household move took the member's subscription or left the listing", kept, oldListed, err)
	}
}

func TestMoveRefusesUnconfirmedOrUnsafeTargets(t *testing.T) {
	s := testStore(t)
	f := testSource(t, s, 2, "unsafe", false)
	for _, c := range []struct {
		target string
		count  int
	}{
		{"https://fine.example.net/feed", movedChecks - 1},
		{"http://192.168.1.5/feed", movedChecks},
		{"http://10.0.0.1/feed", movedChecks},
		{"http://localhost/feed", movedChecks},
		{"http://printer/feed", movedChecks},
		{"https://user:pass@evil.example.net/feed", movedChecks},
		{"https://evil.example.net:8443/feed", movedChecks},
		{"javascript:alert(1)", movedChecks},
		{"https://Fine.example.net/feed", movedChecks},
		{"https://fine.example.net", movedChecks},
		{"https://bücher.example.net/feed", movedChecks},
		{"", movedChecks},
	} {
		if _, err := s.DB.Exec(`UPDATE feeds SET moved_to=?,moved_count=? WHERE id=?`, c.target, c.count, f.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.moveSource(t.Context(), User{ID: 2}, f.ID, false); err != errNoMove {
			t.Errorf("%q (%d): %v", c.target, c.count, err)
		}
		var address string
		if err := s.DB.QueryRow(`SELECT url FROM feeds WHERE id=?`, f.ID).Scan(&address); err != nil || address != f.URL {
			t.Fatalf("%q moved the source to %q", c.target, address)
		}
	}
}

func TestPermanentRedirectNeverMovesToPrivateOrTakenAddresses(t *testing.T) {
	for _, target := range []string{"http://192.168.1.5/feed", "http://intranet.local/feed", "http://localhost/feed", "http://printer/feed", "http://[fd00::1]/feed", "http://taken.example.org/feed", "http://www.taken.example.org/feed"} {
		t.Run(target, func(t *testing.T) {
			h, p, f := politeHarness(t, "http://source.example.org/feed")
			if err := h.store.Subscribe(t.Context(), 3, []Feed{{URL: "http://taken.example.org/feed", Title: "Taken"}}, false); err != nil {
				t.Fatal(err)
			}
			redirectingPublisher(p, map[string]string{"source.example.org/feed": target}, nil)
			fetchTimes(t, h, 2, movedChecks+1)
			address, _, _, status, failures, _, _, movedTo, _ := feedState(t, h.store, f.ID)
			if address != "http://source.example.org/feed" {
				t.Fatalf("moved to %q", address)
			}
			public := strings.Contains(target, "example.org")
			if public != (movedTo != "") {
				t.Fatalf("suggestion %q for %q", movedTo, target)
			}
			// The fetcher refuses to follow a redirect to a private or local
			// address at all, so those checks fail; a public one succeeds.
			if public != (status == "" && failures == 0) {
				t.Fatalf("redirect to %q left status %q after %d failures", target, status, failures)
			}
			// A redirect into the private network is refused before it is
			// followed, so the server never even asks that address.
			want, _ := url.Parse(target)
			p.mu.Lock()
			defer p.mu.Unlock()
			for _, r := range p.requests {
				if !public && r.Host == want.Host {
					t.Fatalf("followed a redirect to %q", target)
				}
			}
		})
	}
}

// TestPermanentMoveIgnoresUncleanTargets checks followPermanentMove itself
// refuses an address that is private or not normalized, whatever the
// fetcher reports, and clears any earlier suggestion.
func TestPermanentMoveIgnoresUncleanTargets(t *testing.T) {
	s := testStore(t)
	if err := s.Subscribe(t.Context(), 1, []Feed{{URL: "https://source.example.org/feed", Title: "Source"}}, false); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.DB.QueryRow(`SELECT id FROM feeds`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"http://192.168.1.5/feed", "http://localhost/feed", "https://Other.example.org/feed", "https://other.example.org", "https://other.example.org/feed#x"} {
		if _, err := s.DB.Exec(`UPDATE feeds SET moved_to='https://kept.example.org/feed',moved_count=2 WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
		tx, err := s.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := followPermanentMove(t.Context(), tx, id, target); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		var address, movedTo string
		var count int
		if err := s.DB.QueryRow(`SELECT url,moved_to,moved_count FROM feeds WHERE id=?`, id).Scan(&address, &movedTo, &count); err != nil {
			t.Fatal(err)
		}
		if address != "https://source.example.org/feed" || movedTo != "" || count != 0 {
			t.Fatalf("%q: address %q, suggestion %q x%d", target, address, movedTo, count)
		}
	}
}

func TestSameSite(t *testing.T) {
	for _, c := range []struct {
		from, to string
		want     bool
	}{
		{"http://example.org/feed", "https://example.org/rss", true},
		{"https://example.org/feed", "https://www.example.org/feed", true},
		{"https://www.example.org/feed", "https://example.org/feed", true},
		{"https://news.example.org/feed", "https://news.example.org/new", true},
		{"https://example.org/feed", "http://example.org/feed", false},
		{"https://example.org/feed", "https://evil-example.org/feed", false},
		{"https://example.org/feed", "https://example.org.evil.net/feed", false},
		{"https://example.org/feed", "https://news.example.org/feed", false},
		{"https://news.example.org/feed", "https://example.org/feed", false},
		{"https://example.org/feed", "https://example.org:443/feed", false},
		{"https://example.org/feed", "https://user@example.org/feed", false},
		{"https://www.example.org/feed", "https://www2.example.org/feed", false},
		{"http://org/feed", "http://www.org/feed", false},
	} {
		if got := sameSite(c.from, c.to); got != c.want {
			t.Errorf("sameSite(%q, %q) = %v", c.from, c.to, got)
		}
	}
}
