package reader

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/airencracken/comfylib/connect"
	"github.com/airencracken/comfylib/token"
)

func TestOwnerForceFetchContract(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	mine := testSource(t, h.store, 1, "owner", false)
	other := testSource(t, h.store, 2, "member", false)
	shared := testSource(t, h.store, 1, "household", true)
	if _, err := h.store.DB.Exec("INSERT INTO states(user_id,entry_id,read,saved) VALUES(2,?,1,1)", entryID(t, h.store, other)); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	h.app.Fetcher = &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		seen[r.URL.String()]++
		mu.Unlock()
		if r.Header.Get("If-None-Match") != "tag" {
			t.Error("conditional request validator lost")
		}
		return &http.Response{StatusCode: 304, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}}
	for _, tc := range []struct {
		uid          int64
		method, csrf string
		status       int
	}{
		{0, "POST", "", 303}, {2, "POST", "", 403},
		{1, "GET", "", 405}, {1, "POST", "invalid", 403},
	} {
		data := url.Values{}
		if tc.csrf != "" {
			data.Set("csrf", tc.csrf)
		}
		if w := h.request(tc.uid, tc.method, "/account/refresh", data); w.Code != tc.status {
			t.Fatalf("authorization: %+v: %d", tc, w.Code)
		}
	}
	if len(seen) != 0 {
		t.Fatal("unauthorized fetch occurred")
	}
	if w := h.request(1, "POST", "/refresh", nil); w.Code != 303 {
		t.Fatal(w.Code)
	}
	h.app.Wait()
	if len(seen) != 0 {
		t.Fatal("ordinary refresh bypassed cooldown")
	}
	if w := h.request(1, "POST", "/account/refresh", nil); w.Code != 303 || w.Header().Get("Location") != "/account?notice=refresh-all" {
		t.Fatal(w.Code, w.Body)
	}
	h.app.Wait()
	for _, f := range []Feed{mine, other, shared} {
		if seen[f.URL] != 1 {
			t.Fatal("force did not fetch each active feed exactly once", seen)
		}
	}
	var read, saved, subscriptions int
	if err := h.store.DB.QueryRow("SELECT read,saved FROM states WHERE user_id=2").Scan(&read, &saved); err != nil || read != 1 || saved != 1 {
		t.Fatal("fetch changed member state", read, saved, err)
	}
	if err := h.store.DB.QueryRow("SELECT count(*) FROM subscriptions").Scan(&subscriptions); err != nil || subscriptions != 2 {
		t.Fatal(subscriptions, err)
	}
	if w := h.request(1, "GET", "/admin", nil); !strings.Contains(w.Body.String(), "Fetch all feeds now") {
		t.Fatal("owner action missing")
	}
	// Your account is personal for owners too; household actions live on Admin.
	for _, uid := range []int64{1, 2} {
		if w := h.request(uid, "GET", "/account", nil); strings.Contains(w.Body.String(), "Fetch all feeds now") {
			t.Fatal("household action on the personal account page", uid)
		}
	}
}

func TestForcedFetchQueuedAndCoalesced(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "queued", false)
	if _, err := h.store.DB.Exec("UPDATE feeds SET checked=0"); err != nil {
		t.Fatal(err)
	}
	started, release, forced, finish := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(finish)
	defer close(release)
	var mu sync.Mutex
	calls := 0
	h.app.Fetcher = &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if r.URL.String() != f.URL {
			t.Error("unexpected source")
		}
		if n == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		} else if n == 2 {
			close(forced)
			select {
			case <-finish:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return &http.Response{StatusCode: 304, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}}
	h.app.StartRefresh(2, false)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("fetch never started")
	}
	for range 3 {
		if !h.app.startRefresh(0, true, true) {
			t.Fatal("force rejected")
		}
	}
	// Unblock without closing, so deferred cleanup also works on assertion failure.
	release <- struct{}{}
	select {
	case <-forced:
	case <-time.After(5 * time.Second):
		t.Fatal("queued force lost or suppressed by cooldown")
	}
	for range 3 {
		h.app.startRefresh(0, true, true)
	}
	finish <- struct{}{}
	h.app.Wait()
	if calls != 2 {
		t.Fatal("duplicate forced requests were not coalesced", calls)
	}
}

func TestSuggestionCategoriesDefaultAuthorizationAndAtomicity(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	ctx := context.Background()
	available, err := h.app.catalogSettings(ctx)
	if err != nil || len(available) < 3 {
		t.Fatal(available, err)
	}
	if enabled, err := h.store.CatalogCategories(ctx); err != nil || len(enabled) != len(available) {
		t.Fatal("fresh instances should show all categories", enabled, err)
	}
	for _, category := range available {
		if !category.Enabled {
			t.Fatalf("fresh instance is missing %q", category.Name)
		}
	}
	if feeds, err := h.store.Feeds(ctx, 2, false); err != nil || len(feeds) != 0 {
		t.Fatal("enabling suggestions created subscriptions", feeds, err)
	}
	if w := h.request(1, "POST", "/account/suggestions", nil); w.Code != 303 {
		t.Fatal("owner could not disable all categories", w.Code)
	}
	if w := h.request(2, "GET", "/sources?catalog_q=AI", nil); strings.Contains(w.Body.String(), "catalog-card") {
		t.Fatal("disabled suggestion disclosed")
	}
	if w := h.request(2, "POST", "/account/suggestions", url.Values{"category": {"AI"}}); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := h.request(1, "POST", "/account/suggestions", url.Values{"csrf": {"bad"}, "category": {"AI"}}); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := h.request(1, "GET", "/account/suggestions", nil); w.Code != 405 {
		t.Fatal(w.Code)
	}
	if w := h.request(1, "POST", "/account/suggestions", url.Values{"category": {"AI"}}); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	w := h.request(2, "GET", "/sources?catalog_q=willison+krebs", nil)
	if strings.Contains(w.Body.String(), "catalog-card") {
		t.Fatal("catalog matched partial terms across sources")
	}
	w = h.request(2, "GET", "/sources?catalog_q=schneier&catalog_category=Infosec", nil)
	if strings.Contains(w.Body.String(), "catalog-card") {
		t.Fatal("disabled category leaked through a filter")
	}
	w = h.request(2, "GET", "/sources?catalog_category=AI", nil)
	if !strings.Contains(w.Body.String(), "Simon Willison") || strings.Contains(w.Body.String(), "Krebs on Security") {
		t.Fatal("enabled categories not enforced")
	}
	for _, bad := range [][]string{{"unknown"}, {"AI", "AI"}, {"Tech", "<script>"}, {"AI\nTech"}} {
		if err := h.store.SetCatalogCategories(ctx, 1, bad, available); err == nil {
			t.Fatal("bad category accepted", bad)
		}
		enabled, err := h.store.CatalogCategories(ctx)
		if err != nil || !reflect.DeepEqual(enabled, map[string]bool{"AI": true}) {
			t.Fatal("invalid update partially applied", enabled, err)
		}
	}
	if _, err := h.store.DB.Exec("CREATE TRIGGER fail_catalog BEFORE INSERT ON catalog_categories WHEN NEW.name='Tech' BEGIN SELECT RAISE(ABORT,'injected failure'); END"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetCatalogCategories(ctx, 1, []string{"Infosec", "Tech"}, available); err == nil {
		t.Fatal("injected transaction failure ignored")
	}
	enabled, err := h.store.CatalogCategories(ctx)
	if err != nil || !reflect.DeepEqual(enabled, map[string]bool{"AI": true}) {
		t.Fatal("failed transaction changed settings", enabled, err)
	}
	if _, err := h.store.DB.Exec("DROP TRIGGER fail_catalog"); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []int64{0, 2, 999} {
		if err := h.store.SetCatalogCategories(ctx, uid, nil, available); err == nil {
			t.Fatal("non-owner changed settings", uid)
		}
	}
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=1 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetCatalogCategories(ctx, 1, nil, available); err == nil {
		t.Fatal("suspended owner changed settings")
	}
}

func TestSuggestionCategorySubsetsAndPreservedSubscriptions(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "keep", false)
	ctx := context.Background()
	available, err := h.app.catalogSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for mask := 0; mask < 1<<3; mask++ {
		var selected []string
		want := map[string]bool{}
		for i, category := range available[:3] {
			if mask&(1<<i) != 0 {
				selected = append(selected, category.Name)
				want[category.Name] = true
			}
		}
		if err := h.store.SetCatalogCategories(ctx, 1, selected, available); err != nil {
			t.Fatal(err)
		}
		got, err := h.store.CatalogCategories(ctx)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal(mask, got, want, err)
		}
		feeds, err := h.store.Feeds(ctx, 2, false)
		if err != nil || len(feeds) != 1 || feeds[0].ID != f.ID {
			t.Fatal("settings changed subscriptions", feeds, err)
		}
	}
}

func TestV2MigrationPreservesDataAndStartsSuggestionsDisabled(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "reader")
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(dropSavedSearch + "DROP TABLE article_copies;DROP INDEX states_skipped;ALTER TABLE states DROP COLUMN skipped;ALTER TABLE subscription_tags DROP COLUMN position;ALTER TABLE household_tags DROP COLUMN position;ALTER TABLE users DROP COLUMN keyboard_shortcuts;ALTER TABLE entries DROP COLUMN body_html;ALTER TABLE feeds DROP COLUMN next_check;ALTER TABLE feeds DROP COLUMN poll_interval;ALTER TABLE feeds DROP COLUMN failures;ALTER TABLE entries DROP COLUMN image_url;DROP TABLE instance_options;DROP TABLE catalog_categories; PRAGMA user_version=2; INSERT INTO users(username,password,owner) VALUES('existing','hash',1)"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version, users int
	if err := s.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchema {
		t.Fatal(version, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM users WHERE username='existing'").Scan(&users); err != nil || users != 1 {
		t.Fatal(users, err)
	}
	if enabled, err := s.CatalogCategories(context.Background()); err != nil || len(enabled) != 0 {
		t.Fatal(enabled, err)
	}
	if err := verifyDatabase(context.Background(), filepath.Join(dir, "reader.db")); err != nil {
		t.Fatal("new schema backup rejected", err)
	}
}

func TestInvitationPageAndConfiguredOriginContract(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	if w := h.request(2, "GET", "/account/invitations", nil); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := h.request(1, "GET", "/account/invitations", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "invitation-layout") {
		t.Fatal(w.Code, w.Body)
	}
	if w := h.request(1, "POST", "/account/invite", url.Values{"expires_days": {"3651"}}); w.Code != 400 {
		t.Fatalf("out-of-range invitation expiry returned %d", w.Code)
	}
	w := h.request(1, "POST", "/account/invite", url.Values{"expires_days": {"0"}})
	match := regexp.MustCompile(`value="(https://tidings.example.test/join\?code=([a-f0-9]{64}))"`).FindStringSubmatch(w.Body.String())
	if w.Code != 200 || len(match) != 3 {
		t.Fatal(w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), "No expiry") {
		t.Fatal("a non-expiring invite should disclose its expiry setting")
	}
	for _, class := range []string{"invitation-create", "invitation-list", "invitation-result", "invitation-status"} {
		if !strings.Contains(w.Body.String(), class) {
			t.Fatal("shared layout missing", class)
		}
	}
	if strings.Contains(w.Body.String(), "add your Tidings site's address") {
		t.Fatal("incomplete link instructions retained")
	}
	w = h.request(1, "GET", "/account/invitations", nil)
	if strings.Contains(w.Body.String(), match[2]) {
		t.Fatal("raw invitation disclosed after creation")
	}
	w = h.request(1, "POST", "/account/invitations/revoke", url.Values{"invitation": {token.Hash(match[2])}})
	if w.Code != 303 || w.Header().Get("Location") != "/account/invitations" {
		t.Fatal(w.Code)
	}
	if err := h.store.Join(context.Background(), match[2], "new-member", testPassword); err == nil {
		t.Fatal("revoked invitation accepted")
	}
	h.app.config.BaseURL = ""
	var before, after int
	h.store.DB.QueryRow("SELECT count(*) FROM invites").Scan(&before)
	if w := h.request(1, "POST", "/account/invite", nil); w.Code != 400 {
		t.Fatal("unconfigured origin minted a broken link", w.Code)
	}
	h.store.DB.QueryRow("SELECT count(*) FROM invites").Scan(&after)
	if after != before {
		t.Fatal("failed invitation creation mutated state")
	}
}

func TestPublicOriginAdversarialInputs(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "//evil.example", "http://example.org", "http://8.8.8.8", "https://user@example.org", "https://example.org/path", "https://example.org?", "https://example.org?q=x", "https://example.org#fragment", "https://example.org\n"} {
		if _, err := PublicOrigin(raw, connect.ThisMachine); err == nil {
			t.Fatal("bad origin accepted", raw)
		}
	}
	for _, raw := range []string{"https://example.org", "https://example.org/", "http://127.0.0.1:8085", "http://[::1]:8085"} {
		if got, err := PublicOrigin(raw, connect.ThisMachine); err != nil || got != strings.TrimRight(raw, "/") {
			t.Fatal(got, err)
		}
	}
}

func TestPublicOriginOnAHomeNetwork(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"http://192.168.1.20:8085", "http://10.0.0.2", "http://172.20.0.3:80", "http://[fd12::1]:8085"} {
		if got, err := PublicOrigin(raw, connect.HomeNetwork); err != nil || got != raw {
			t.Errorf("%s: %q %v", raw, got, err)
		}
		if _, err := PublicOrigin(raw, connect.ThisMachine); err == nil {
			t.Errorf("%s accepted without the setting", raw)
		}
	}
	for _, raw := range []string{"http://nas.local", "http://localhost", "http://8.8.8.8", "http://172.32.0.1", "http://169.254.1.1", "http://[fe80::1]", "http://192.168.1.20/path", "ftp://192.168.1.20"} {
		if _, err := PublicOrigin(raw, connect.HomeNetwork); err == nil {
			t.Errorf("%s accepted", raw)
		}
	}
}

func TestPublicOriginAtAListedName(t *testing.T) {
	t.Parallel()
	plain, err := connect.ParsePlainHTTP("tidings", "nas.local")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := PublicOrigin("http://nas.local:8085", plain); err != nil || got != "http://nas.local:8085" {
		t.Errorf("%q %v", got, err)
	}
	if _, err := PublicOrigin("http://other.local:8085", plain); err == nil {
		t.Error("an unlisted name was accepted")
	}
}

func TestOlderInvitationsStayManageable(t *testing.T) {
	h := webHarness(t)
	raw, err := h.store.inviteFor(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<100)
 INSERT INTO invites(token,expires) SELECT lower(hex(randomblob(32))),-1 FROM n`); err != nil {
		t.Fatal(err)
	}
	path := "/account/invitations"
	first := h.request(1, "GET", path, nil)
	key := token.Hash(raw)
	if !strings.Contains(first.Body.String(), path+"?start=1") || strings.Contains(first.Body.String(), key) {
		t.Fatal("missing cursor or unbounded invitations")
	}
	if _, err := h.store.DB.Exec("UPDATE invites SET used=1 WHERE rowid>3; UPDATE invites SET expires=1 WHERE rowid=2; UPDATE invites SET revoked=1 WHERE rowid=3"); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"?start=1", "?open=1"} {
		body := h.request(1, "GET", path+suffix, nil).Body.String()
		if !strings.Contains(body, key) || strings.Contains(body, raw) || strings.Count(body, "invitation-record-head") != 1 {
			t.Fatal("bad invitation history", suffix)
		}
	}
	if w := h.request(1, "POST", path+"/revoke", url.Values{"invitation": {key}}); w.Code != 303 {
		t.Fatal(w.Code)
	}
	if body := h.request(1, "GET", path+"?open=1", nil).Body.String(); strings.Contains(body, "invitation-record-head") {
		t.Fatal("revoked invitation still listed")
	}
	if w := h.request(2, "GET", path+"?start=1", nil); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := h.request(1, "GET", path+"?open=1&open=1", nil); w.Code != 400 {
		t.Fatal(w.Code)
	}
}
