// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/quick"
	"time"
	"unicode"
	"unicode/utf8"
)

// sharingFixture gives alice (2) a source with two stories that bob (3) and
// the host (1) do not follow.
func sharingFixture(t *testing.T) (*harness, int64, int64) {
	t.Helper()
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "alice-household-reads", false)
	now := time.Now().Unix()
	applyRepeatStories(t, h.store, feed,
		repeatStory("passed", "A story worth passing along", now),
		repeatStory("private", "A different private story", now-60))
	return h, repeatID(t, h.store, feed, "passed"), repeatID(t, h.store, feed, "private")
}

func send(h *harness, from int64, story int64, note string, to ...int64) int {
	form := url.Values{"note": {note}}
	for _, id := range to {
		form.Add("recipient", fmt.Sprint(id))
	}
	return h.request(from, http.MethodPost, fmt.Sprintf("/story/%d/send", story), form).Code
}

func shareCount(t *testing.T, s *Store, where string, args ...any) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow("SELECT count(*) FROM shared_stories WHERE "+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSendStoryToHouseholdThroughRouter(t *testing.T) {
	t.Parallel()
	h, story, private := sharingFixture(t)
	path := fmt.Sprintf("/story/%d", story)
	if w := h.request(3, http.MethodGet, path, nil); w.Code != http.StatusNotFound {
		t.Fatalf("recipient read an unsent story: %d", w.Code)
	}
	page := h.request(2, http.MethodGet, path, nil).Body.String()
	if !strings.Contains(page, "Send to someone") || !strings.Contains(page, `value="3"`) || !strings.Contains(page, `value="1"`) || strings.Contains(page, `name="recipient" value="2"`) {
		t.Fatal("story page did not offer the other active members")
	}
	w := h.request(2, http.MethodPost, path+"/send", url.Values{"recipient": {"3"}, "note": {"<script>alert(1)</script> Read the second half\nwhen you can"}, "return_to": {path}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), path+"?") || !strings.Contains(w.Header().Get("Location"), "notice=sent") {
		t.Fatalf("send returned %d to %q", w.Code, w.Header().Get("Location"))
	}
	if w := h.request(1, http.MethodGet, path, nil); w.Code != http.StatusNotFound {
		t.Fatal("a member who was not sent the story could read it")
	}
	if home := h.request(1, http.MethodGet, "/", nil).Body.String(); strings.Contains(home, "<small>(new)</small>") {
		t.Fatal("a member who was not sent the story saw a new marker")
	}
	if home := h.request(3, http.MethodGet, "/", nil).Body.String(); !strings.Contains(home, `From your people <small>(new)</small>`) {
		t.Fatal("the shelf link did not show a quiet indication of something new")
	}
	shelf := h.request(3, http.MethodGet, "/shared", nil).Body.String()
	if !strings.Contains(shelf, "A story worth passing along") || !strings.Contains(shelf, "From alice") || !strings.Contains(shelf, ">New<") {
		t.Fatal("recipient shelf lacks the story, sender, or new marker")
	}
	if strings.Contains(shelf, "<script>alert(1)</script>") || !strings.Contains(shelf, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatal("share note was not escaped")
	}
	if strings.Contains(shelf, "A different private story") {
		t.Fatal("shelf exposed another story from the source")
	}
	opened := h.request(3, http.MethodGet, path+"?return_to=%2Fshared", nil)
	body := opened.Body.String()
	if opened.Code != http.StatusOK || !strings.Contains(body, "alice</strong> sent you this story") || !strings.Contains(body, "Back to From your people") {
		t.Fatalf("recipient could not open the sent story: %d", opened.Code)
	}
	if strings.Contains(body, "Follow updates") || strings.Contains(body, "/source/") {
		t.Fatal("sent story offered controls that reach the rest of the source")
	}
	if err := h.store.saveArticle(t.Context(), 3, story, "The whole story.", "<p>The whole story.</p>"); err != nil {
		t.Fatal(err)
	}
	if body := h.request(3, http.MethodGet, path, nil).Body.String(); !strings.Contains(body, "Fetch full story again") || strings.Contains(body, "Follow updates") {
		t.Fatal("a sent story's More menu offered to follow its source's updates, or lacks the fetch")
	}
	for _, denied := range []string{fmt.Sprintf("/story/%d", private), fmt.Sprintf("/story/%d/image", private)} {
		if w := h.request(3, http.MethodGet, denied, nil); w.Code != http.StatusNotFound {
			t.Fatalf("recipient reached %s: %d", denied, w.Code)
		}
	}
	if w := h.request(3, http.MethodPost, fmt.Sprintf("/story/%d/state", private), url.Values{"field": {"saved"}, "value": {"true"}}); w.Code != http.StatusNotFound {
		t.Fatal("recipient saved an unsent story from the same source")
	}
	if w := h.request(3, http.MethodPost, fmt.Sprintf("/story/%d/follow", story), nil); w.Code != http.StatusNotFound {
		t.Fatal("recipient followed updates across a source they do not follow")
	}
	if h.request(3, http.MethodGet, "/source/0", nil).Code == http.StatusOK {
		t.Fatal("unexpected source page")
	}
	if strings.Contains(h.request(3, http.MethodGet, "/shared", nil).Body.String(), ">New<") {
		t.Fatal("opening the story did not clear its new marker")
	}
	if strings.Contains(h.request(3, http.MethodGet, "/", nil).Body.String(), "<small>(new)</small>") {
		t.Fatal("opened shares still marked the shelf as new")
	}
	sent := h.request(2, http.MethodGet, "/shared/sent", nil).Body.String()
	if !strings.Contains(sent, "To bob") || !strings.Contains(sent, "Opened") || strings.Contains(sent, "Withdraw") {
		t.Fatal("sender view did not show the opened story without a withdraw control")
	}
	if w := h.request(3, http.MethodPost, path+"/state", url.Values{"field": {"read"}, "value": {"true"}, "return_to": {"/shared"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/shared" {
		t.Fatalf("recipient could not mark the sent story read: %d %q", w.Code, w.Header().Get("Location"))
	}
	var id int64
	if err := h.store.DB.QueryRow("SELECT id FROM shared_stories WHERE recipient_id=3").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if w := h.request(3, http.MethodPost, fmt.Sprintf("/shared/%d/dismiss", id), nil); w.Code != http.StatusSeeOther {
		t.Fatalf("dismiss returned %d", w.Code)
	}
	if strings.Contains(h.request(3, http.MethodGet, "/shared", nil).Body.String(), "A story worth passing along") {
		t.Fatal("dismissed story stayed on the shelf")
	}
	if w := h.request(3, http.MethodGet, path, nil); w.Code != http.StatusNotFound {
		t.Fatal("a dismissed share kept granting access")
	}
	if !strings.Contains(h.request(2, http.MethodGet, "/shared/sent", nil).Body.String(), "To bob") {
		t.Fatal("the recipient's dismissal changed the sender's history")
	}
}

func TestSavedSharedStoryStaysAfterDismissal(t *testing.T) {
	t.Parallel()
	h, story, _ := sharingFixture(t)
	if code := send(h, 2, story, "", 3); code != http.StatusSeeOther {
		t.Fatalf("send returned %d", code)
	}
	if err := h.store.SetState(t.Context(), 3, story, "saved", true); err != nil {
		t.Fatal(err)
	}
	if err := h.store.dismissShare(t.Context(), 3, mustShareID(t, h.store, 3)); err != nil {
		t.Fatal(err)
	}
	if e, err := h.store.Entry(t.Context(), 3, story); err != nil || !e.Saved || e.ViaShare {
		t.Fatalf("saved shared story was lost: %v", err)
	}
}

func mustShareID(t *testing.T, s *Store, recipient int64) int64 {
	t.Helper()
	var id int64
	if err := s.DB.QueryRow("SELECT id FROM shared_stories WHERE recipient_id=? ORDER BY id DESC LIMIT 1", recipient).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSendStoryRejectsAdversarialInput(t *testing.T) {
	t.Parallel()
	h, story, _ := sharingFixture(t)
	if _, err := h.store.DB.Exec("INSERT INTO users(id,username,password,suspended) SELECT 4,'dormant',password,1 FROM users WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("INSERT INTO users(id,username,password) SELECT 5,'quiet',password FROM users WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.setAcceptsShares(t.Context(), 5, false); err != nil {
		t.Fatal(err)
	}
	many := make([]int64, maxShareRecipients+1)
	for i := range many {
		many[i] = int64(100 + i)
	}
	cases := []struct {
		name string
		form url.Values
		code int
	}{
		{"no recipient", url.Values{}, 400},
		{"self", url.Values{"recipient": {"2"}}, 400},
		{"nonexistent", url.Values{"recipient": {"999"}}, 400},
		{"suspended", url.Values{"recipient": {"4"}}, 400},
		{"opted out", url.Values{"recipient": {"5"}}, 400},
		{"not a number", url.Values{"recipient": {"bob"}}, 400},
		{"negative", url.Values{"recipient": {"-3"}}, 400},
		{"duplicate recipient", url.Values{"recipient": {"3", "3"}}, 400},
		{"huge note", url.Values{"recipient": {"3"}, "note": {strings.Repeat("n", maxShareNote+1)}}, 400},
		{"megabyte note", url.Values{"recipient": {"3"}, "note": {strings.Repeat("n", 1<<20)}}, 400},
		{"invalid UTF-8", url.Values{"recipient": {"3"}, "note": {"bad \xff note"}}, 400},
		{"two notes", url.Values{"recipient": {"3"}, "note": {"one", "two"}}, 400},
		{"forged token", url.Values{"recipient": {"3"}, "csrf": {"forged"}}, 403},
		{"missing token", url.Values{"recipient": {"3"}, "csrf": {""}}, 403},
	}
	tooMany := url.Values{}
	for _, id := range many {
		tooMany.Add("recipient", fmt.Sprint(id))
	}
	cases = append(cases, struct {
		name string
		form url.Values
		code int
	}{"too many recipients", tooMany, 400})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if w := h.request(2, http.MethodPost, fmt.Sprintf("/story/%d/send", story), tc.form); w.Code != tc.code {
				t.Fatalf("status %d, want %d", w.Code, tc.code)
			}
			if n := shareCount(t, h.store, "1=1"); n != 0 {
				t.Fatalf("rejected send stored %d rows", n)
			}
		})
	}
	// The sender cannot pass along a story they cannot read themselves.
	if code := send(h, 3, story, "", 1); code != http.StatusNotFound {
		t.Fatalf("unreadable story was sent: %d", code)
	}
	if code := send(h, 2, 999999, "", 3); code != http.StatusNotFound {
		t.Fatalf("missing story was sent: %d", code)
	}
	// A note of exactly the limit in multibyte characters is accepted.
	if code := send(h, 2, story, strings.Repeat("é", maxShareNote), 3); code != http.StatusSeeOther {
		t.Fatalf("limit-length note returned %d", code)
	}
	if code := send(h, 2, story, "again", 3); code != http.StatusBadRequest {
		t.Fatalf("repeat send returned %d", code)
	}
	// A suspended sender cannot send.
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.shareStory(t.Context(), 2, story, []int64{1}, "", time.Now()); err == nil {
		t.Fatal("suspended member sent a story")
	}
}

func TestSendStoryIsAllOrNothing(t *testing.T) {
	t.Parallel()
	h, story, _ := sharingFixture(t)
	if _, err := h.store.DB.Exec("INSERT INTO users(id,username,password,suspended) SELECT 4,'dormant',password,1 FROM users WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	for _, recipients := range [][]int64{{3, 999}, {3, 4}, {1, 3, 2}} {
		if err := h.store.shareStory(t.Context(), 2, story, recipients, "hello", time.Now()); err == nil {
			t.Fatalf("send to %v succeeded", recipients)
		}
		if n := shareCount(t, h.store, "1=1"); n != 0 {
			t.Fatalf("partial send to %v left %d rows", recipients, n)
		}
	}
	// A later failure rolls back earlier recipients in the same send.
	if err := h.store.shareStory(t.Context(), 2, story, []int64{1}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.store.shareStory(t.Context(), 2, story, []int64{3, 1}, "", time.Now()); err != errShareRepeat {
		t.Fatalf("repeat recipient error = %v", err)
	}
	if n := shareCount(t, h.store, "recipient_id=3"); n != 0 {
		t.Fatal("first recipient kept a row from a failed send")
	}
	if err := h.store.shareStory(t.Context(), 2, story, []int64{1, 3}[1:], "", time.Now()); err != nil {
		t.Fatal(err)
	}
	// Concurrent sends of the same story to the same person create one row.
	if _, err := h.store.DB.Exec("DELETE FROM shared_stories"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = h.store.shareStory(context.Background(), 2, story, []int64{3, 1}, "", time.Now())
		}()
	}
	wg.Wait()
	if n := shareCount(t, h.store, "1=1"); n != 2 {
		t.Fatalf("concurrent sends stored %d rows", n)
	}
}

func TestWithdrawAndDismissOwnership(t *testing.T) {
	t.Parallel()
	h, story, _ := sharingFixture(t)
	if code := send(h, 2, story, "", 3); code != http.StatusSeeOther {
		t.Fatal(code)
	}
	id := mustShareID(t, h.store, 3)
	for _, attempt := range []struct {
		uid    int64
		action string
	}{{3, "unsend"}, {1, "unsend"}, {2, "dismiss"}, {1, "dismiss"}, {2, "delete"}} {
		if w := h.request(attempt.uid, http.MethodPost, fmt.Sprintf("/shared/%d/%s", id, attempt.action), nil); w.Code != http.StatusNotFound {
			t.Fatalf("member %d could %s share %d: %d", attempt.uid, attempt.action, id, w.Code)
		}
	}
	if !strings.Contains(h.request(2, http.MethodGet, "/shared/sent", nil).Body.String(), "Withdraw") {
		t.Fatal("unopened story lacked a withdraw control")
	}
	if w := h.request(2, http.MethodPost, fmt.Sprintf("/shared/%d/unsend", id), nil); w.Code != http.StatusSeeOther {
		t.Fatalf("withdraw returned %d", w.Code)
	}
	if h.request(3, http.MethodGet, fmt.Sprintf("/story/%d", story), nil).Code != http.StatusNotFound {
		t.Fatal("withdrawn story remained readable")
	}
	if code := send(h, 2, story, "", 3); code != http.StatusSeeOther {
		t.Fatal(code)
	}
	id = mustShareID(t, h.store, 3)
	if h.request(3, http.MethodGet, fmt.Sprintf("/story/%d", story), nil).Code != http.StatusOK {
		t.Fatal("resent story was not readable")
	}
	if w := h.request(2, http.MethodPost, fmt.Sprintf("/shared/%d/unsend", id), nil); w.Code != http.StatusNotFound {
		t.Fatal("sender withdrew a story after it was opened")
	}
	// Prefetches do not count as opening.
	if code := send(h, 2, story, "", 1); code != http.StatusSeeOther {
		t.Fatal(code)
	}
	r := h.request(1, http.MethodGet, fmt.Sprintf("/story/%d", story), nil)
	if r.Code != 200 || shareCount(t, h.store, "recipient_id=1 AND opened IS NOT NULL") != 1 {
		t.Fatal("open was not recorded")
	}
}

func TestSuspendedOrRemovedMembersAndShares(t *testing.T) {
	t.Parallel()
	h, story, _ := sharingFixture(t)
	if code := send(h, 2, story, "note", 3, 1); code != http.StatusSeeOther {
		t.Fatal(code)
	}
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.request(3, http.MethodGet, "/shared", nil).Body.String(), "A story worth passing along") {
		t.Fatal("a suspended member's share stayed on the shelf")
	}
	if h.request(3, http.MethodGet, fmt.Sprintf("/story/%d", story), nil).Code != http.StatusNotFound {
		t.Fatal("a suspended member's share kept granting access")
	}
	if recipients, err := h.store.shareRecipients(t.Context(), 3); err != nil || len(recipients) != 1 || recipients[0].ID != 1 {
		t.Fatalf("suspended member offered as a recipient: %v %v", recipients, err)
	}
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=0 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if h.request(3, http.MethodGet, fmt.Sprintf("/story/%d", story), nil).Code != http.StatusOK {
		t.Fatal("resuming the sender did not restore the share")
	}
	if err := h.store.ManageMember(t.Context(), 1, 3, "remove", "bob", testPassword); err != nil {
		t.Fatal(err)
	}
	if n := shareCount(t, h.store, "recipient_id=3"); n != 0 {
		t.Fatal("removing a recipient kept their shares")
	}
	if err := h.store.ManageMember(t.Context(), 1, 2, "remove", "alice", testPassword); err != nil {
		t.Fatal(err)
	}
	if n := shareCount(t, h.store, "1=1"); n != 0 {
		t.Fatal("removing a sender kept their shares")
	}
}

func TestSharePreferenceAndRoutes(t *testing.T) {
	t.Parallel()
	h, _, _ := sharingFixture(t)
	for _, path := range []string{"/shared", "/shared/sent", "/shared?page=1"} {
		if w := h.request(3, http.MethodGet, path, nil); w.Code != http.StatusOK {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		if w := h.request(0, http.MethodGet, path, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
			t.Fatalf("%s was public", path)
		}
	}
	for _, path := range []string{"/shared?page=-1", "/shared?page=x", "/shared?page=1&page=2", "/shared/sent?page=10001"} {
		if w := h.request(3, http.MethodGet, path, nil); w.Code != http.StatusBadRequest {
			t.Fatalf("%s returned %d", path, w.Code)
		}
	}
	for _, path := range []string{"/story/1/send", "/shared/1/dismiss", "/shared/1/unsend", "/account/sharing"} {
		if w := h.request(3, http.MethodPost, path, url.Values{"csrf": {"forged"}}); w.Code != http.StatusForbidden {
			t.Fatalf("%s bypassed CSRF: %d", path, w.Code)
		}
	}
	if !strings.Contains(h.request(3, http.MethodGet, "/account", nil).Body.String(), `name="enabled" value="true" checked><span>Let others in my household send me stories`) {
		t.Fatal("account page did not show the default sharing choice")
	}
	if w := h.request(3, http.MethodPost, "/account/sharing", nil); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if accept, err := h.store.acceptsShares(t.Context(), 3); err != nil || accept {
		t.Fatal("turning sharing off did not save")
	}
	if recipients, _ := h.store.shareRecipients(t.Context(), 2); len(recipients) != 1 || recipients[0].ID != 1 {
		t.Fatal("an opted-out member was offered as a recipient")
	}
	if w := h.request(3, http.MethodPost, "/account/sharing", url.Values{"enabled": {"yes"}}); w.Code != http.StatusBadRequest {
		t.Fatal("invalid preference accepted")
	}
	if w := h.request(3, http.MethodPost, "/account/sharing", url.Values{"enabled": {"true"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if accept, _ := h.store.acceptsShares(t.Context(), 3); !accept {
		t.Fatal("turning sharing back on did not save")
	}
}

func TestSharedShelfIsFinite(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "many-reads", false)
	now := time.Now().Unix()
	var stories []Entry
	for i := range sharesPerPage + 2 {
		stories = append(stories, repeatStory(fmt.Sprint("s", i), fmt.Sprintf("Shared story %02d", i), now-int64(i)))
	}
	applyRepeatStories(t, h.store, feed, stories...)
	for i := range sharesPerPage + 2 {
		if err := h.store.shareStory(t.Context(), 2, repeatID(t, h.store, feed, fmt.Sprint("s", i)), []int64{3}, "", time.Unix(now+int64(i), 0)); err != nil {
			t.Fatal(err)
		}
	}
	first, more, err := h.store.sharedWithMe(t.Context(), 3, 0)
	if err != nil || len(first) != sharesPerPage || !more {
		t.Fatalf("first page %d more=%v err=%v", len(first), more, err)
	}
	second, more, err := h.store.sharedWithMe(t.Context(), 3, 1)
	if err != nil || len(second) != 2 || more {
		t.Fatalf("second page %d more=%v err=%v", len(second), more, err)
	}
	body := h.request(3, http.MethodGet, "/shared", nil).Body.String()
	if !strings.Contains(body, `href="/shared?page=1"`) || strings.Count(body, `/dismiss"`) != sharesPerPage {
		t.Fatal("shelf page was not finite with a next link")
	}
}

func TestShareNoteCleaningProperties(t *testing.T) {
	t.Parallel()
	property := func(raw string) bool {
		note, err := cleanShareNote(raw)
		if err != nil {
			return !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > maxShareNote || len(raw) > maxShareNote*8
		}
		if !utf8.ValidString(note) || utf8.RuneCountInString(note) > maxShareNote || strings.TrimSpace(note) != note {
			return false
		}
		for _, r := range note {
			if r != '\n' && unicode.IsControl(r) {
				return false
			}
		}
		again, err := cleanShareNote(note)
		return err == nil && again == note
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 2000}); err != nil {
		t.Fatal(err)
	}
	if note, err := cleanShareNote(" a\r\nb\x00\x1b[31m\tc "); err != nil || note != "a\nb[31m c" {
		t.Fatalf("note = %q, %v", note, err)
	}
}

func TestSharedShelfAPIContract(t *testing.T) {
	t.Parallel()
	h, story, _ := sharingFixture(t)
	if err := h.store.shareStory(t.Context(), 2, story, []int64{3}, "for the weekend", time.Now()); err != nil {
		t.Fatal(err)
	}
	form := h.request(3, http.MethodPost, "/account/reading-token", url.Values{"action": {"create"}, "current": {testPassword}})
	raw := strings.SplitN(strings.SplitN(form.Body.String(), `value="tds_`, 2)[1], `"`, 2)[0]
	get := func(query string) (int, string) {
		w := shelfRequest(h, http.MethodGet, "https://read.example"+shelfAPI+"?"+query, "tds_"+raw, "192.0.2.1:1234")
		return w.Code, w.Body.String()
	}
	code, body := get("shelf=shared")
	if code != http.StatusOK {
		t.Fatalf("shared shelf returned %d", code)
	}
	var result struct {
		Shelf   string                       `json:"shelf"`
		Stories []map[string]json.RawMessage `json:"stories"`
		More    bool                         `json:"more"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil || result.Shelf != "shared" || len(result.Stories) != 1 || result.More {
		t.Fatalf("unexpected shared shelf %s: %v", body, err)
	}
	keys := []string{}
	for key := range result.Stories[0] {
		keys = append(keys, key)
	}
	if len(keys) != 5 || string(result.Stories[0]["read"]) != "false" || string(result.Stories[0]["id"]) != fmt.Sprint(story) {
		t.Fatalf("shared shelf record changed shape: %s", body)
	}
	if strings.Contains(body, "for the weekend") || strings.Contains(body, "from alice") {
		t.Fatal("shared shelf API exposed the note or sender")
	}
	h.request(3, http.MethodGet, fmt.Sprintf("/story/%d", story), nil)
	if _, body := get("shelf=shared&limit=1"); !strings.Contains(body, `"read":true`) {
		t.Fatal("opened share was not reported as read")
	}
	if code, _ := get("shelf=shared&limit=13"); code != http.StatusBadRequest {
		t.Fatal("limit was not enforced for the shared shelf")
	}
}

func TestSharesInPersonalExport(t *testing.T) {
	t.Parallel()
	h, story, _ := sharingFixture(t)
	if err := h.store.shareStory(t.Context(), 2, story, []int64{3}, "Look <b>here</b>", time.Now()); err != nil {
		t.Fatal(err)
	}
	received, err := h.store.Export(t.Context(), User{ID: 3, Username: "bob"})
	if err != nil || len(received.SharedWithYou) != 1 || received.SharedWithYou[0].Member != "alice" || received.SharedWithYou[0].Note != "Look <b>here</b>" {
		t.Fatalf("recipient export lacked the shared story: %+v %v", received.SharedWithYou, err)
	}
	sent, err := h.store.Export(t.Context(), User{ID: 2, Username: "alice"})
	if err != nil || len(sent.YouShared) != 1 || sent.YouShared[0].Member != "bob" {
		t.Fatalf("sender export lacked the shared story: %+v %v", sent.YouShared, err)
	}
	encoded, err := json.Marshal(received)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeExport(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RestorePersonal(t.Context(), User{ID: 1}, decoded); err != nil {
		t.Fatal(err)
	}
	if n := shareCount(t, h.store, "recipient_id=1 OR sender_id=1"); n != 0 {
		t.Fatal("a personal import recreated shares between members")
	}
	decoded.SharedWithYou[0].Note = strings.Repeat("x", maxShareNote+1)
	if err := validateExport(decoded); err == nil {
		t.Fatal("oversized shared note accepted in an import")
	}
}

func TestSharingMigrationFromSchema18(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := testSource(t, s, 2, "before-sharing", false)
	if err := s.SetState(t.Context(), 2, entryID(t, s, feed), "saved", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("DROP TABLE shared_stories; DROP TABLE share_preferences; PRAGMA user_version=18"); err != nil {
		t.Fatal(err)
	}
	dir := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var version, tables, saved int
	if err := upgraded.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchema {
		t.Fatalf("schema %d: %v", version, err)
	}
	if err := upgraded.DB.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('shared_stories','share_preferences')").Scan(&tables); err != nil || tables != 2 {
		t.Fatalf("sharing tables missing: %d %v", tables, err)
	}
	if err := upgraded.DB.QueryRow("SELECT count(*) FROM states WHERE saved=1").Scan(&saved); err != nil || saved != 1 {
		t.Fatal("upgrade lost reading state")
	}
	for _, bad := range []string{
		"INSERT INTO shared_stories(sender_id,recipient_id,entry_id,sent) VALUES(2,2,1,1)",
		"INSERT INTO shared_stories(sender_id,recipient_id,entry_id,note,sent) VALUES(2,3,1,'" + strings.Repeat("x", 501) + "',1)",
		"INSERT INTO shared_stories(sender_id,recipient_id,entry_id,sent,opened) VALUES(2,3,1,10,5)",
		"INSERT INTO shared_stories(sender_id,recipient_id,entry_id,sent) VALUES(2,99,1,1)",
	} {
		if _, err := upgraded.DB.Exec(bad); err == nil {
			t.Fatalf("schema accepted %s", bad)
		}
	}
}

func TestRestoredStoryKeepsShareWhenPublisherReturns(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "restored-share", false)
	restored := recommendationStory(t, s, feed.ID, 2, "Restored copy", time.Now())
	if _, err := s.DB.Exec("UPDATE entries SET original_key='canon',url='https://example.org/story/canon' WHERE id=?", restored); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO states(user_id,entry_id,saved) VALUES(2,?,1)", restored); err != nil {
		t.Fatal(err)
	}
	if err := s.shareStory(t.Context(), 2, restored, []int64{3}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	applyRepeatStories(t, s, feed, repeatStory("canon", "Restored copy", time.Now().Unix()))
	canonical := repeatID(t, s, feed, "canon")
	if n := shareCount(t, s, "entry_id=? AND recipient_id=3", canonical); n != 1 {
		t.Fatal("share did not move to the publisher's entry")
	}
	if _, err := s.Entry(t.Context(), 3, canonical); err != nil {
		t.Fatal("recipient lost access after the publisher's entry returned")
	}
}
