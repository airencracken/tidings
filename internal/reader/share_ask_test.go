// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/airencracken/comfylib/join"
)

const shareAskLine = "Want to read here too?"

// askFixture is the share fixture with an owner who takes requests.
func askFixture(t *testing.T) shareFixture {
	t.Helper()
	f := newShareFixture(t)
	openRequests(t, f.h)
	return f
}

// askThrough sends the request form from a fresh browser that followed link.
func askThrough(t *testing.T, h *harness, username, link string) *httptest.ResponseRecorder {
	t.Helper()
	page := get(h, "/ask?link="+url.QueryEscape(link), nil)
	_, rest, ok := strings.Cut(page.Body.String(), `name="`+join.CSRFField+`" value="`)
	if page.Code != http.StatusOK || !ok {
		t.Fatalf("GET /ask = %d: %s", page.Code, page.Body)
	}
	csrf, _, _ := strings.Cut(rest, `"`)
	form := url.Values{join.CSRFField: {csrf}, "username": {username}, "password": {testPassword}, "confirm": {testPassword}, "message": {"hello"}, "link": {link}}
	r := httptest.NewRequest(http.MethodPost, "https://tidings.example.test/ask", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "https://tidings.example.test")
	for _, c := range page.Result().Cookies() {
		r.Header.Add("Cookie", c.Name+"="+c.Value)
	}
	w := httptest.NewRecorder()
	h.app.ServeHTTP(w, r)
	return w
}

func requestVia(t *testing.T, h *harness, username string) string {
	t.Helper()
	var via string
	if err := h.store.DB.QueryRow("SELECT join_via FROM users WHERE username=? AND join_nonce IS NOT NULL", username).Scan(&via); err != nil {
		t.Fatalf("no request from %s: %v", username, err)
	}
	return via
}

func TestSharedStoryOffersToAskOnlyWhenBothAgree(t *testing.T) {
	t.Parallel()
	f := askFixture(t)
	asking := f.makeLink(t, 2, url.Values{"join": {"ask"}, "include": {fmt.Sprint("h:", f.highlight)}})
	plain := f.makeLink(t, 2, url.Values{"include": {fmt.Sprint("h:", f.highlight)}})
	body := visit(f.h, http.MethodGet, asking).Body.String()
	if !strings.Contains(body, shareAskLine+` <a href="/ask?link=`+asking+`">Ask to join</a>`) || !strings.Contains(body, shareQuote) {
		t.Fatalf("the shared page lacks the line or the highlight:\n%s", body)
	}
	if body := visit(f.h, http.MethodGet, plain).Body.String(); strings.Contains(body, shareAskLine) || strings.Contains(body, "/ask") {
		t.Fatal("a link whose maker did not choose it offers to ask")
	}
	if err := f.h.store.SetAskToJoin(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	if body := visit(f.h, http.MethodGet, asking).Body.String(); strings.Contains(body, shareAskLine) || strings.Contains(body, "/ask") {
		t.Fatal("the page offers to ask while the owner takes no requests")
	}
}

func TestShareFormOffersTheChoiceWhileRequestsAreOn(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	path := fmt.Sprintf("/story/%d", f.story)
	const box = `name="join" value="ask"`
	if strings.Contains(f.h.request(2, "GET", path, nil).Body.String(), box) {
		t.Fatal("the choice shows while requests are off")
	}
	openRequests(t, f.h)
	page := f.h.request(2, "GET", path, nil).Body.String()
	if !strings.Contains(page, box) || strings.Contains(page, box+" checked") {
		t.Fatal("the choice must show, unticked, while requests are on")
	}
	w := f.h.request(2, "POST", path+"/share-link", url.Values{"join": {"ask"}, "note": {strings.Repeat("x", 501)}})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), box+" checked") {
		t.Fatalf("a refused form = %d and must keep the choice", w.Code)
	}
}

func TestARequestFromAShareLinkNamesItToTheOwner(t *testing.T) {
	t.Parallel()
	f := askFixture(t)
	tok := f.makeLink(t, 2, url.Values{"join": {"ask"}})
	form := get(f.h, "/ask?link="+tok, nil).Body.String()
	const from = "alice’s link to “" + shareStoryTitle + "”"
	if !strings.Contains(form, from) {
		t.Fatalf("the form does not say where the visitor came from:\n%s", form)
	}
	if w := askThrough(t, f.h, "newcomer", tok); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ask/waiting" {
		t.Fatalf("POST /ask = %d: %s", w.Code, w.Body)
	}
	prefix, ok := join.ParseLinkVia(requestVia(t, f.h, "newcomer"))
	if !ok || prefix != strings.Split(tok, "_")[1] {
		t.Fatalf("the request names link %q", prefix)
	}
	if w := askThrough(t, f.h, "stranger", ""); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	admin := ownerRequest(f.h, "GET", "/admin", nil).Body.String()
	if !strings.Contains(admin, from) || !strings.Contains(admin, "Ask to join page") {
		t.Fatal("the owners' queue does not say where each request came from")
	}
	// The story or its link can go before an owner answers.
	if _, err := f.h.store.DB.Exec("DELETE FROM share_links WHERE prefix=?", prefix); err != nil {
		t.Fatal(err)
	}
	// The next link may get the deleted one's row id, never its name.
	f.makeLink(t, 2, url.Values{"join": {"ask"}})
	admin = ownerRequest(f.h, "GET", "/admin", nil).Body.String()
	if !strings.Contains(admin, "newcomer") || !strings.Contains(admin, "Share link") || strings.Contains(admin, from) {
		t.Fatal("a request whose link is gone must still be answerable")
	}
}

// Nothing but a working link whose maker chose it counts, and the request
// page never shows a visitor what a dead link led to.
func TestOnlyAWorkingAskingLinkCounts(t *testing.T) {
	t.Parallel()
	f := askFixture(t)
	asking := f.makeLink(t, 2, url.Values{"join": {"ask"}})
	plain := f.makeLink(t, 2, nil)
	revoked := f.makeLink(t, 2, url.Values{"join": {"ask"}})
	if _, err := f.h.store.DB.Exec("UPDATE share_links SET revoked_at=created_at WHERE prefix=?", strings.Split(revoked, "_")[1]); err != nil {
		t.Fatal(err)
	}
	for name, link := range map[string]string{"plain": plain, "revoked": revoked, "garbled": asking[:len(asking)-1] + "!", "an id": "link-1",
		"markup": `"><script>alert(1)</script>`, "sql": "' OR 1=1 --", "bidi": "tdl_\u202e", "long": strings.Repeat("a", 5000)} {
		w := get(f.h, "/ask?link="+url.QueryEscape(link), nil)
		if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, "You came from") || strings.Contains(body, shareStoryTitle) || strings.Contains(body, "<script>alert") || strings.Contains(body, `name="link"`) {
			t.Errorf("%s: GET /ask = %d and shows the link", name, w.Code)
		}
	}
	for i, link := range []string{plain, revoked, "link-1"} {
		name := fmt.Sprintf("asker%d", i)
		if w := askThrough(t, f.h, name, link); w.Code != http.StatusSeeOther {
			t.Fatalf("POST = %d", w.Code)
		}
		if via := requestVia(t, f.h, name); via != "form" {
			t.Errorf("%s is recorded as %q", name, via)
		}
	}
	// An asking link opens no door by itself.
	if _, err := f.h.store.DB.Exec("UPDATE instance_options SET ask_to_join=0"); err != nil {
		t.Fatal(err)
	}
	if w := get(f.h, "/ask?link="+asking, nil); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), shareStoryTitle) {
		t.Fatalf("GET /ask while requests are off = %d", w.Code)
	}
}

func TestExportCountsOnlyHighlights(t *testing.T) {
	t.Parallel()
	f := askFixture(t)
	f.makeLink(t, 2, url.Values{"include": {fmt.Sprint("h:", f.highlight)}, "join": {"ask"}})
	data, err := f.h.store.Export(t.Context(), User{ID: 2, Username: "alice"})
	if err != nil || len(data.ShareLinks) != 1 || data.ShareLinks[0].Highlights != 1 {
		t.Fatalf("export = %+v, %v", data.ShareLinks, err)
	}
}

// placesFixture is the share fixture with the host (1), an owner, following
// the story's source so the host can share it.
func placesFixture(t *testing.T) shareFixture {
	t.Helper()
	f := newShareFixture(t)
	if _, err := f.h.store.DB.Exec("INSERT OR IGNORE INTO subscriptions(user_id,feed_id) VALUES(1,?)", f.feed); err != nil {
		t.Fatal(err)
	}
	if err := f.h.store.SetLinkPlaces(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f shareFixture) joinBy(username, code string) *httptest.ResponseRecorder {
	return f.h.request(0, "POST", "/join", url.Values{"code": {code}, "username": {username}, "password": {testPassword}})
}

func inviteCount(t *testing.T, s *Store, where string) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow("SELECT count(*) FROM invites WHERE " + where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAShareLinkLetsTheFirstPeopleJoin(t *testing.T) {
	t.Parallel()
	f := placesFixture(t)
	tok := f.makeLink(t, 1, url.Values{"join": {"invite"}, "places": {"2"}})
	page := func() string { return visit(f.h, http.MethodGet, tok).Body.String() }
	if !strings.Contains(page(), shareAskLine+` <a href="/join?code=`+tok+`">Join</a>`) {
		t.Fatalf("the shared page does not offer to join:\n%s", page())
	}
	if body := f.h.request(0, "GET", "/join?code="+tok, nil).Body.String(); !strings.Contains(body, `name="code" value="`+tok+`"`) {
		t.Fatal("the join form does not carry the link")
	}
	if list := ownerRequest(f.h, "GET", "/account/invitations", nil).Body.String(); strings.Count(list, "From your share link to") != 2 || !strings.Contains(list, shareStoryTitle) {
		t.Fatal("the places are not listed under Invitations")
	}
	// A taken name or a short password costs no place.
	if w := f.joinBy("alice", tok); w.Code != http.StatusBadRequest {
		t.Fatalf("a taken username = %d", w.Code)
	}
	if w := f.h.request(0, "POST", "/join", url.Values{"code": {tok}, "username": {"short"}, "password": {"short"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("a short password = %d", w.Code)
	}
	for _, name := range []string{"first", "second"} {
		if w := f.joinBy(name, tok); w.Code != http.StatusSeeOther {
			t.Fatalf("%s: POST /join = %d: %s", name, w.Code, w.Body)
		}
	}
	if w := f.joinBy("third", tok); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), ErrInvitation.Error()) {
		t.Fatalf("a third person = %d", w.Code)
	}
	if body := page(); strings.Contains(body, shareAskLine) || !strings.Contains(body, shareStoryTitle) {
		t.Fatal("a full link must show the story and offer no place")
	}
	var members, owners int
	if err := f.h.store.DB.QueryRow("SELECT count(*),sum(owner) FROM users WHERE username IN ('first','second','third') AND join_nonce IS NULL").Scan(&members, &owners); err != nil || members != 2 || owners != 0 {
		t.Fatalf("%d members, %d owners, %v", members, owners, err)
	}
}

func TestOnlyAnOwnerCanOfferPlaces(t *testing.T) {
	t.Parallel()
	f := placesFixture(t)
	openRequests(t, f.h)
	path := fmt.Sprintf("/story/%d", f.story)
	const box = `name="join" value="invite"`
	if strings.Contains(f.h.request(2, "GET", path, nil).Body.String(), box) || !strings.Contains(f.h.request(1, "GET", path, nil).Body.String(), box) {
		t.Fatal("only an owner may see the choice")
	}
	before := shareLinkCount(t, f.h.store, "1=1")
	w := f.h.request(2, "POST", path+"/share-link", url.Values{"join": {"invite"}, "places": {"3"}})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Only an owner can let people join by link.") {
		t.Fatalf("a member offered places: %d", w.Code)
	}
	for name, form := range map[string]url.Values{"none": {"join": {"invite"}, "places": {"0"}}, "too many": {"join": {"invite"}, "places": {"26"}}, "smuggled": {"include": {"invite:5"}}, "twice": {"join": {"invite", "ask"}}} {
		if w := f.h.request(1, "POST", path+"/share-link", form); w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d", name, w.Code)
		}
	}
	if shareLinkCount(t, f.h.store, "1=1") != before || inviteCount(t, f.h.store, "share_link_id IS NOT NULL") != 0 {
		t.Fatal("a refused form left a link or a place behind")
	}
}

func TestPlacesEndWithTheirLink(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]string{
		"revoked":   "UPDATE share_links SET revoked_at=created_at",
		"suspended": "INSERT INTO users(username,password,owner) VALUES('other','x',1); UPDATE users SET suspended=1 WHERE id=1",
		"demoted":   "UPDATE users SET owner=0 WHERE id=1",
		"expired":   "UPDATE share_links SET created_at=1,expires_at=2; UPDATE invites SET expires=2",
		"deleted":   "DELETE FROM share_links",
		"off":       "UPDATE instance_options SET outside_sharing=0",
		"switch":    "UPDATE instance_options SET link_places=0",
		"place":     "UPDATE invites SET revoked=1",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := placesFixture(t)
			tok := f.makeLink(t, 1, url.Values{"join": {"invite"}})
			if _, err := f.h.store.DB.Exec(end); err != nil {
				t.Fatal(err)
			}
			if w := f.joinBy("late", tok); w.Code != http.StatusBadRequest {
				t.Errorf("joining = %d", w.Code)
			}
			if strings.Contains(visit(f.h, http.MethodGet, tok).Body.String(), shareAskLine) {
				t.Error("the page still offers a place")
			}
			if open := inviteCount(t, f.h.store, "used=0 AND revoked=0 AND expires>unixepoch()"); open != 0 && name != "off" && name != "demoted" && name != "switch" {
				t.Errorf("%d places are still open", open)
			}
		})
	}
}

// Links that only show a story, or only let people ask, are not invitations.
func TestOtherLinksAdmitNobody(t *testing.T) {
	t.Parallel()
	f := placesFixture(t)
	openRequests(t, f.h)
	plain, asking := f.makeLink(t, 1, nil), f.makeLink(t, 1, url.Values{"join": {"ask"}})
	for _, code := range []string{plain, asking, asking[:20], "tdl_", "", "' OR 1=1 --"} {
		if w := f.joinBy("sneaky", code); w.Code != http.StatusBadRequest {
			t.Errorf("code %q = %d", code, w.Code)
		}
	}
	if code, err := f.h.store.Invite(t.Context()); err != nil {
		t.Fatal(err)
	} else if w := f.joinBy("invited", code); w.Code != http.StatusSeeOther {
		t.Fatalf("an ordinary invitation = %d", w.Code)
	}
}

func TestPlacesHoldUnderARace(t *testing.T) {
	t.Parallel()
	f := placesFixture(t)
	tok := f.makeLink(t, 1, url.Values{"join": {"invite"}, "places": {"3"}})
	link, err := f.h.app.links.Resolve(t.Context(), tok)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for i := range 12 {
		wg.Go(func() {
			if f.h.store.joinByLink(context.WithoutCancel(t.Context()), link.ID, fmt.Sprintf("racer%d", i), testPassword) == nil {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if admitted.Load() != 3 || inviteCount(t, f.h.store, "used=1") != 3 {
		t.Fatalf("%d people got in on 3 places", admitted.Load())
	}
}

func TestLinkPlacesSwitch(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	if _, err := f.h.store.DB.Exec("INSERT OR IGNORE INTO subscriptions(user_id,feed_id) VALUES(1,?)", f.feed); err != nil {
		t.Fatal(err)
	}
	const route, box = "/admin/share-links/joining", `name="join" value="invite"`
	story := fmt.Sprintf("/story/%d", f.story)
	offer := func() *httptest.ResponseRecorder {
		return f.h.request(1, "POST", story+"/share-link", url.Values{"join": {"invite"}})
	}
	// Off on a new site: not offered, and refused if asked for anyway.
	if on, err := f.h.store.LinkPlacesEnabled(t.Context()); on || err != nil {
		t.Fatalf("a new site starts with the switch %v, %v", on, err)
	}
	if strings.Contains(f.h.request(1, "GET", story, nil).Body.String(), box) {
		t.Fatal("the choice shows while it is off")
	}
	if w := offer(); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "turned off in the admin settings") || inviteCount(t, f.h.store, "share_link_id IS NOT NULL") != 0 {
		t.Fatalf("offered places while off: %d", w.Code)
	}
	if w := f.h.request(2, "POST", route, url.Values{"enabled": {"1"}}); w.Code != http.StatusForbidden {
		t.Fatalf("a member turned it on: %d", w.Code)
	}
	if err := f.h.store.SetLinkPlaces(t.Context(), 2, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a member changed it in the store: %v", err)
	}
	for _, bad := range []url.Values{{"enabled": {"true"}}, {"enabled": {"1", "1"}}} {
		if w := f.h.request(1, "POST", route, bad); w.Code != http.StatusBadRequest {
			t.Fatalf("the switch accepted %v: %d", bad, w.Code)
		}
	}
	flip := func(form url.Values) {
		t.Helper()
		if w := f.h.request(1, "POST", route, form); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin?notice=link-places#share-links" {
			t.Fatalf("saving the switch = %d %q", w.Code, w.Header().Get("Location"))
		}
	}
	flip(url.Values{"enabled": {"1"}})
	if on, err := f.h.store.OutsideSharingEnabled(t.Context()); !on || err != nil {
		t.Fatal("the sharing switch changed too")
	}
	tok := f.makeLink(t, 1, url.Values{"join": {"invite"}})
	// Off again: the story stays, the place waits, and it still can be revoked.
	flip(nil)
	if body := visit(f.h, http.MethodGet, tok).Body.String(); !strings.Contains(body, shareStoryTitle) || strings.Contains(body, shareAskLine) {
		t.Fatal("the link must show the story and offer no place")
	}
	if w := f.joinBy("early", tok); w.Code != http.StatusBadRequest {
		t.Fatalf("joined while off: %d", w.Code)
	}
	if list := ownerRequest(f.h, "GET", "/account/invitations", nil).Body.String(); !strings.Contains(list, ">Paused<") || !strings.Contains(list, "Revoke invitation") {
		t.Fatal("the place is not listed as paused")
	}
	flip(url.Values{"enabled": {"1"}})
	if w := f.joinBy("later", tok); w.Code != http.StatusSeeOther {
		t.Fatalf("joining after it came back = %d", w.Code)
	}
}

// An upgrade keeps the invitations a site has and leaves joining by link off.
func TestShareLinkPlacesMigration(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	want := schemaDump(t, s.DB)
	code, err := s.Invite(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DROP TRIGGER share_link_places_end; DROP INDEX invites_share_link; ALTER TABLE invites DROP COLUMN share_link_id;
 ALTER TABLE instance_options DROP COLUMN link_places; PRAGMA user_version=40`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	if got := schemaDump(t, upgraded.DB); !slices.Equal(got, want) {
		t.Errorf("upgraded schema differs:\n got %q\nwant %q", got, want)
	}
	if on, err := upgraded.LinkPlacesEnabled(t.Context()); on || err != nil {
		t.Errorf("after the upgrade the switch is %v, %v", on, err)
	}
	if err := upgraded.Join(t.Context(), code, "invited", testPassword); err != nil {
		t.Errorf("an invitation from before the upgrade: %v", err)
	}
}
