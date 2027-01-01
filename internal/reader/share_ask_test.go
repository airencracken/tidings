// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
	asking := f.makeLink(t, 2, url.Values{"include": {"ask", fmt.Sprint("h:", f.highlight)}})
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
	const box = `name="include" value="ask"`
	if strings.Contains(f.h.request(2, "GET", path, nil).Body.String(), box) {
		t.Fatal("the choice shows while requests are off")
	}
	openRequests(t, f.h)
	page := f.h.request(2, "GET", path, nil).Body.String()
	if !strings.Contains(page, box) || strings.Contains(page, box+" checked") {
		t.Fatal("the choice must show, unticked, while requests are on")
	}
	w := f.h.request(2, "POST", path+"/share-link", url.Values{"include": {"ask"}, "note": {strings.Repeat("x", 501)}})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), box+" checked") {
		t.Fatalf("a refused form = %d and must keep the choice", w.Code)
	}
}

func TestARequestFromAShareLinkNamesItToTheOwner(t *testing.T) {
	t.Parallel()
	f := askFixture(t)
	tok := f.makeLink(t, 2, url.Values{"include": {"ask"}})
	form := get(f.h, "/ask?link="+tok, nil).Body.String()
	const from = "alice’s link to “" + shareStoryTitle + "”"
	if !strings.Contains(form, from) {
		t.Fatalf("the form does not say where the visitor came from:\n%s", form)
	}
	if w := askThrough(t, f.h, "newcomer", tok); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ask/waiting" {
		t.Fatalf("POST /ask = %d: %s", w.Code, w.Body)
	}
	id, ok := join.ParseLinkVia(requestVia(t, f.h, "newcomer"))
	if !ok || shareLinkCount(t, f.h.store, "id=? AND user_id=2", id) != 1 {
		t.Fatalf("the request names link %d", id)
	}
	if w := askThrough(t, f.h, "stranger", ""); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	admin := ownerRequest(f.h, "GET", "/admin", nil).Body.String()
	if !strings.Contains(admin, from) || !strings.Contains(admin, "Ask to join page") {
		t.Fatal("the owners' queue does not say where each request came from")
	}
	// The story or its link can go before an owner answers.
	if _, err := f.h.store.DB.Exec("DELETE FROM share_links WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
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
	asking := f.makeLink(t, 2, url.Values{"include": {"ask"}})
	plain := f.makeLink(t, 2, nil)
	revoked := f.makeLink(t, 2, url.Values{"include": {"ask"}})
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
	f.makeLink(t, 2, url.Values{"include": {fmt.Sprint("h:", f.highlight), "ask"}})
	data, err := f.h.store.Export(t.Context(), User{ID: 2, Username: "alice"})
	if err != nil || len(data.ShareLinks) != 1 || data.ShareLinks[0].Highlights != 1 {
		t.Fatalf("export = %+v, %v", data.ShareLinks, err)
	}
}
