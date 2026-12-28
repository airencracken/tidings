// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/comfylib/apiscope"
	"github.com/airencracken/comfylib/apiscope/apiscopetest"
	tokens "github.com/airencracken/comfylib/token"
)

// sessionOnlyAPI lists the /api/v1/ routes the browser uses with a signed-in
// session. A reading token does not authenticate them, so they have no scope.
// Adding a route here is a decision that tokens must never reach it.
var sessionOnlyAPI = []string{"GET /api/v1/export", "GET /api/v1/fetch-status"}

// muxPatterns returns every literal pattern this package registers on a
// ServeMux, read from the source so a new route cannot be missed.
func muxPatterns(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var patterns []string
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (selector.Sel.Name != "Handle" && selector.Sel.Name != "HandleFunc") {
				return true
			}
			if literal, ok := call.Args[0].(*ast.BasicLit); ok && literal.Kind == token.STRING {
				pattern, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				patterns = append(patterns, pattern)
			}
			return true
		})
	}
	if len(patterns) < 50 {
		t.Fatalf("found only %d route patterns; the source scan is broken", len(patterns))
	}
	return patterns
}

// tokenProbe sends a request the way Overlook does, over HTTPS, with a real
// reading token holding the grant. A grant needs its own member because each
// member holds one token; Tidings cannot store a token with no scopes.
type tokenProbe struct {
	h      *harness
	next   int64
	tokens map[string]string
}

func (p *tokenProbe) token(t testing.TB, grant apiscope.Grant) string {
	t.Helper()
	if raw, ok := p.tokens[grant.String()]; ok {
		return raw
	}
	p.next++
	raw, err := p.h.store.replaceReadingToken(t.Context(), p.next, grant)
	if err != nil {
		t.Fatalf("issue a token holding %q: %v", grant, err)
	}
	p.tokens[grant.String()] = raw
	return raw
}

func (p *tokenProbe) do(t testing.TB, method, path string, grant apiscope.Grant) *http.Response {
	t.Helper()
	raw := ""
	if grant.Valid() {
		if grant.Empty() {
			return nil
		}
		raw = p.token(t, grant)
	}
	return shelfRequest(p.h, method, "https://read.example"+path, raw, "192.0.2.1:1234").Result()
}

func TestEveryTokenRouteDeclaresAScope(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	var session, scoped []string
	known := map[string]bool{}
	for _, route := range h.app.api.Routes() {
		known[route.Pattern()] = true
	}
	for _, pattern := range muxPatterns(t) {
		if strings.Contains(pattern, " /api/") && !known[pattern] {
			session = append(session, pattern)
			continue
		}
		scoped = append(scoped, pattern)
	}
	slices.Sort(session)
	if !slices.Equal(session, sessionOnlyAPI) {
		t.Fatalf("session-only API routes are %q, want %q: register a token route on the scoped router", session, sessionOnlyAPI)
	}
	apiscopetest.Declared(t, h.app.api, scoped)
	apiscopetest.Coverage(t, h.app.api, (&tokenProbe{h: h, next: 1, tokens: map[string]string{}}).do)
}

// The scope of each token route is the one the documentation names. A change
// here changes what existing tokens may do, so it has to be deliberate.
func TestTokenRouteScopes(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	want := map[string]string{"GET /api/v1/reading-shelf": "read", "GET /api/v1/for-you": "read", "GET /api/v1/search": "read", "GET /api/v1/shared": "read"}
	got := map[string]string{}
	for _, route := range h.app.api.Routes() {
		got[route.Pattern()] = route.Scope
	}
	if len(got) != len(want) {
		t.Fatalf("token routes are %v, want %v", got, want)
	}
	for pattern, scope := range want {
		if got[pattern] != scope {
			t.Errorf("%s needs %q, want %q", pattern, got[pattern], scope)
		}
	}
	if names := TokenScopes.All().String(); names != "read" {
		t.Fatalf("declared scopes are %q; document and migrate a new scope before declaring it", names)
	}
}

// A reading token, however valid, is not a session for the browser's API.
func TestSessionOnlyAPIRoutesIgnoreReadingTokens(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	raw, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	for _, pattern := range sessionOnlyAPI {
		method, path, _ := strings.Cut(pattern, " ")
		w := shelfRequest(h, method, "https://read.example"+path, raw, "192.0.2.1:1234")
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
			t.Errorf("%s with a reading token: %d %q, want a redirect to sign in", pattern, w.Code, w.Header().Get("Location"))
		}
	}
}

// overlookShelf mirrors the fields Overlook's Tidings client decodes.
type overlookShelf struct {
	Shelf   string `json:"shelf"`
	Stories []struct {
		ID        int64  `json:"id"`
		Title     string `json:"title"`
		Source    string `json:"source"`
		Published int64  `json:"published"`
		Read      bool   `json:"read"`
	} `json:"stories"`
	More bool `json:"more"`
}

// overlookFetch replays Overlook's request (internal/dashboard/tidings.go,
// TidingsConnection.fetch) byte for byte against a real listener, and applies
// the same decisions: 401 and 403 mean the token was rejected, 200 is decoded
// with Overlook's bounds, and anything else is an unavailable shelf.
func overlookFetch(t *testing.T, base, raw, shelf string) (overlookShelf, string) {
	t.Helper()
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	api := parsed.JoinPath("api", "v1", "reading-shelf")
	api.RawQuery = url.Values{"shelf": {shelf}, "limit": {strconv.Itoa(12)}}.Encode()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, api.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Overlook")
	req.Header.Set("Authorization", "Bearer "+raw)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxResponseHeaderBytes = 64 << 10
	client := &http.Client{Transport: transport, Timeout: 6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return overlookShelf{}, "rejected"
	case http.StatusOK:
	default:
		return overlookShelf{}, "unavailable"
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10+1))
	if err != nil || len(body) > 64<<10 {
		return overlookShelf{}, "unbounded"
	}
	var data overlookShelf
	if err := json.Unmarshal(body, &data); err != nil || data.Shelf != shelf || data.Stories == nil || len(data.Stories) > 12 {
		return overlookShelf{}, "invalid"
	}
	for _, story := range data.Stories {
		if story.ID < 1 || story.Title == "" {
			return overlookShelf{}, "invalid story"
		}
	}
	return data, "ok"
}

// Overlook's Tidings shelf widget works unchanged: its exact request gets the
// same shelf with a token issued before scopes existed and with a new one,
// and a revoked token is still reported as rejected.
func TestOverlookShelfClientWorksUnchanged(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "overlook-reading", false)
	applyRepeatStories(t, h.store, feed, repeatStory("o1", "Morning paper", time.Now().Unix()))
	server := httptest.NewServer(h.app)
	defer server.Close()

	// A token stored the way releases before scopes stored it: no scopes
	// column value given, so the migration default applies.
	legacy := "tds_" + strings.Repeat("ab", 32)
	if _, err := h.store.DB.Exec("INSERT INTO reading_tokens(user_id,digest) VALUES(2,?)", tokens.Hash(legacy)); err != nil {
		t.Fatal(err)
	}
	data, outcome := overlookFetch(t, server.URL, legacy, "unread")
	if outcome != "ok" || len(data.Stories) != 1 || data.Stories[0].Title != "Morning paper" {
		t.Fatalf("Overlook with a pre-scope token: %s %+v", outcome, data)
	}
	for _, shelf := range []string{"saved", "shared"} {
		if _, outcome := overlookFetch(t, server.URL, legacy, shelf); outcome != "ok" {
			t.Fatalf("Overlook %s shelf: %s", shelf, outcome)
		}
	}
	fresh, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	if _, outcome := overlookFetch(t, server.URL, fresh, "unread"); outcome != "ok" {
		t.Fatalf("Overlook with a new token: %s", outcome)
	}
	if _, outcome := overlookFetch(t, server.URL, legacy, "unread"); outcome != "rejected" {
		t.Fatalf("Overlook with a replaced token: %s, want rejected", outcome)
	}
}

// Refusals follow RFC 6750 and keep the realm and wording Tidings has always
// used; the presented token is never echoed.
func TestReadingShelfRefusalsKeepTidingsWording(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	unknown := "tds_" + strings.Repeat("0", 64)
	for _, fixture := range []struct {
		name, authorization, challenge, body string
	}{
		{"no token", "", `Bearer realm="Tidings reading shelf"`, "A reading token is required.\n"},
		{"other scheme", "Basic dXNlcjpwYXNz", `Bearer realm="Tidings reading shelf"`, "A reading token is required.\n"},
		{"unknown token", "Bearer " + unknown, `Bearer realm="Tidings reading shelf", error="invalid_token"`, "That reading token was not recognized. It may have been replaced or revoked.\n"},
		{"wrong shape", "Bearer tds_" + strings.Repeat("0", 63), `Bearer realm="Tidings reading shelf", error="invalid_token"`, "That reading token was not recognized. It may have been replaced or revoked.\n"},
	} {
		r := httptest.NewRequest(http.MethodGet, "https://read.example"+shelfAPI+"?shelf=unread", nil)
		if fixture.authorization != "" {
			r.Header.Set("Authorization", fixture.authorization)
		}
		w := httptest.NewRecorder()
		h.app.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != fixture.challenge ||
			w.Body.String() != fixture.body || w.Header().Get("Cache-Control") != "no-store" ||
			!strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
			t.Errorf("%s: %d %q %q", fixture.name, w.Code, w.Header().Get("WWW-Authenticate"), w.Body.String())
		}
	}
	// No token Tidings can store lacks the read scope, so the 403 wording is
	// checked on the refusal writer itself.
	w := httptest.NewRecorder()
	w.Header().Set("WWW-Authenticate", apiscope.Challenge(readingRealm, "insufficient_scope", ScopeRead))
	refuseReadingToken(w, nil, apiscope.Refusal{Status: http.StatusForbidden, Code: "insufficient_scope", Scope: ScopeRead})
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `It needs the "Read shelves" permission (scope "read")`) {
		t.Fatalf("insufficient scope refusal: %d %q", w.Code, w.Body.String())
	}
}

// Existing tokens keep working after the upgrade through schema 22 and hold
// exactly the read scope.
func TestReadingTokenUpgradeKeepsExistingTokensReading(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "upgrade-reader", false)
	applyRepeatStories(t, s, feed, repeatStory("u1", "Before scopes", time.Now().Unix()))
	if _, err := s.DB.Exec("DROP TRIGGER reading_token_invalidated; DROP TABLE reading_tokens; PRAGMA user_version=13"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(migrationV14 + "; PRAGMA user_version=21"); err != nil {
		t.Fatal(err)
	}
	legacy := "tds_" + strings.Repeat("cd", 32)
	if _, err := s.DB.Exec("INSERT INTO reading_tokens VALUES(2,?)", tokens.Hash(legacy)); err != nil {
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
	t.Cleanup(func() { _ = upgraded.Close() })
	var scopes string
	var version int
	if err := upgraded.DB.QueryRow("SELECT scopes FROM reading_tokens WHERE user_id=2").Scan(&scopes); err != nil || scopes != "read" {
		t.Fatalf("existing token scopes after upgrade: %q, %v", scopes, err)
	}
	if err := upgraded.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchema {
		t.Fatalf("schema after upgrade: %d, %v", version, err)
	}
	ctx := t.Context()
	a, err := NewApp(ctx, upgraded, Config{BaseURL: "https://tidings.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Wait)
	h := &harness{app: a, store: upgraded}
	w := shelfRequest(h, http.MethodGet, "https://read.example"+shelfAPI+"?shelf=unread", legacy, "192.0.2.1:1")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Before scopes") {
		t.Fatalf("a token issued before scopes stopped working: %d %s", w.Code, w.Body.String())
	}
	// Running the migration step again changes nothing.
	tx, err := upgraded.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := addMissingColumns(tx, "reading_tokens", readingTokenColumns); err != nil {
		t.Fatalf("repeated migration: %v", err)
	}
}

// A stored scope list this release cannot read is refused, not widened, and
// the connection page says so instead of listing permissions.
func TestReadingTokenWithUnreadableScopesIsRefused(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	raw, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	for _, stored := range []string{"read write", "Read", "read ", " read", "read  read", "write"} {
		if _, err := h.store.DB.Exec("UPDATE reading_tokens SET scopes=? WHERE user_id=2", stored); err != nil {
			t.Fatal(err)
		}
		w := shelfRequest(h, http.MethodGet, "https://read.example"+shelfAPI+"?shelf=unread", raw, "192.0.2.1:1")
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Header().Get("WWW-Authenticate"), `error="invalid_token"`) {
			t.Errorf("stored scopes %q: %d %q", stored, w.Code, w.Header().Get("WWW-Authenticate"))
		}
		page := h.request(2, http.MethodGet, "/account/reading-token", nil).Body.String()
		if !strings.Contains(page, "cannot read this token's permissions") || strings.Contains(page, `data-scope=`) {
			t.Errorf("stored scopes %q: the page did not explain the refused token", stored)
		}
	}
	if _, err := h.store.DB.Exec("UPDATE reading_tokens SET scopes='' WHERE user_id=2"); err == nil {
		t.Fatal("the table accepted a token with no scopes")
	}
}

// The connection page lists what a token can do in apiscope's words, before
// and after one is created.
func TestReadingTokenPageListsScopes(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	read, _ := TokenScopes.Lookup(ScopeRead)
	item := `<li data-scope="read"><strong>` + read.Label + `</strong>: ` + read.Description + `</li>`
	before := h.request(2, http.MethodGet, "/account/reading-token", nil).Body.String()
	if !strings.Contains(before, "A new token can") || !strings.Contains(before, item) {
		t.Fatalf("the page without a token does not list a new token's scopes")
	}
	created := h.request(2, http.MethodPost, "/account/reading-token", url.Values{"action": {"create"}, "current": {testPassword}}).Body.String()
	if !strings.Contains(created, "This token can") || !strings.Contains(created, item) || strings.Count(created, "data-scope=") != 1 {
		t.Fatalf("the page after creating a token does not list exactly its scopes")
	}
	var stored string
	if err := h.store.DB.QueryRow("SELECT scopes FROM reading_tokens WHERE user_id=2").Scan(&stored); err != nil || stored != "read" {
		t.Fatalf("a new token holds %q, %v", stored, err)
	}
}

// Replacing a token replaces its scopes with it, in one statement; an
// invalid grant changes nothing.
func TestReplacingAReadingTokenReplacesItsScopes(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	first, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("UPDATE reading_tokens SET scopes='write' WHERE user_id=2"); err != nil {
		t.Fatal(err)
	}
	for _, grant := range []apiscope.Grant{{}, TokenScopes.None()} {
		if _, err := h.store.replaceReadingToken(t.Context(), 2, grant); err == nil {
			t.Fatalf("issued a token holding %q", grant)
		}
	}
	var digest, scopes string
	if err := h.store.DB.QueryRow("SELECT digest,scopes FROM reading_tokens WHERE user_id=2").Scan(&digest, &scopes); err != nil ||
		digest != tokens.Hash(first) || scopes != "write" {
		t.Fatalf("a refused replacement changed the token: %v", err)
	}
	second, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.DB.QueryRow("SELECT digest,scopes FROM reading_tokens WHERE user_id=2").Scan(&digest, &scopes); err != nil ||
		digest != tokens.Hash(second) || scopes != "read" {
		t.Fatalf("replacement kept the old scopes %q: %v", scopes, err)
	}
}

// legacyReadingBearer is the header check Tidings used before apiscope. The
// new shape must accept exactly the tokens it accepted.
func legacyReadingBearer(header string) string {
	scheme, raw, ok := strings.Cut(header, " ")
	digits, prefixed := strings.CutPrefix(raw, "tds_")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !prefixed || len(digits) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(digits); err != nil {
		return ""
	}
	return raw
}

func TestReadingTokenShapeMatchesIssuedFormat(t *testing.T) {
	t.Parallel()
	digits := strings.Repeat("0123456789abcdef", 4)
	for raw, want := range map[string]bool{
		"tds_" + digits:                           true,
		"tds_" + strings.ToUpper(digits):          true,
		"tds_" + digits[:63]:                      false,
		"tds_" + digits + "0":                     false,
		"tds_" + digits[:63] + "g":                false,
		"TDS_" + digits:                           false,
		"tds" + digits:                            false,
		"imv_" + digits:                           false,
		digits:                                    false,
		"tds_" + digits[:62] + "==":               false,
		"tds_" + strings.Repeat(digits, 10)[:600]: false,
		"": false,
	} {
		if got := readingTokenShape(raw); got != want {
			t.Errorf("readingTokenShape(%q) = %v, want %v", raw, got, want)
		}
		if legacy := legacyReadingBearer("Bearer "+raw) != ""; legacy != want {
			t.Errorf("the legacy check disagrees on %q", raw)
		}
	}
	// Header handling that apiscope adds over the old check.
	for _, fixture := range []struct {
		name    string
		headers []string
		want    error
	}{
		{"lower-case scheme", []string{"bearer tds_" + digits}, nil},
		{"two Authorization headers", []string{"Bearer tds_" + digits, "Bearer tds_" + digits}, apiscope.ErrMalformedToken},
		{"empty bearer", []string{"Bearer "}, apiscope.ErrMalformedToken},
		{"token then junk", []string{"Bearer tds_" + digits + " x"}, apiscope.ErrMalformedToken},
		{"control character", []string{"Bearer tds_" + digits[:63] + "\x00"}, apiscope.ErrMalformedToken},
		{"basic credentials", []string{"Basic dXNlcjpwYXNz"}, apiscope.ErrNoToken},
	} {
		r := httptest.NewRequest(http.MethodGet, shelfAPI, nil)
		for _, header := range fixture.headers {
			r.Header.Add("Authorization", header)
		}
		if _, err := readingBearer.Token(r); err != fixture.want {
			t.Errorf("%s: %v, want %v", fixture.name, err, fixture.want)
		}
	}
}

// Property: for any header value, the new bearer accepts a token exactly
// when the legacy check did, apart from surrounding whitespace, which only
// the new one tolerates.
func FuzzReadingBearerMatchesLegacy(f *testing.F) {
	f.Add("Bearer tds_" + strings.Repeat("a", 64))
	f.Add("bearer tds_" + strings.Repeat("F", 64))
	f.Add("Bearer  tds_" + strings.Repeat("a", 64))
	f.Add("Basic tds_" + strings.Repeat("a", 64))
	f.Add("Bearer tds_" + strings.Repeat("a", 64) + "=")
	f.Fuzz(func(t *testing.T, header string) {
		r := httptest.NewRequest(http.MethodGet, shelfAPI, nil)
		r.Header["Authorization"] = []string{header}
		got, err := readingBearer.Token(r)
		legacy := legacyReadingBearer(header)
		if legacy != "" && got != legacy {
			t.Fatalf("legacy accepted %q but the new bearer returned %q, %v", header, got, err)
		}
		if err == nil && !readingTokenShape(got) {
			t.Fatalf("accepted %q, which is not shaped like a reading token", got)
		}
		if err == nil && legacy == "" && legacyReadingBearer("Bearer "+got) == "" {
			t.Fatalf("accepted %q from %q, which the legacy check never would", got, header)
		}
	})
}
