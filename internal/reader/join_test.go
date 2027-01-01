// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/airencracken/comfylib/apiscope"
	"github.com/airencracken/comfylib/displaytime"
	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/join/jointest"
	"github.com/airencracken/comfylib/token"
	"golang.org/x/crypto/bcrypt"
)

// pendingAccount makes a pending account with testPassword, as the request
// form would, and returns its request.
func pendingAccount(t *testing.T, s *Store, username string) join.Request {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.joinStore().Create(t.Context(), join.NewAccount{Username: username, PasswordHash: string(hash),
		Message: "Hello from " + username, Via: "form", Requested: time.Now().UTC().Truncate(time.Second), Nonce: join.NewNonce()}, 50)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// withoutJoinTrigger runs plant with one of schema 25's refusing triggers
// dropped, to plant a row no code path can make, and puts it back.
func withoutJoinTrigger(t *testing.T, s *Store, trigger string, plant func() error) {
	t.Helper()
	if _, err := s.DB.Exec("DROP TRIGGER " + trigger); err != nil {
		t.Fatal(err)
	}
	err := plant()
	if _, again := s.DB.Exec(migrationV25); again != nil {
		t.Fatal(again)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestJoinStoreContract(t *testing.T) {
	t.Parallel()
	stores := map[join.Store]*Store{}
	var mu sync.Mutex
	owner := func(s join.Store) *Store {
		mu.Lock()
		defer mu.Unlock()
		return stores[s]
	}
	jointest.CheckStore(t, jointest.StoreSetup{
		Open: func(t *testing.T) (join.Store, int64) {
			s, err := openMigratedStore(filepath.Join(t.TempDir(), "data"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			hash, err := bcrypt.GenerateFromPassword([]byte(jointest.ExistingPassword), bcrypt.MinCost)
			if err != nil {
				t.Fatal(err)
			}
			var id int64
			if err = s.DB.QueryRow("INSERT INTO users(username,password) VALUES(?,?) RETURNING id", jointest.Existing, hash).Scan(&id); err != nil {
				t.Fatal(err)
			}
			js := s.joinStore()
			mu.Lock()
			stores[js] = s
			mu.Unlock()
			return js, id
		},
		Hash: func(password string) (string, error) {
			hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
			return string(hash), err
		},
		Authenticate: func(t *testing.T, js join.Store, username, password string) (int64, error) {
			id, _, err := owner(js).checkCredentials(t.Context(), username, password)
			return id, err
		},
		Privileged: func(t *testing.T, js join.Store, id int64) bool {
			var o bool
			if err := owner(js).DB.QueryRow("SELECT owner FROM users WHERE id=?", id).Scan(&o); err != nil {
				t.Fatal(err)
			}
			return o
		},
	})
}

// joinHarness is a web harness with a source only members can see.
func joinHarness(t *testing.T) *harness {
	t.Helper()
	h := webHarness(t)
	testSource(t, h.store, 2, "private-sentinel", false)
	return h
}

func openRequests(t *testing.T, h *harness) {
	t.Helper()
	if err := h.store.SetAskToJoin(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	// The route checks send six requests from one test address.
	if err := h.store.SetJoinLimits(t.Context(), 1, join.Limits{Waiting: 50, PerHour: 60}); err != nil {
		t.Fatal(err)
	}
}

// signIn posts the real sign-in form and returns every cookie it set.
func (h *harness) signIn(t *testing.T, username, password string) []*http.Cookie {
	t.Helper()
	w := h.request(0, "POST", "/login", url.Values{"username": {username}, "password": {password}})
	return w.Result().Cookies()
}

func TestJoinRoutesContract(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	jointest.CheckRoutes(t, jointest.RoutesSetup{
		Handler: h.app, Requests: h.app.requests, Pages: h.app.joinPages,
		Open:   func(t *testing.T) { openRequests(t, h) },
		SignIn: h.signIn,
		MemberRoutes: []string{"/", "/sources", "/account", "/groups", "/following", "/shared", "/shared/sent", "/shared/links",
			"/highlights", "/edition", "/listening", "/mutes", "/account/reading-token", "/account/export", "/api/v1/export",
			"/subscriptions.opml", "/admin", "/account/invitations"},
		APIRoutes: []jointest.Route{{Method: "GET", Path: "/api/v1/reading-shelf"}},
		APICredential: func(t *testing.T, id int64) func(*http.Request) {
			raw, _ := token.New()
			raw = readingTokenPrefix + raw
			withoutJoinTrigger(t, h.store, "join_pending_no_reading_token", func() error {
				_, err := h.store.DB.Exec("INSERT INTO reading_tokens(user_id,digest,scopes) VALUES(?,?,'read')", id, token.Hash(raw))
				return err
			})
			return func(r *http.Request) {
				r.TLS = &tls.ConnectionState{}
				r.Header.Set("Authorization", "Bearer "+raw)
			}
		},
		Owner: 1,
		Privileged: func(t *testing.T, id int64) bool {
			var o bool
			if err := h.store.DB.QueryRow("SELECT owner FROM users WHERE id=?", id).Scan(&o); err != nil {
				t.Fatal(err)
			}
			return o
		},
		Advance:   func(t *testing.T, d time.Duration) { h.app.joinSkew.Add(int64(d)) },
		Forbidden: []string{"alice", "bob", "private-sentinel"},
	})
}

// browserWithTicket asks to join through the form and returns the cookies
// the waiting page runs on.
func browserWithTicket(t *testing.T, h *harness, username string) []*http.Cookie {
	t.Helper()
	get := httptest.NewRequest("GET", "/ask", nil)
	w := httptest.NewRecorder()
	h.app.ServeHTTP(w, get)
	if w.Code != 200 {
		t.Fatalf("GET /ask = %d", w.Code)
	}
	csrf := regexp.MustCompile(`name="comfy_join_csrf" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if csrf == nil {
		t.Fatalf("no CSRF field on the form:\n%s", w.Body)
	}
	form := url.Values{"comfy_join_csrf": {csrf[1]}, "username": {username}, "password": {testPassword}, "confirm": {testPassword}, "message": {"It's " + username}}
	post := httptest.NewRequest("POST", "/ask", strings.NewReader(form.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range w.Result().Cookies() {
		post.AddCookie(c)
	}
	w = httptest.NewRecorder()
	h.app.ServeHTTP(w, post)
	if w.Code != 303 || w.Header().Get("Location") != "/ask/waiting" {
		t.Fatalf("POST /ask = %d to %q:\n%s", w.Code, w.Header().Get("Location"), w.Body)
	}
	return w.Result().Cookies()
}

func get(h *harness, path string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.app.ServeHTTP(w, r)
	return w
}

// memberRoutes reads every route a.routes registers that needs a session,
// with sample path values, so a new route is checked without listing it.
func memberRoutes(t *testing.T) [][2]string {
	t.Helper()
	source, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatal(err)
	}
	var out [][2]string
	for _, m := range regexp.MustCompile(`a\.mux\.HandleFunc\("(GET|POST) (/[^"]*)"`).FindAllStringSubmatch(string(source), -1) {
		path := m[2]
		switch path {
		case "/login", "/join", "/favicon.ico":
			continue
		}
		path = strings.NewReplacer("{id}", "1", "{action}", "remove", "{key}", "k", "{$}", "").Replace(path)
		out = append(out, [2]string{m[1], path})
	}
	if len(out) < 80 {
		t.Fatalf("found only %d member routes in app.go", len(out))
	}
	return out
}

func TestPendingAccountHitsEveryMemberRoute(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	openRequests(t, h)
	for name, cookies := range map[string][]*http.Cookie{
		"just asked": browserWithTicket(t, h, "pending1"),
		"signed in":  h.signIn(t, "pending1", testPassword),
	} {
		for _, route := range memberRoutes(t) {
			r := httptest.NewRequest(route[0], route[1], strings.NewReader(url.Values{"csrf": {"anything"}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			for _, c := range cookies {
				r.AddCookie(c)
			}
			w := httptest.NewRecorder()
			h.app.ServeHTTP(w, r)
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ask/waiting" {
				t.Errorf("%s: %s %s = %d to %q, want the waiting page", name, route[0], route[1], w.Code, w.Header().Get("Location"))
			}
		}
	}
	var sessions int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM sessions s JOIN users u ON u.id=s.user_id WHERE u.join_nonce IS NOT NULL").Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("a pending account holds %d sessions: %v", sessions, err)
	}
}

// Every query that treats a user as a member leaves pending accounts out,
// and the schema refuses what slipped past them.
func TestPendingAccountIsNoMember(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	s, ctx := h.store, t.Context()
	p := pendingAccount(t, s, "waiting1")
	feed := testSource(t, s, 2, "shared-story", false)
	story := entryID(t, s, feed)

	if id, _, err := s.checkCredentials(ctx, "waiting1", testPassword); !errors.Is(err, join.ErrPending) || id != p.ID {
		t.Fatalf("right password = %d, %v; want ErrPending", id, err)
	}
	if _, _, err := s.checkCredentials(ctx, "waiting1", "the wrong password"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("wrong password = %v; want ErrCredentials, never ErrPending", err)
	}
	if _, err := s.Login(ctx, "waiting1", testPassword); err == nil {
		t.Fatal("Login made a session for a pending account")
	}
	var hash string
	if err := s.DB.QueryRow("SELECT CAST(password AS TEXT) FROM users WHERE id=?", p.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if _, err := s.passwordSession(ctx, p.ID, hash); err == nil {
		t.Fatal("passwordSession made a session for a pending account")
	}
	if _, err := s.LoginSession(ctx, p.ID); err == nil {
		t.Fatal("community sign-in made a session for a pending account")
	}
	raw := strings.Repeat("7", 64)
	withoutJoinTrigger(t, s, "join_pending_no_session", func() error {
		_, err := s.DB.Exec("INSERT INTO sessions(token,user_id,expires) VALUES(?,?,?)", token.Hash(raw), p.ID, time.Now().Add(time.Hour).Unix())
		return err
	})
	if _, err := s.Session(ctx, raw); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a planted session for a pending account = %v; want no session", err)
	}
	if _, err := s.replaceReadingToken(ctx, p.ID, newReadingTokenGrant()); err == nil {
		t.Fatal("a pending account got a reading token")
	}
	recipients, err := s.shareRecipients(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range recipients {
		if u.ID == p.ID {
			t.Fatal("a pending account is offered under Send to someone")
		}
	}
	if err := s.ShareStory(ctx, 2, story, []int64{p.ID}, "for you"); err == nil {
		t.Fatal("a story was sent to a pending account")
	}
	if ok, err := s.storyShareableBy(ctx, story, p.ID); err != nil || ok {
		t.Fatalf("a pending account may share by link: %v %v", ok, err)
	}
	if err := s.SetTimezone(ctx, p.ID, "Europe/London"); err == nil {
		var n int
		if err := s.DB.QueryRow("SELECT count(*) FROM comfy_display_timezones WHERE member=?", p.ID).Scan(&n); err != nil || n != 0 {
			t.Fatal("a pending account saved a time zone")
		}
	}
	members, err := s.Members(ctx, testTimes)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if m.ID == p.ID {
			t.Fatal("a pending account is listed among members")
		}
	}
	for _, action := range []string{"suspend", "resume", "remove"} {
		if err := s.ManageMember(ctx, 1, p.ID, action, "waiting1", testPassword); !errors.Is(err, errNoMember) {
			t.Fatalf("member action %s on a pending account = %v; want errNoMember", action, err)
		}
	}
	metrics, err := s.Metrics(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if metrics[0].Label != "Members" || metrics[0].Value != 3 {
		t.Fatalf("members metric counts pending accounts: %+v", metrics[0])
	}
	// The schema refuses each grant outright.
	for name, statement := range map[string]string{
		"session":       "INSERT INTO sessions(token,user_id,expires) VALUES('" + strings.Repeat("a", 64) + "',?,1)",
		"reading token": "INSERT INTO reading_tokens(user_id,digest) VALUES(?,'" + strings.Repeat("b", 64) + "')",
		"share link": "INSERT INTO share_links(entry_id,user_id,prefix,digest,created_at,expires_at) VALUES(" + fmt.Sprint(story) +
			",?,'abcdefabcdef','" + strings.Repeat("c", 64) + "',1,2)",
		"sent story":     "INSERT INTO shared_stories(sender_id,recipient_id,entry_id,sent) VALUES(2,?," + fmt.Sprint(story) + ",1)",
		"received story": "INSERT INTO shared_stories(sender_id,recipient_id,entry_id,sent) VALUES(?,2," + fmt.Sprint(story) + ",1)",
		"edition":        "INSERT INTO morning_editions(user_id) VALUES(?)",
		"owner":          "UPDATE users SET owner=1 WHERE id=?",
	} {
		if _, err := s.DB.Exec(statement, p.ID); err == nil {
			t.Errorf("the schema let a pending account have a %s", name)
		}
	}
}

var testTimes = displaytime.New("UTC")

func TestJoinSchemaChecks(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	for name, statement := range map[string]string{
		"short nonce":          "INSERT INTO users(username,password,join_nonce) VALUES('x1','h','abc')",
		"upper-case nonce":     "INSERT INTO users(username,password,join_nonce) VALUES('x2','h','" + strings.Repeat("A", 32) + "')",
		"pending owner":        "INSERT INTO users(username,password,owner,join_nonce) VALUES('x3','h',1,'" + strings.Repeat("a", 32) + "')",
		"long message":         "INSERT INTO users(username,password,join_message) VALUES('x4','h','" + strings.Repeat("m", 501) + "')",
		"long via":             "INSERT INTO users(username,password,join_via) VALUES('x5','h','" + strings.Repeat("v", 33) + "')",
		"zero request time":    "INSERT INTO users(username,password,join_requested_at) VALUES('x6','h',0)",
		"unknown approver":     "INSERT INTO users(username,password,join_approved_by) VALUES('x7','h',999)",
		"switch not a flag":    "UPDATE instance_options SET ask_to_join=2",
		"no waiting requests":  "UPDATE instance_options SET join_waiting_limit=0",
		"too many waiting":     "UPDATE instance_options SET join_waiting_limit=1001",
		"no requests an hour":  "UPDATE instance_options SET join_hourly_limit=0",
		"too many in an hour":  "UPDATE instance_options SET join_hourly_limit=61",
		"null waiting limit":   "UPDATE instance_options SET join_waiting_limit=NULL",
		"null request switch":  "UPDATE instance_options SET ask_to_join=NULL",
		"null message":         "INSERT INTO users(username,password,join_message) VALUES('x8','h',NULL)",
		"pending becomes host": "INSERT INTO users(username,password,owner,join_nonce) VALUES('x9','h',1,'" + strings.Repeat("0", 32) + "')",
	} {
		if _, err := s.DB.Exec(statement); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// Deleting the approving owner keeps the member and forgets who approved.
	p := pendingAccount(t, s, "joiner")
	ok, err := s.joinStore().Approve(t.Context(), p.Key(), 1, time.Now(), time.Now().Add(-join.Lifetime))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := s.DB.Exec("UPDATE users SET owner=1 WHERE id=2; DELETE FROM users WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.joinStore().Lookup(t.Context(), p.ID)
	if err != nil || !got.JoinedByRequest() || got.Approver != 0 || got.Message != p.Message {
		t.Fatalf("after the approver was deleted: %+v, %v", got, err)
	}
}

// v24 rebuilds the database as schema 24 had it: without the users and
// instance_options columns, index and triggers schema 25 adds, or schema
// 26's reading history.
func v24(t *testing.T, db *sql.DB) {
	t.Helper()
	var create string
	if err := db.QueryRow("SELECT sql FROM sqlite_schema WHERE type='table' AND name='users'").Scan(&create); err != nil {
		t.Fatal(err)
	}
	var keep []string
	for _, column := range migratedTestColumn(t, db, "SELECT name FROM pragma_table_info('users') ORDER BY cid") {
		if !strings.HasPrefix(column, "join_") {
			keep = append(keep, column)
		}
	}
	for _, column := range joinUserColumns {
		clause := ", " + column.name + " " + column.definition
		if !strings.Contains(create, clause) {
			t.Fatalf("users has no %q", clause)
		}
		create = strings.Replace(create, clause, "", 1)
	}
	create = strings.Replace(create, "CREATE TABLE users (", "CREATE TABLE users_v24 (", 1)
	triggers := migratedTestColumn(t, db, "SELECT sql FROM sqlite_schema WHERE type='trigger' AND tbl_name='users' ORDER BY name")
	statements := []string{"PRAGMA foreign_keys=OFF", "BEGIN",
		"DROP INDEX users_join_pending", "DROP TRIGGER join_pending_no_session", "DROP TRIGGER join_pending_no_reading_token",
		"DROP TRIGGER join_pending_no_share_link", "DROP TRIGGER join_pending_no_shared_story", "DROP TRIGGER join_pending_no_edition",
		create, "INSERT INTO users_v24(" + strings.Join(keep, ",") + ") SELECT " + strings.Join(keep, ",") + " FROM users",
		"DROP TABLE users", "ALTER TABLE users_v24 RENAME TO users"}
	statements = append(statements, triggers...)
	statements = append(statements, "ALTER TABLE instance_options DROP COLUMN link_places", "ALTER TABLE instance_options DROP COLUMN ask_to_join", "ALTER TABLE instance_options DROP COLUMN join_waiting_limit",
		"ALTER TABLE instance_options DROP COLUMN join_hourly_limit",
		// Schema 26's reading history came later still.
		"DROP TABLE reading_events", "ALTER TABLE instance_options DROP COLUMN reading_dashboard",
		// So did schema 29's directory profiles.
		"DROP TABLE catalog_profile_stories", "DROP TABLE catalog_profiles", "ALTER TABLE instance_options DROP COLUMN catalog_refresh", "ALTER TABLE instance_options DROP COLUMN wander_refresh", "DROP TABLE small_web_checks",
		// And schema 33's front pages.
		"DROP TABLE frontpage_hidden", "DROP TABLE frontpage_picks", "DROP TABLE frontpage_sites", "DROP TABLE frontpage_stories",
		"DROP TABLE frontpage_days", "DROP TABLE frontpage_sources", "ALTER TABLE instance_options DROP COLUMN frontpages",
		// And schema 34's name corrections.
		"DROP TABLE name_fixes", "DROP TABLE topic_fixes", "DROP TABLE guessed_topics", "DROP TABLE followed_names", "DROP TABLE story_splits",
		"PRAGMA user_version=24", "COMMIT", "PRAGMA foreign_keys=ON")
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if got := migratedTestColumn(t, db, "SELECT name FROM pragma_table_info('users') WHERE name LIKE 'join%'"); len(got) != 0 {
		t.Fatalf("schema 24 fixture still has %q", got)
	}
}

func schemaDump(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return migratedTestColumn(t, db, `SELECT type || ' ' || name || ' ' || tbl_name || ' ' || coalesce(sql, '') FROM sqlite_schema ORDER BY type, name`)
}

func TestJoinMigrationFromSchema24(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := testSource(t, s, 2, "before-requests", false)
	if err := s.SetState(t.Context(), 2, entryID(t, s, feed), "saved", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("UPDATE users SET suspended=1 WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	v24(t, s.DB)
	dir := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var version, saved, pending, owners int
	if err := upgraded.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchema || currentSchema < 25 {
		t.Fatalf("schema %d: %v", version, err)
	}
	if err := upgraded.DB.QueryRow("SELECT count(*) FROM states WHERE saved=1").Scan(&saved); err != nil || saved != 1 {
		t.Fatal("upgrade lost reading state")
	}
	if err := upgraded.DB.QueryRow("SELECT count(*) FROM users WHERE join_nonce IS NOT NULL OR join_approved_at IS NOT NULL OR join_message<>''").Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("existing accounts changed state: %d %v", pending, err)
	}
	if err := upgraded.DB.QueryRow("SELECT count(*) FROM users WHERE owner=1 AND id=1").Scan(&owners); err != nil || owners != 1 {
		t.Fatal("upgrade lost the owner")
	}
	if on, err := upgraded.AskToJoin(t.Context()); err != nil || on {
		t.Fatalf("requests to join are on after the upgrade: %v %v", on, err)
	}
	if l, err := upgraded.JoinLimits(t.Context()); err != nil || l != join.DefaultLimits() {
		t.Fatalf("limits after the upgrade: %+v %v", l, err)
	}
	if id, _, err := upgraded.checkCredentials(t.Context(), "alice", testPassword); err != nil || id != 2 {
		t.Fatalf("a member cannot sign in after the upgrade: %d %v", id, err)
	}
	if _, _, err := upgraded.checkCredentials(t.Context(), "bob", testPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("a suspended member signs in after the upgrade: %v", err)
	}
	fresh, err := OpenStore(filepath.Join(t.TempDir(), "fresh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fresh.Close() })
	// The schema 24 fixture renames its rebuilt users table into place,
	// which makes SQLite quote the name; nothing else may differ.
	got := schemaDump(t, upgraded.DB)
	for i := range got {
		got[i] = strings.Replace(got[i], `CREATE TABLE "users" (`, "CREATE TABLE users (", 1)
	}
	if want := schemaDump(t, fresh.DB); !reflect.DeepEqual(got, want) {
		t.Errorf("the upgraded schema differs from a fresh install:\n got %q\nwant %q", got, want)
	}
	// Opening again changes nothing.
	before := schemaDump(t, upgraded.DB)
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close() })
	if after := schemaDump(t, again.DB); !reflect.DeepEqual(after, before) {
		t.Error("opening again changed the schema")
	}
}

func TestJoinSchemaOnFreshInstall(t *testing.T) {
	t.Parallel()
	s, err := OpenStore(filepath.Join(t.TempDir(), "fresh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if on, err := s.AskToJoin(t.Context()); err != nil || on {
		t.Fatalf("fresh install: requests to join %v %v", on, err)
	}
	if l, err := s.JoinLimits(t.Context()); err != nil || l != join.DefaultLimits() {
		t.Fatalf("fresh install: limits %+v %v", l, err)
	}
	for _, name := range []string{"users_join_pending", "join_pending_no_session", "join_pending_no_reading_token",
		"join_pending_no_share_link", "join_pending_no_shared_story", "join_pending_no_edition"} {
		if got := migratedTestColumn(t, s.DB, "SELECT name FROM sqlite_schema WHERE name='"+name+"'"); len(got) != 1 {
			t.Errorf("fresh install has no %s", name)
		}
	}
}

// A failure halfway through schema 25 leaves schema 24 exactly as it was.
func TestJoinMigrationIsAtomic(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	v24(t, s.DB)
	if _, err := s.DB.Exec("CREATE TABLE users_join_pending(unrelated TEXT)"); err != nil {
		t.Fatal(err)
	}
	before := schemaDump(t, s.DB)
	dir := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if upgraded, err := OpenStore(dir); err == nil {
		_ = upgraded.Close()
		t.Fatal("the upgrade ignored a conflicting table")
	}
	db, err := sql.Open("sqlite", databaseURI(filepath.Join(dir, "reader.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 24 {
		t.Fatalf("a failed upgrade left schema %d: %v", version, err)
	}
	if after := schemaDump(t, db); !reflect.DeepEqual(after, before) {
		t.Errorf("a failed upgrade changed the schema:\n got %q\nwant %q", after, before)
	}
}

func ownerRequest(h *harness, method, path string, data url.Values) *httptest.ResponseRecorder {
	return h.request(1, method, path, data)
}

func TestAskToJoinSwitchAndLoginLink(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	if w := h.request(0, "GET", "/login", nil); strings.Contains(w.Body.String(), `href="/ask"`) {
		t.Fatal("the sign-in page links to /ask while requests are off")
	}
	if w := get(h, "/ask", nil); w.Code != 404 || !strings.Contains(w.Body.String(), "not taking requests") {
		t.Fatalf("GET /ask while off = %d", w.Code)
	}
	if w := h.request(2, "POST", "/admin/ask-to-join", url.Values{"enabled": {"true"}}); w.Code != 403 {
		t.Fatalf("a member turned requests on: %d", w.Code)
	}
	for _, bad := range []url.Values{{"enabled": {"yes"}}, {"enabled": {"true", "true"}}} {
		if w := ownerRequest(h, "POST", "/admin/ask-to-join", bad); w.Code != 400 {
			t.Fatalf("switch %v = %d", bad, w.Code)
		}
	}
	if w := ownerRequest(h, "POST", "/admin/ask-to-join", url.Values{"enabled": {"true"}, "csrf": {"forged"}}); w.Code != 403 {
		t.Fatalf("switch without CSRF = %d", w.Code)
	}
	if on, _ := h.store.AskToJoin(t.Context()); on {
		t.Fatal("refused posts turned requests on")
	}
	w := ownerRequest(h, "POST", "/admin/ask-to-join", url.Values{"enabled": {"true"}})
	if w.Code != 303 || w.Header().Get("Location") != "/admin?notice=ask-to-join#join-requests" {
		t.Fatalf("switch = %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := h.request(0, "GET", "/login", nil); !strings.Contains(w.Body.String(), `<a href="/ask">Ask to join</a>`) {
		t.Fatal("the sign-in page does not link to /ask")
	}
	if w := get(h, "/ask", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Ask to join") || !strings.Contains(w.Body.String(), "Tidings") {
		t.Fatalf("GET /ask while on = %d", w.Code)
	}
	if w := ownerRequest(h, "GET", "/admin", nil); !strings.Contains(w.Body.String(), `name="enabled" value="true" checked`) {
		t.Fatal("the admin switch does not show requests are on")
	}
	if w := ownerRequest(h, "POST", "/admin/ask-to-join", nil); w.Code != 303 {
		t.Fatal(w.Code)
	}
	if on, _ := h.store.AskToJoin(t.Context()); on {
		t.Fatal("an unticked box left requests on")
	}
	// A suspended owner cannot change it, even through the store.
	if _, err := h.store.DB.Exec("UPDATE users SET owner=1 WHERE id=2; UPDATE users SET suspended=1 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetAskToJoin(t.Context(), 1, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a suspended owner switched requests: %v", err)
	}
	if err := h.store.SetJoinLimits(t.Context(), 1, join.DefaultLimits()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a suspended owner changed limits: %v", err)
	}
}

func TestJoinOwnerQueueApproveAndDecline(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	openRequests(t, h)
	approved := browserWithTicket(t, h, "newcomer")
	browserWithTicket(t, h, "stranger")
	page := ownerRequest(h, "GET", "/admin", nil).Body.String()
	for _, want := range []string{"2 requests to join", "newcomer", "It&#39;s newcomer", "stranger", "Ask to join page", `action="/admin/requests"`, `action="/admin/requests/limits"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the admin page lacks %q", want)
		}
	}
	if !strings.Contains(ownerRequest(h, "GET", "/sources", nil).Body.String(), "2 requests to join") {
		t.Error("the badge is missing on other owner pages")
	}
	if strings.Contains(h.request(2, "GET", "/", nil).Body.String(), "requests to join") {
		t.Error("a member sees the owners' badge")
	}
	list, err := h.app.requests.List(t.Context())
	if err != nil || len(list) != 2 {
		t.Fatal(list, err)
	}
	decide := func(uid int64, r join.Request, decision string) *httptest.ResponseRecorder {
		return h.request(uid, "POST", "/admin/requests", url.Values{"request": {join.RequestField(r.Key())}, "decision": {decision}})
	}
	if w := decide(2, list[0], "approve"); w.Code != 403 {
		t.Fatalf("a member approved a request: %d", w.Code)
	}
	if w := h.request(1, "POST", "/admin/requests", url.Values{"request": {join.RequestField(list[0].Key())}, "decision": {"approve"}, "csrf": {"forged"}}); w.Code != 403 {
		t.Fatalf("an approval without CSRF = %d", w.Code)
	}
	for _, bad := range []url.Values{{"request": {"1"}, "decision": {"approve"}}, {"request": {join.RequestField(list[0].Key())}, "decision": {"promote"}}, {}} {
		if w := ownerRequest(h, "POST", "/admin/requests", bad); w.Code != 400 {
			t.Errorf("decision %v = %d", bad, w.Code)
		}
	}
	// A spoofed id: a member's id with the request's nonce changes nothing.
	if w := decide(1, join.Request{ID: 2, Nonce: list[0].Nonce, State: join.Pending}, "decline"); w.Header().Get("Location") != "/admin?notice=request-gone#join-requests" {
		t.Fatalf("a spoofed decline = %d %q", w.Code, w.Header().Get("Location"))
	}
	if _, err := h.store.joinStore().Lookup(t.Context(), 2); err != nil {
		t.Fatal("a spoofed decline deleted a member")
	}
	if w := decide(1, list[0], "approve"); w.Header().Get("Location") != "/admin?notice=request-approved#join-requests" {
		t.Fatalf("approve = %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := decide(1, list[0], "decline"); w.Header().Get("Location") != "/admin?notice=request-gone#join-requests" {
		t.Fatal("a replayed decision acted on an approved member")
	}
	if w := decide(1, list[1], "decline"); w.Header().Get("Location") != "/admin?notice=request-declined#join-requests" {
		t.Fatal("decline failed")
	}
	if w := decide(1, list[1], "approve"); w.Header().Get("Location") != "/admin?notice=request-gone#join-requests" {
		t.Fatal("a declined request was approved")
	}
	if _, err := h.store.joinStore().Lookup(t.Context(), list[1].ID); !errors.Is(err, join.ErrNotFound) {
		t.Fatal("a declined account is still there")
	}
	notice := ownerRequest(h, "GET", "/admin?notice=request-approved", nil).Body.String()
	for _, want := range []string{"Request approved. They can sign in now.", "Joined by request on", "approved by <bdi class=\"comfy-join-username\">host</bdi>", "It&#39;s newcomer", "No requests are waiting."} {
		if !strings.Contains(notice, want) {
			t.Errorf("after approval the admin page lacks %q", want)
		}
	}
	if strings.Contains(notice, "comfy-join-badge") {
		t.Error("the badge still shows after the queue emptied")
	}
	// The waiting page says so, and the member signs in and reads.
	if w := get(h, "/ask/waiting", approved); !strings.Contains(w.Body.String(), "approved") {
		t.Fatal("the waiting page does not say the request was approved")
	}
	var session string
	for _, c := range h.signIn(t, "newcomer", testPassword) {
		if c.Name == "tidings" {
			session = c.Value
		}
	}
	if session == "" {
		t.Fatal("the approved member got no session")
	}
	w := get(h, "/", []*http.Cookie{{Name: "tidings", Value: session}})
	if w.Code != 200 || strings.Contains(w.Body.String(), ">Admin") {
		t.Fatalf("the approved member: GET / = %d, or sees Admin", w.Code)
	}
	var owner bool
	if err := h.store.DB.QueryRow("SELECT owner FROM users WHERE username='newcomer'").Scan(&owner); err != nil || owner {
		t.Fatal("an approved account became an owner")
	}
}

func TestJoinLimitsForm(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	if w := h.request(2, "POST", "/admin/requests/limits", url.Values{"waiting_limit": {"10"}, "hourly_limit": {"2"}}); w.Code != 403 {
		t.Fatalf("a member changed the limits: %d", w.Code)
	}
	if w := ownerRequest(h, "POST", "/admin/requests/limits", url.Values{"waiting_limit": {"10"}, "hourly_limit": {"2"}, "csrf": {"forged"}}); w.Code != 403 {
		t.Fatalf("limits without CSRF = %d", w.Code)
	}
	for _, bad := range []url.Values{
		{"waiting_limit": {"0"}, "hourly_limit": {"5"}}, {"waiting_limit": {"1001"}, "hourly_limit": {"5"}},
		{"waiting_limit": {"50"}, "hourly_limit": {"61"}}, {"waiting_limit": {"-1"}, "hourly_limit": {"5"}},
		{"waiting_limit": {"ten"}, "hourly_limit": {"5"}}, {"waiting_limit": {"10", "20"}, "hourly_limit": {"5"}},
		{"waiting_limit": {"١٠"}, "hourly_limit": {"5"}}, {"waiting_limit": {strings.Repeat("9", 40)}, "hourly_limit": {"5"}},
	} {
		w := ownerRequest(h, "POST", "/admin/requests/limits", bad)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "Choose 1 to 1000 waiting requests") || !strings.Contains(w.Body.String(), `class="join-limits" open`) {
			t.Errorf("limits %v = %d", bad, w.Code)
		}
	}
	if l, _ := h.store.JoinLimits(t.Context()); l != join.DefaultLimits() {
		t.Fatalf("refused limits were stored: %+v", l)
	}
	w := ownerRequest(h, "POST", "/admin/requests/limits", url.Values{"waiting_limit": {" 7 "}, "hourly_limit": {"3"}})
	if w.Code != 303 || w.Header().Get("Location") != "/admin?notice=join-limits#join-requests" {
		t.Fatalf("limits = %d %q", w.Code, w.Header().Get("Location"))
	}
	if l, _ := h.store.JoinLimits(t.Context()); l != (join.Limits{Waiting: 7, PerHour: 3}) {
		t.Fatalf("limits stored as %+v", l)
	}
	page := ownerRequest(h, "GET", "/admin?notice=join-limits", nil).Body.String()
	if !strings.Contains(page, `value="7"`) || !strings.Contains(page, "Limits saved.") {
		t.Fatal("the limits form does not show the saved values")
	}
	if l, err := h.app.requests.Limits(t.Context()); err != nil || l.Waiting != 7 {
		t.Fatal("requests do not read the owner's limits at once")
	}
}

// Property: any limits within the bounds are stored and read back as they
// are; any outside them are refused by the store and by the schema.
func TestJoinLimitsRoundTripProperty(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	for waiting := -2; waiting <= 1003; waiting += 13 {
		for _, perHour := range []int{-1, 0, 1, 2, 5, 30, 59, 60, 61, 1000} {
			l := join.Limits{Waiting: waiting, PerHour: perHour}
			err := s.SetJoinLimits(t.Context(), 1, l)
			if l.Valid() != (err == nil) || !l.Valid() && !errors.Is(err, join.ErrLimits) {
				t.Fatalf("%+v: valid %v, stored %v", l, l.Valid(), err)
			}
			got, readErr := s.JoinLimits(t.Context())
			if readErr != nil || !got.Valid() || l.Valid() && got != l {
				t.Fatalf("%+v read back as %+v, %v", l, got, readErr)
			}
			if _, err := s.DB.Exec("UPDATE instance_options SET join_waiting_limit=?,join_hourly_limit=?", waiting, perHour); (err == nil) != l.Valid() {
				t.Fatalf("%+v: the schema check disagrees with the bounds: %v", l, err)
			}
		}
	}
}

func TestInvitationSkipsApprovalWhileRequestsAreOn(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	openRequests(t, h)
	pendingAccount(t, h.store, "Claimed")
	code, err := h.store.Invite(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.Join(t.Context(), code, "claimed", testPassword); err == nil {
		t.Fatal("an invitation took a pending account's username")
	}
	if err := h.store.Join(t.Context(), code, "invited", testPassword); err != nil {
		t.Fatal(err)
	}
	if id, _, err := h.store.checkCredentials(t.Context(), "invited", testPassword); err != nil || id == 0 {
		t.Fatalf("an invited member waits for approval: %v", err)
	}
	if n, _ := h.app.requests.Count(t.Context()); n != 1 {
		t.Fatalf("an invitation joined the queue: %d waiting", n)
	}
}

// "tidings set-password" works on a pending account and keeps it pending.
func TestSetPasswordKeepsAccountPending(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	p := pendingAccount(t, s, "forgetful")
	const fresh = "a brand new password"
	if err := s.ResetPassword(t.Context(), "forgetful", fresh); err != nil {
		t.Fatal(err)
	}
	if id, _, err := s.checkCredentials(t.Context(), "forgetful", fresh); !errors.Is(err, join.ErrPending) || id != p.ID {
		t.Fatalf("after set-password: %d %v; want ErrPending", id, err)
	}
	got, err := s.joinStore().Lookup(t.Context(), p.ID)
	if err != nil || got.State != join.Pending || got.Nonce != p.Nonce {
		t.Fatalf("set-password changed the request: %+v %v", got, err)
	}
}

func TestJoinRequestFormAdversarialInput(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	openRequests(t, h)
	q := h.app.requests
	cases := map[string]join.Submission{
		"oversized username": {Username: strings.Repeat("a", 41)},
		"huge username":      {Username: strings.Repeat("a", 5000)},
		"unicode username":   {Username: "zoë"},
		"bidi username":      {Username: "ab\u202ecd"},
		"zero-width":         {Username: "ab\u200bcd"},
		"space":              {Username: "a b"},
		"html username":      {Username: "<script>"},
		"taken, other case":  {Username: "ALICE"},
		"long message":       {Username: "fine1", Message: strings.Repeat("m", 501)},
		"invalid utf-8":      {Username: "fine2", Message: "\xff\xfe"},
		"short password":     {Username: "fine3", Password: "short", Confirm: "short"},
		"long password":      {Username: "fine4", Password: strings.Repeat("p", 73), Confirm: strings.Repeat("p", 73)},
		"mismatch":           {Username: "fine5", Password: testPassword, Confirm: testPassword + "!"},
	}
	for name, s := range cases {
		if s.Password == "" {
			s.Password, s.Confirm = testPassword, testPassword
		}
		if _, err := q.Submit(t.Context(), s); err == nil || !join.IsProblem(err) {
			t.Errorf("%s: %v, want a problem the form shows", name, err)
		}
	}
	if _, err := q.Submit(t.Context(), join.Submission{Username: "ALICE", Password: testPassword, Confirm: testPassword}); q.Text(err) != joinTaken {
		t.Fatalf("taken text = %q", q.Text(err))
	}
	if n, _ := q.Count(t.Context()); n != 0 {
		t.Fatalf("refused submissions made %d requests", n)
	}
	r, err := q.Submit(t.Context(), join.Submission{Username: "bidi-writer", Password: testPassword, Confirm: testPassword,
		Message: "hi \u202e<b>owner</b>\u2066 \x00there"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(r.Message, "\u202e\u2066\x00") {
		t.Fatalf("the stored message kept bidi or control characters: %q", r.Message)
	}
	page := ownerRequest(h, "GET", "/admin", nil).Body.String()
	if strings.Contains(page, "<b>owner</b>") || !strings.Contains(page, "&lt;b&gt;owner&lt;/b&gt;") {
		t.Fatal("the queue does not escape the message")
	}
	// The form refuses posts without its own token, and a session's token.
	w := httptest.NewRecorder()
	post := httptest.NewRequest("POST", "/ask", strings.NewReader(url.Values{"username": {"nocsrf"}, "password": {testPassword}, "confirm": {testPassword},
		"comfy_join_csrf": {token.SessionCSRF(h.tokens[2], "tidings:forms")}}.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.AddCookie(&http.Cookie{Name: "tidings", Value: h.tokens[2]})
	h.app.ServeHTTP(w, post)
	if w.Code != 403 {
		t.Fatalf("a post without the form's token = %d", w.Code)
	}
	// Oversized bodies are refused.
	w = httptest.NewRecorder()
	big := httptest.NewRequest("POST", "/ask", strings.NewReader("message="+strings.Repeat("x", 64<<10)))
	big.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.app.ServeHTTP(w, big)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("an oversized post = %d", w.Code)
	}
	// Cross-origin posts are refused before the form is read.
	w = httptest.NewRecorder()
	cross := httptest.NewRequest("POST", "/ask", strings.NewReader("username=x"))
	cross.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	h.app.ServeHTTP(w, cross)
	if w.Code != 403 {
		t.Fatalf("a cross-site post = %d", w.Code)
	}
}

func TestJoinCapHoldsUnderConcurrentRequests(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	openRequests(t, h)
	if err := h.store.SetJoinLimits(t.Context(), 1, join.Limits{Waiting: 4, PerHour: 60}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	made, paused := 0, 0
	for i := range 24 {
		wg.Go(func() {
			_, err := h.app.requests.Submit(context.Background(), join.Submission{Username: fmt.Sprintf("racer%d", i), Password: testPassword, Confirm: testPassword})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				made++
			case errors.Is(err, join.ErrPaused):
				paused++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if made != 4 || paused != 20 {
		t.Fatalf("made %d, paused %d; want 4 and 20", made, paused)
	}
}

func TestJoinApproveRacesDeclineAndExpiry(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	q := h.app.requests
	for round := range 10 {
		p := pendingAccount(t, h.store, fmt.Sprintf("race%d", round))
		results := make(chan error, 2)
		var wg sync.WaitGroup
		wg.Go(func() { results <- q.Approve(context.Background(), p.Key(), 1) })
		wg.Go(func() {
			if round%2 == 0 {
				results <- q.Decline(context.Background(), p.Key())
				return
			}
			_, err := h.store.joinStore().Expire(context.Background(), time.Now().Add(time.Hour))
			results <- err
		})
		wg.Wait()
		close(results)
		got, err := q.Lookup(context.Background(), p.ID)
		switch {
		case errors.Is(err, join.ErrNotFound):
		case err == nil && got.State == join.Member && got.JoinedByRequest():
		default:
			t.Fatalf("round %d: %+v %v", round, got, err)
		}
		if round%2 == 0 {
			wins := 0
			for err := range results {
				if err == nil {
					wins++
				}
			}
			if wins != 1 {
				t.Fatalf("round %d: %d of approve and decline won", round, wins)
			}
		}
	}
}

func TestJoinRequestsExpireOnTheSchedule(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	openRequests(t, h)
	browserWithTicket(t, h, "late1")
	list, err := h.app.requests.List(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	h.app.joinSkew.Add(int64(join.Lifetime - time.Minute))
	h.app.expireJoinRequests(t.Context())
	if n, _ := h.app.requests.Count(t.Context()); n != 1 {
		t.Fatal("a request expired early")
	}
	h.app.joinSkew.Add(int64(2 * time.Minute))
	if w := ownerRequest(h, "GET", "/admin", nil); strings.Contains(w.Body.String(), "late1") {
		t.Fatal("the queue shows an expired request")
	}
	if _, err := h.store.joinStore().Lookup(t.Context(), list[0].ID); !errors.Is(err, join.ErrNotFound) {
		t.Fatal("loading the queue did not delete an expired request")
	}
}

func TestJoinTicketKeyIsPrivateAndStable(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	path := filepath.Join(h.store.Directory, joinTicketKey)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("ticket key %v %v", info, err)
	}
	before, _ := os.ReadFile(path)
	if _, err := NewApp(t.Context(), h.store, Config{}); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("a restart replaced the ticket key")
	}
	if err := os.WriteFile(path, []byte("damaged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewApp(t.Context(), h.store, Config{}); err == nil {
		t.Fatal("a damaged ticket key was accepted")
	}
}

func TestJoinRoutesExist(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	openRequests(t, h)
	for _, route := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/ask", 200}, {"HEAD", "/ask", 200}, {"GET", "/ask/", 200}, {"GET", "/ask/waiting", 303},
		{"POST", "/ask/withdraw", 303}, {"POST", "/ask/leave", 303}, {"GET", "/ask/withdraw", 405},
		{"PUT", "/ask", 405}, {"GET", "/ask/nothing", 404},
	} {
		r := httptest.NewRequest(route.method, route.path, nil)
		w := httptest.NewRecorder()
		h.app.ServeHTTP(w, r)
		if w.Code != route.status {
			t.Errorf("%s %s = %d, want %d", route.method, route.path, w.Code, route.status)
		}
	}
	for _, path := range []string{"/admin/ask-to-join", "/admin/requests", "/admin/requests/limits"} {
		if w := h.request(2, "POST", path, nil); w.Code != 403 {
			t.Errorf("POST %s as a member = %d, want 403", path, w.Code)
		}
		if w := h.request(1, "GET", path, nil); w.Code != 405 {
			t.Errorf("GET %s = %d, want 405", path, w.Code)
		}
		if w := h.request(0, "POST", path, nil); w.Code != 303 || w.Header().Get("Location") != "/login" {
			t.Errorf("POST %s signed out = %d", path, w.Code)
		}
	}
}

func TestReadingTokenAPIRefusesPendingAccount(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	p := pendingAccount(t, h.store, "tokenholder")
	raw, _ := token.New()
	raw = readingTokenPrefix + raw
	withoutJoinTrigger(t, h.store, "join_pending_no_reading_token", func() error {
		_, err := h.store.DB.Exec("INSERT INTO reading_tokens(user_id,digest,scopes) VALUES(?,?,'read')", p.ID, token.Hash(raw))
		return err
	})
	r := httptest.NewRequest("GET", "/api/v1/reading-shelf", nil)
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("Authorization", "Bearer "+raw)
	user, grant, err := h.app.authenticateReadingToken(r)
	if err != nil || user != 0 || !reflect.DeepEqual(grant, apiscope.Grant{}) {
		t.Fatalf("a pending account's token authenticated: %d %v %v", user, grant, err)
	}
	w := httptest.NewRecorder()
	h.app.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("a pending account's token = %d", w.Code)
	}
}
