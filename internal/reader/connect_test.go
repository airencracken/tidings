// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/airencracken/comfylib/clientip"
	"github.com/airencracken/comfylib/connect"
	"github.com/airencracken/comfylib/connect/connecttest"
	"github.com/airencracken/comfylib/totp"
	"github.com/airencracken/comfylib/twofactor"
)

// connectBrowser is a visitor's browser on a running Tidings.
type connectBrowser struct {
	t      *testing.T
	h      *harness
	base   string
	client *http.Client
}

func newConnectBrowser(t *testing.T, h *harness, member int64) *connectBrowser {
	t.Helper()
	server := httptest.NewServer(h.app)
	t.Cleanup(server.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &connectBrowser{t: t, h: h, base: server.URL, client: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if member != 0 {
		u, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		jar.SetCookies(u, []*http.Cookie{{Name: h.app.cookieName(), Value: h.tokens[member], Path: "/"}})
	}
	return b
}

type connectReply struct {
	status         int
	location, body string
	header         http.Header
}

func (b *connectBrowser) do(method, path string, form url.Values) connectReply {
	b.t.Helper()
	r, err := http.NewRequestWithContext(b.t.Context(), method, b.base+path, strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", b.base)
	}
	response, err := b.client.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }() // read-only
	body, err := io.ReadAll(response.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return connectReply{response.StatusCode, response.Header.Get("Location"), string(body), response.Header}
}

var (
	connectCSRF    = regexp.MustCompile(`name="csrf" value="([a-f0-9]{64})"`)
	connectFactor  = regexp.MustCompile(`id="authenticator-key">([^<]+)`)
	connectRecover = regexp.MustCompile(`<li><code>([A-Z2-9]{5}-[A-Z2-9]{5})</code></li>`)
)

// submit opens page, then posts form to path with the page's form token.
func (b *connectBrowser) submit(page, path string, form url.Values) connectReply {
	b.t.Helper()
	opened := b.do(http.MethodGet, page, nil)
	match := connectCSRF.FindStringSubmatch(opened.body)
	if match == nil {
		b.t.Fatalf("%s: %d without a form token", page, opened.status)
	}
	form.Set("csrf", match[1])
	return b.do(http.MethodPost, path, form)
}

// ask starts a connection and returns the approval page's path.
func (b *connectBrowser) ask(flows *connect.Flows) string {
	b.t.Helper()
	target, err := flows.Begin("me", "overlook", "tidings", b.base, connecttest.Reader)
	if err != nil {
		b.t.Fatal(err)
	}
	return strings.TrimPrefix(target, b.base)
}

func (b *connectBrowser) decide(page, password string) connectReply {
	b.t.Helper()
	u, err := url.Parse(page)
	if err != nil {
		b.t.Fatal(err)
	}
	form := u.Query()
	form.Set("decision", "allow")
	form.Set("current_password", password)
	return b.submit(page, connect.Path, form)
}

// approve allows a connection and returns what Overlook's server would hold.
func (b *connectBrowser) approve() (connect.Flow, string) {
	b.t.Helper()
	flows := &connect.Flows{}
	got := b.decide(b.ask(flows), testPassword)
	back, err := url.Parse(got.location)
	if err != nil || got.status != http.StatusSeeOther {
		b.t.Fatalf("approval: %d to %q", got.status, got.location)
	}
	flow, code, err := flows.Return("me", back.Query())
	if err != nil {
		b.t.Fatal(err)
	}
	return flow, code
}

func readingTokens(t *testing.T, h *harness) int {
	t.Helper()
	var n int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM reading_tokens").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestConnectContract(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	b := newConnectBrowser(t, h, 2)
	connecttest.Check(t, connecttest.App{
		ID: "tidings", URL: b.base, Member: b.client, Username: "alice", Password: testPassword,
		ReadPath: shelfAPI + "?shelf=unread", SignIn: "/login",
		ChangePassword: func(t *testing.T) {
			// What "tidings set-password" does, from another process.
			if err := h.store.ResetPassword(t.Context(), "alice", "a new quiet morning"); err != nil {
				t.Fatal(err)
			}
		},
	})
	if n := readingTokens(t, h); n != 0 {
		t.Fatalf("%d reading tokens left behind", n)
	}
}

func TestConnectPageKeepsItsOwnPolicies(t *testing.T) {
	t.Parallel()
	b := newConnectBrowser(t, webHarness(t), 2)
	got := b.do(http.MethodGet, b.ask(&connect.Flows{}), nil)
	if policy := got.header.Get("Content-Security-Policy"); got.status != http.StatusOK || !strings.Contains(policy, "form-action 'self' "+connecttest.Reader) {
		t.Errorf("%d with policy %q", got.status, policy)
	}
	// no-referrer would make browsers send Origin: null with the form.
	if policy := got.header.Values("Referrer-Policy"); len(policy) != 1 || policy[0] != "same-origin" {
		t.Errorf("referrer policy %q", policy)
	}
}

func TestConnectWarnsBeforeReplacingTheToken(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	b := newConnectBrowser(t, h, 2)
	const notice = "will stop working"
	// Another member's token is no concern of alice's.
	if _, err := h.store.replaceReadingToken(t.Context(), 3, newReadingTokenGrant()); err != nil {
		t.Fatal(err)
	}
	if got := b.do(http.MethodGet, b.ask(&connect.Flows{}), nil); strings.Contains(got.body, notice) {
		t.Error("warned a member who has no reading token")
	}
	old, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	if got := b.do(http.MethodGet, b.ask(&connect.Flows{}), nil); !strings.Contains(got.body, notice) {
		t.Error("did not warn that the current token stops working")
	}
	reads := func(raw string) int {
		return shelfRequest(h, http.MethodGet, shelfAPI+"?shelf=unread", raw, "127.0.0.1:1").Code
	}
	flow, code := b.approve()
	if reads(old) != http.StatusOK {
		t.Error("approval alone replaced the token")
	}
	access, err := connect.Client{}.Exchange(t.Context(), flow, code)
	if err != nil {
		t.Fatal(err)
	}
	if reads(old) != http.StatusUnauthorized || reads(access.Key) != http.StatusOK {
		t.Error("the connection did not replace the token")
	}
}

// The approval page and the token page accept exactly the same passwords.
func TestConnectAsksForTheCurrentPassword(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	b := newConnectBrowser(t, h, 2)
	for _, password := range []string{"", "not the password", testPassword + " ", testPassword + "\x00", testPassword + strings.Repeat("x", 80), "' OR 1=1 --"} {
		got := b.decide(b.ask(&connect.Flows{}), password)
		if got.status != http.StatusUnprocessableEntity || got.location != "" || !strings.Contains(got.body, "Current password is incorrect") {
			t.Errorf("approval with %q: %d to %q", password, got.status, got.location)
		}
		page := h.request(2, http.MethodPost, "/account/reading-token", url.Values{"action": {"create"}, "current": {password}})
		if page.Code != http.StatusBadRequest {
			t.Errorf("token page with %q: %d", password, page.Code)
		}
	}
	if n := readingTokens(t, h); n != 0 {
		t.Fatalf("a wrong password made %d reading tokens", n)
	}
}

func TestConnectRefusesAccountsThatCannotSignIn(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ change, says string }{
		"suspended": {"UPDATE users SET suspended=1 WHERE id=2", "expired"},
		"pending":   {"UPDATE users SET join_nonce=printf('%032d',0) WHERE id=2", "can no longer sign in"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := webHarness(t)
			b := newConnectBrowser(t, h, 2)
			flow, code := b.approve()
			if _, err := h.store.DB.Exec(test.change); err != nil {
				t.Fatal(err)
			}
			var problem connect.Problem
			if _, err := (connect.Client{}).Exchange(t.Context(), flow, code); !errors.As(err, &problem) || !strings.Contains(problem.Error(), test.says) {
				t.Errorf("exchange returned %v", err)
			}
			if got := b.do(http.MethodGet, b.ask(&connect.Flows{}), nil); got.location != "/login" {
				t.Errorf("approval page: %d to %q", got.status, got.location)
			}
			if n := readingTokens(t, h); n != 0 {
				t.Errorf("%d reading tokens", n)
			}
		})
	}
}

// Mint refuses on its own too, whatever the stamp said a moment earlier.
func TestConnectMintRefusesASuspendedAccount(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	var problem connect.Problem
	if _, key, err := h.store.connectReadingToken(t.Context(), 2, ""); key != "" || !errors.As(err, &problem) {
		t.Errorf("made %d characters of token, %v", len(key), err)
	}
	if n := readingTokens(t, h); n != 0 {
		t.Errorf("%d reading tokens", n)
	}
}

func TestReadingTokenStampFollowsRevocation(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	stamp := func(member int64) string {
		t.Helper()
		got, err := h.store.readingTokenStamp(t.Context(), member)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first, other := stamp(2), stamp(3)
	if _, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant()); err != nil {
		t.Fatal(err)
	}
	if stamp(2) != first {
		t.Error("making a token changed the stamp")
	}
	var hash string
	if err := h.store.DB.QueryRow("SELECT password FROM users WHERE id=2").Scan(&hash); err != nil || strings.Contains(first, hash) {
		t.Errorf("the stamp shows the password hash, %v", err)
	}
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if stamp(2) == first {
		t.Error("suspension kept the stamp")
	}
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=0 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetPassword(t.Context(), "alice", testPassword); err != nil {
		t.Fatal(err)
	}
	if stamp(2) == first {
		t.Error("a password change kept the stamp")
	}
	if stamp(3) != other {
		t.Error("another member's stamp changed")
	}
	if _, err := h.store.readingTokenStamp(t.Context(), 999); err == nil {
		t.Error("stamped a missing account")
	}
}

func TestConnectEndNeedsTheWholeToken(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	raw, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.store.replaceReadingToken(t.Context(), 3, newReadingTokenGrant()); err != nil {
		t.Fatal(err)
	}
	b := newConnectBrowser(t, h, 0)
	for _, wrong := range []string{raw[:len(raw)-1] + "g", raw[:20], raw + "0", strings.ToUpper(raw)} {
		if err := (connect.Client{}).End(t.Context(), b.base, wrong); err != nil {
			t.Errorf("ending an unknown token: %v", err)
		}
	}
	if n := readingTokens(t, h); n != 2 {
		t.Fatalf("a wrong secret left %d reading tokens, want 2", n)
	}
	if err := (connect.Client{}).End(t.Context(), b.base, raw); err != nil {
		t.Fatal(err)
	}
	var user int64
	if err := h.store.DB.QueryRow("SELECT user_id FROM reading_tokens").Scan(&user); err != nil || user != 3 {
		t.Fatalf("left member %d's token, %v; want only member 3's", user, err)
	}
}

// Codes and tokens travel only where the reading-shelf API accepts tokens.
func TestConnectServerRoutesNeedASecureConnection(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	raw, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{connect.TokenPath, connect.EndPath} {
		w := shelfRequest(h, http.MethodPost, path, raw, "198.51.100.4:1234")
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"message"`) {
			t.Errorf("%s over plain HTTP: %d %s", path, w.Code, w.Body)
		}
	}
	if n := readingTokens(t, h); n != 1 {
		t.Fatal("a token was ended over plain HTTP")
	}
	if w := shelfRequest(h, http.MethodPost, "https://tidings.example.test"+connect.EndPath, raw, "198.51.100.4:1234"); w.Code != http.StatusNoContent {
		t.Fatalf("end over HTTPS: %d", w.Code)
	}
}

func TestSecureTransportBelievesOnlyTrustedProxies(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	trusted, err := clientip.ParseTrusted("172.18.0.1, 2001:db8::1", "TIDINGS_TRUSTED_PROXIES")
	if err != nil {
		t.Fatal(err)
	}
	h.app.config.TrustedProxies = clientip.Resolver{Trusted: trusted}
	raw, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	const proxy, stranger = "172.18.0.1:4000", "198.51.100.4:4000"
	for _, test := range []struct {
		name, peer string
		proto      []string
		secure     bool
	}{
		{"trusted proxy", proxy, []string{"https"}, true},
		{"trusted proxy in capitals", proxy, []string{" HTTPS "}, true},
		{"IPv6 proxy", "[2001:db8::1]:4000", []string{"https"}, true},
		{"IPv4-mapped proxy", "[::ffff:172.18.0.1]:4000", []string{"https"}, true},
		{"every value https", proxy, []string{"https, https", "https"}, true},
		{"this machine", "127.0.0.1:4000", nil, true},
		{"spoofed", stranger, []string{"https"}, false},
		{"spoofed from a mapped address", "[::ffff:198.51.100.4]:4000", []string{"https"}, false},
		{"a neighbor of the proxy", "172.18.0.2:4000", []string{"https"}, false},
		{"no header", proxy, nil, false},
		{"plain HTTP", proxy, []string{"http"}, false},
		{"empty", proxy, []string{""}, false},
		{"visitor's http kept", proxy, []string{"http, https"}, false},
		{"visitor's https kept", proxy, []string{"https, http"}, false},
		{"repeated and mixed", proxy, []string{"http", "https"}, false},
		{"repeated and mixed the other way", proxy, []string{"https", "http"}, false},
		{"empty entry", proxy, []string{"https,,https"}, false},
		{"trailing comma", proxy, []string{"https,"}, false},
		{"not a scheme", proxy, []string{"https;http"}, false},
		{"no peer", "", []string{"https"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			send := func(method, path, authorization string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, nil)
				r.RemoteAddr = test.peer
				r.Header["X-Forwarded-Proto"] = test.proto
				// Claims in other headers never count.
				r.Header.Set("Forwarded", "proto=https")
				r.Header.Set("X-Forwarded-For", "127.0.0.1")
				if authorization != "" {
					r.Header.Set("Authorization", "Bearer "+authorization)
				}
				r.AddCookie(&http.Cookie{Name: h.app.cookieName(), Value: h.tokens[2]})
				w := httptest.NewRecorder()
				h.app.ServeHTTP(w, r)
				return w
			}
			shelf, end := http.StatusForbidden, http.StatusForbidden
			if test.secure {
				shelf, end = http.StatusOK, http.StatusNoContent
			}
			if w := send(http.MethodGet, shelfAPI+"?shelf=unread", raw); w.Code != shelf {
				t.Errorf("reading shelf: %d, want %d", w.Code, shelf)
			}
			// A token nobody has, so the real one stays for the next case.
			if w := send(http.MethodPost, connect.EndPath, raw+"0"); w.Code != end {
				t.Errorf("end: %d, want %d", w.Code, end)
			}
			target, err := (&connect.Flows{}).Begin("me", "overlook", "tidings", "https://tidings.example.test", connecttest.Reader)
			if err != nil {
				t.Fatal(err)
			}
			w := send(http.MethodGet, strings.TrimPrefix(target, "https://tidings.example.test"), "")
			if offers := strings.Contains(w.Body.String(), `value="allow"`); w.Code != http.StatusOK || offers != test.secure || strings.Contains(w.Body.String(), "TIDINGS_TRUSTED_PROXIES") == test.secure {
				t.Errorf("approval page: %d, offers Allow %t, want %t", w.Code, offers, test.secure)
			}
		})
	}
}

func TestConnectIsRefusedInTheDemo(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	h.app.config.Demo = true
	b := newConnectBrowser(t, h, 2)
	page := b.ask(&connect.Flows{})
	if got := b.do(http.MethodGet, page, nil); strings.Contains(got.body, `value="allow"`) || !strings.Contains(got.body, "This demo cannot be connected") {
		t.Errorf("the demo offers a connection: %d", got.status)
	}
	if got := b.decide(page, testPassword); got.status != http.StatusForbidden || got.location != "" {
		t.Errorf("approval in the demo: %d to %q", got.status, got.location)
	}
}

func TestSignInReturnsToTheApprovalPage(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	password := url.Values{"username": {"alice"}, "password": {testPassword}}
	b := newConnectBrowser(t, h, 0)
	page := b.ask(&connect.Flows{})
	if got := b.do(http.MethodGet, page, nil); got.location != "/login" {
		t.Fatalf("signed out: %d to %q", got.status, got.location)
	}
	b.submit("/login", "/login", password)
	if got := b.do(http.MethodGet, signedInPath, nil); got.location != page {
		t.Errorf("signing in went to %q, want the approval page", got.location)
	}
	if got := b.do(http.MethodGet, page, nil); got.status != http.StatusOK {
		t.Errorf("approval page: %d", got.status)
	}
	ordinary := newConnectBrowser(t, h, 0)
	if got := ordinary.submit("/login", "/login", password); got.location != signedInPath {
		t.Errorf("the password step went to %q", got.location)
	}
	if got := ordinary.do(http.MethodGet, signedInPath, nil); got.location != "/" {
		t.Errorf("an ordinary sign-in went to %q", got.location)
	}
	// Shared sign-in finishes on the same path as a password.
	r := httptest.NewRequest(http.MethodGet, "/auth/shared/callback", nil)
	if target, err := h.app.sharedSignIn(httptest.NewRecorder(), r, 2); err != nil || target != signedInPath {
		t.Errorf("shared sign-in goes to %q, %v", target, err)
	}
}

func TestSecondFactorReturnsToTheApprovalPage(t *testing.T) {
	t.Setenv("TIDINGS_TOTP_KEY", strings.Repeat("ab", 32))
	h := webHarness(t)
	enrolled := newConnectBrowser(t, h, 2)
	enrolled.submit(twofactor.AccountPath, twofactor.AccountPath, url.Values{"action": {"start"}, "password": {testPassword}})
	key := connectFactor.FindStringSubmatch(enrolled.do(http.MethodGet, twofactor.AccountPath, nil).body)
	if key == nil {
		t.Fatal("no authenticator key")
	}
	code, err := totp.Code(key[1], time.Now())
	if err != nil {
		t.Fatal(err)
	}
	enabled := enrolled.submit(twofactor.AccountPath, twofactor.AccountPath, url.Values{"action": {"enable"}, "code": {code}})
	recovery := connectRecover.FindStringSubmatch(enabled.body)
	if recovery == nil {
		t.Fatalf("no recovery codes: %d", enabled.status)
	}

	b := newConnectBrowser(t, h, 0)
	page := b.ask(&connect.Flows{})
	b.do(http.MethodGet, page, nil)
	if got := b.submit("/login", "/login", url.Values{"username": {"alice"}, "password": {testPassword}}); got.location != twofactor.LoginPath {
		t.Fatalf("password step went to %q", got.location)
	}
	got := b.submit(twofactor.LoginPath, twofactor.LoginPath, url.Values{"code": {recovery[1]}})
	if got.location != signedInPath {
		t.Fatalf("second factor went to %q", got.location)
	}
	if got = b.do(http.MethodGet, signedInPath, nil); got.location != page {
		t.Errorf("sign-in finished at %q, want the approval page", got.location)
	}
	b.do(http.MethodGet, page, nil)
	if got = b.do(http.MethodGet, signedInPath, nil); got.location != "/" {
		t.Errorf("without a connection, sign-in finished at %q", got.location)
	}
}

func TestConnectOnAHomeNetwork(t *testing.T) {
	t.Parallel()
	for mode, allowed := range map[connect.PlainHTTP]bool{connect.ThisMachine: false, connect.HomeNetwork: true} {
		h := webHarness(t)
		app, err := NewApp(t.Context(), h.store, Config{BaseURL: "https://tidings.example.test", PlainHTTP: mode})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.Wait)
		h.app = app
		b := newConnectBrowser(t, h, 2)
		connecttest.CheckHome(t, connecttest.App{ID: "tidings", SignIn: "/login", URL: b.base, Member: b.client}, allowed)
	}
}

// Both the visitor and the address they used must be on the home network.
func TestHomeTransport(t *testing.T) {
	t.Parallel()
	trusted, err := clientip.ParseTrusted("172.18.0.1", "TIDINGS_TRUSTED_PROXIES")
	if err != nil {
		t.Fatal(err)
	}
	h := webHarness(t)
	h.app.config.TrustedProxies = clientip.Resolver{Trusted: trusted}
	raw, err := h.store.replaceReadingToken(t.Context(), 2, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	listed, err := connect.ParsePlainHTTP("tidings", "nas.local,100.64.0.0/10")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, host, peer, forwarded string
		home, listed                bool
	}{
		{"at home", "192.168.1.30:8085", "192.168.1.20:4000", "", true, true},
		{"at home over IPv6", "[fd12::30]:8085", "[fd12::20]:4000", "", true, true},
		{"through a proxy at home", "192.168.1.30:8085", "172.18.0.1:4000", "192.168.1.20", true, true},
		{"a visitor from outside", "192.168.1.30:8085", "198.51.100.4:4000", "", false, false},
		{"a proxied visitor from outside", "192.168.1.30:8085", "172.18.0.1:4000", "198.51.100.4", false, false},
		{"an unlisted proxy at a public name", "tidings.example.test", "192.168.1.2:4000", "198.51.100.4", false, false},
		{"a public address", "198.51.100.9", "192.168.1.20:4000", "", false, false},
		{"a local name", "nas.local:8085", "192.168.1.20:4000", "", false, true},
		{"a listed range", "100.64.0.3:8085", "100.64.0.9:4000", "", false, true},
		{"a listed name from outside", "nas.local:8085", "198.51.100.4:4000", "", false, false},
		{"no peer", "192.168.1.30:8085", "", "", false, false},
	} {
		for _, mode := range []connect.PlainHTTP{connect.ThisMachine, connect.HomeNetwork, listed} {
			h.app.config.PlainHTTP = mode
			r := httptest.NewRequest(http.MethodGet, shelfAPI+"?shelf=unread", nil)
			r.Host, r.RemoteAddr = test.host, test.peer
			if test.forwarded != "" {
				r.Header.Set("X-Forwarded-For", test.forwarded)
			}
			r.Header.Set("Authorization", "Bearer "+raw)
			w := httptest.NewRecorder()
			h.app.ServeHTTP(w, r)
			want := http.StatusForbidden
			if test.home && mode == connect.HomeNetwork || test.listed && mode == listed {
				want = http.StatusOK
			}
			if w.Code != want {
				t.Errorf("%s, mode %v: %d, want %d", test.name, mode, w.Code, want)
			}
		}
	}
}
