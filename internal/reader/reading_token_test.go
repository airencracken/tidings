// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/airencracken/comfylib/token"
)

const shelfAPI = "/api/v1/reading-shelf"

func shelfRequest(h *harness, method, address, raw, peer string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, address, nil)
	if raw != "" {
		r.Header.Set("Authorization", "Bearer "+raw)
	}
	r.RemoteAddr = peer
	w := httptest.NewRecorder()
	h.app.ServeHTTP(w, r)
	return w
}

func TestReadingShelfTokenLifecycleAndScope(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	own := recommendationSource(t, s, 2, "owner-reading", false)
	foreign := recommendationSource(t, s, 3, "other-reading", false)
	applyRepeatStories(t, s, own, repeatStory("note", "Radio story", time.Now().Unix()))
	applyRepeatStories(t, s, foreign, repeatStory("foreign", "Another reader's story", time.Now().Unix()))
	id := repeatID(t, s, own, "note")
	settings := "/account/reading-token"
	if w := h.request(2, http.MethodPost, settings, url.Values{"action": {"create"}, "current": {testPassword}, "csrf": {"wrong"}}); w.Code != http.StatusForbidden {
		t.Fatalf("untrusted form returned %d", w.Code)
	}
	create := func(uid int64) string {
		t.Helper()
		form := h.request(uid, http.MethodPost, settings, url.Values{"action": {"create"}, "current": {testPassword}})
		match := regexp.MustCompile(`value="(tds_[0-9a-f]{64})"`).FindStringSubmatch(form.Body.String())
		if form.Code != http.StatusOK || len(match) != 2 || form.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("create reading token returned %d without a fresh, private credential", form.Code)
		}
		return match[1]
	}
	first := create(2)
	other := create(3)
	for _, endpoint := range []string{settings, "/account/export", "/api/v1/export"} {
		if w := h.request(2, http.MethodGet, endpoint, nil); strings.Contains(w.Body.String(), first) || strings.Contains(w.Body.String(), token.Hash(first)) {
			t.Fatal("reading credential appeared in a subsequent page or export")
		}
	}
	var digest string
	if err := s.DB.QueryRow("SELECT digest FROM reading_tokens WHERE user_id=2").Scan(&digest); err != nil || digest != token.Hash(first) {
		t.Fatalf("reading credential is not stored as a digest: %v", err)
	}
	get := func(query, raw string) *httptest.ResponseRecorder {
		return shelfRequest(h, http.MethodGet, "https://read.example"+shelfAPI+"?"+query, raw, "192.0.2.1:1234")
	}
	for _, fixture := range []struct {
		query, raw, contains string
		status               int
	}{
		{"shelf=unread", "", "", 401},
		{"shelf=unread", h.tokens[2], "", 401},
		{"shelf=unread", first, "Radio story", 200},
		{"shelf=unread", other, "Another reader's story", 200},
		{"shelf=saved", first, `"stories":[]`, 200},
		{"shelf=all", first, "", 400},
		{"shelf=unread&limit=13", first, "", 400},
		{"shelf=unread&limit=0", first, "", 400},
		{"shelf=unread&shelf=saved", first, "", 400},
		{"shelf=unread&token=bogus", first, "", 400},
		{"shelf=unread&limit=%", first, "", 400},
	} {
		w := get(fixture.query, fixture.raw)
		if w.Code != fixture.status || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), fixture.contains) ||
			strings.Contains(w.Body.String(), first) || strings.Contains(w.Body.String(), other) ||
			(fixture.raw == first && strings.Contains(w.Body.String(), "Another reader's story")) {
			t.Errorf("unexpected reading shelf response for %q: %d", fixture.query, w.Code)
		}
	}
	if w := h.request(2, http.MethodGet, shelfAPI+"?shelf=unread", nil); w.Code != 403 {
		t.Fatal("cleartext access to the token endpoint was permitted")
	}
	if w := shelfRequest(h, http.MethodGet, "http://127.0.0.1"+shelfAPI+"?shelf=unread", first, "127.0.0.1:3333"); w.Code != http.StatusOK {
		t.Fatalf("same-host access returned %d", w.Code)
	}
	if w := shelfRequest(h, http.MethodPost, "https://read.example"+shelfAPI+"?shelf=saved", first, "192.0.2.1:123"); w.Code != http.StatusMethodNotAllowed {
		t.Fatal("reading endpoint accepted a write method")
	}
	if w := shelfRequest(h, http.MethodGet, "https://read.example/api/v1/export", first, "192.0.2.1:123"); w.Code != http.StatusSeeOther {
		t.Fatal("reading credential worked as a general account session")
	}
	if err := s.SetState(t.Context(), 2, id, "saved", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Unsubscribe(t.Context(), 2, own.ID, false); err != nil {
		t.Fatal(err)
	}
	var data readingShelf
	w := get("shelf=saved&limit=1", first)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Shelf != "saved" ||
		len(data.Stories) != 1 || data.Stories[0].ID != id || data.More || strings.Contains(w.Body.String(), "example.org") {
		t.Fatal("saved shelf did not return the expected minimal record")
	}
	second := create(2)
	if first == second || get("shelf=saved", first).Code != 401 || get("shelf=saved", second).Code != 200 ||
		get("shelf=unread", other).Code != 200 {
		t.Fatal("replacement affected the wrong token or left the old token usable")
	}
	if w := h.request(2, http.MethodPost, settings, url.Values{"action": {"revoke"}}); w.Code != 200 ||
		get("shelf=saved", second).Code != 401 {
		t.Fatal("revoke did not disconnect the reader")
	}
	if _, err := s.DB.Exec("UPDATE users SET suspended=1 WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("UPDATE users SET suspended=0 WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	if get("shelf=unread", other).Code != 401 {
		t.Fatal("a suspended account's old credential became active again")
	}
}

func TestReadingTokenUpgradeAndAtomicReplacement(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "legacy-reader", false)
	applyRepeatStories(t, s, feed, repeatStory("one", "Kept story", time.Now().Unix()))
	if _, err := s.DB.Exec("DROP TRIGGER reading_token_invalidated; DROP TABLE reading_tokens; PRAGMA user_version=13"); err != nil {
		t.Fatal(err)
	}
	path := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	stories, _, err := upgraded.Entries(t.Context(), 2, Filter{View: "unread"})
	if err != nil || len(stories) != 1 || stories[0].Title != "Kept story" {
		t.Fatalf("upgrade lost saved reader data: %v", err)
	}
	for _, fixture := range []struct {
		user   int
		digest string
	}{{2, "short"}, {2, strings.Repeat("z", 64)}, {99999, strings.Repeat("1", 64)}} {
		if _, err := upgraded.DB.Exec("INSERT INTO reading_tokens(user_id,digest) VALUES(?,?)", fixture.user, fixture.digest); err == nil {
			t.Fatal("credential table accepted an invalid digest or account")
		}
	}
	issued := make([]string, 4)
	var group sync.WaitGroup
	for index := range issued {
		group.Go(func() {
			raw, err := upgraded.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
			if err != nil {
				t.Error(err)
			}
			issued[index] = raw
		})
	}
	group.Wait()
	var count int
	for _, raw := range issued {
		var active bool
		if err := upgraded.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM reading_tokens WHERE digest=?)", token.Hash(raw)).Scan(&active); err != nil {
			t.Fatal(err)
		}
		if active {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("concurrent replacement left %d active credentials", count)
	}
}

func FuzzReadingShelfParameters(f *testing.F) {
	f.Add("shelf=unread&limit=12")
	f.Add("shelf=saved")
	f.Add("shelf=saved&shelf=all")
	f.Add("shelf=shared&limit=3")
	f.Fuzz(func(t *testing.T, raw string) {
		shelf, limit, err := readingShelfParameters(raw)
		if err != nil {
			return
		}
		query, err := url.ParseQuery(raw)
		if err != nil || (shelf != "unread" && shelf != "saved" && shelf != "shared") ||
			len(query["shelf"]) != 1 || limit < 1 || limit > 12 {
			t.Fatalf("invalid reading scope accepted: %s", fmt.Sprint(shelf, " ", limit))
		}
	})
}

// Issuing a reading token asks for the current password, as changing the
// password does, so a borrowed session cannot mint a credential that outlives
// it. A refused attempt leaves the existing token in place.
func TestReadingTokenNeedsCurrentPassword(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	settings := "/account/reading-token"
	stored := func() string {
		t.Helper()
		var digest string
		err := h.store.DB.QueryRow("SELECT digest FROM reading_tokens WHERE user_id=2").Scan(&digest)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return digest
	}
	refused := func(form url.Values) {
		t.Helper()
		w := h.request(2, http.MethodPost, settings, form)
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "tds_") ||
			!strings.Contains(w.Body.String(), "Current password is incorrect") {
			t.Errorf("create with %q: %d, want a refusal without a token", form["current"], w.Code)
		}
	}
	page := h.request(2, http.MethodGet, settings, nil).Body.String()
	if !strings.Contains(page, `name="current" type="password" autocomplete="current-password" required`) {
		t.Fatal("the connection page does not ask for the current password")
	}
	adversarial := []url.Values{
		{"action": {"create"}},
		{"action": {"create"}, "current": {""}},
		{"action": {"create"}, "current": {"not the password"}},
		{"action": {"create"}, "current": {testPassword + " "}},
		{"action": {"create"}, "current": {strings.ToUpper(testPassword)}},
		{"action": {"create"}, "current": {testPassword + "\x00"}},
		{"action": {"create"}, "current": {testPassword + strings.Repeat("x", 80)}},
		{"action": {"create"}, "current": {"' OR 1=1 --"}},
		{"action": {"create"}, "current": {"", testPassword}},
	}
	for _, form := range adversarial {
		refused(form)
	}
	if stored() != "" {
		t.Fatal("a refused request stored a reading token")
	}
	w := h.request(2, http.MethodPost, settings, url.Values{"action": {"create"}, "current": {testPassword}})
	match := regexp.MustCompile(`value="(tds_[0-9a-f]{64})"`).FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusOK || len(match) != 2 || stored() != token.Hash(match[1]) {
		t.Fatalf("create with the current password: %d", w.Code)
	}
	for _, form := range adversarial {
		refused(form)
	}
	if stored() != token.Hash(match[1]) {
		t.Fatal("a refused replacement changed the active token")
	}
	// Revoking only takes access away, so it needs no password.
	if w := h.request(2, http.MethodPost, settings, url.Values{"action": {"revoke"}}); w.Code != http.StatusOK || stored() != "" {
		t.Fatalf("revoke without a password: %d", w.Code)
	}
}

// A password reset by the host (tidings set-password) or a change on the
// account page ends the member's reading token, and only theirs. A reset that
// fails changes nothing.
func TestPasswordResetRevokesReadingTokens(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	issue := func(user int64) string {
		t.Helper()
		raw, err := h.store.replaceReadingToken(t.Context(), user, newReadingTokenGrant())
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	status := func(raw string) int {
		return shelfRequest(h, http.MethodGet, "https://read.example"+shelfAPI+"?shelf=unread", raw, "192.0.2.1:1").Code
	}
	alice, bob := issue(2), issue(3)
	if status(alice) != http.StatusOK || status(bob) != http.StatusOK {
		t.Fatal("fresh tokens were refused")
	}
	if err := h.store.SetPassword(t.Context(), "alice", "short"); err == nil {
		t.Fatal("an invalid new password was accepted")
	}
	if status(alice) != http.StatusOK {
		t.Fatal("a failed reset revoked the token")
	}
	if err := h.store.SetPassword(t.Context(), "alice", "a different long passphrase"); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM reading_tokens WHERE user_id=2").Scan(&left); err != nil || left != 0 {
		t.Fatalf("reset left %d reading tokens: %v", left, err)
	}
	if status(alice) != http.StatusUnauthorized {
		t.Fatal("a reading token survived the host's password reset")
	}
	if status(bob) != http.StatusOK {
		t.Fatal("another member's reset revoked this member's token")
	}
	// Resetting to the same password still revokes: the stored hash changes.
	bobAgain := bob
	if err := h.store.SetPassword(t.Context(), "bob", testPassword); err != nil {
		t.Fatal(err)
	}
	if status(bobAgain) != http.StatusUnauthorized {
		t.Fatal("a reset to the same password kept the token")
	}
	// The account page's password change, which signs the member out, also
	// ends the token.
	// Bob's reset signed him out, so the host changes theirs here.
	raw := issue(1)
	w := h.request(1, http.MethodPost, "/account/password", url.Values{"current": {testPassword}, "password": {"another long passphrase"}, "confirm": {"another long passphrase"}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/login?notice=password") || status(raw) != http.StatusUnauthorized {
		t.Fatalf("password change: %d, token still accepted: %v", w.Code, status(raw) == http.StatusOK)
	}
}
