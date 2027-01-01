// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/quick"
	"time"

	"github.com/airencracken/comfylib/ratelimit"
	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/sharelink/sharelinktest"
	"github.com/airencracken/comfylib/token"
)

// shareFixture is alice (2) with a story she can read, a highlight on it,
// a second story, a private group and tag, and bob (3) who follows nothing.
type shareFixture struct {
	h              *harness
	story, other   int64
	feed           int64
	highlight      int64
	otherHighlight int64
}

const (
	shareStoryTitle   = "A story worth passing along"
	shareOtherTitle   = "A different private story"
	shareGroupName    = "Quietly private group"
	shareTag          = "privatetagzz"
	shareSummary      = "The feed's own summary of the story."
	shareQuote        = "the river came back in a week"
	shareOtherQuote   = "a quote on a different story"
	shareBobQuote     = "bob highlighted this privately"
	shareArticleTitle = "Deep dive heading from the article"
)

func newShareFixture(t *testing.T) shareFixture {
	t.Helper()
	h, story, other := sharingFixture(t)
	f := shareFixture{h: h, story: story, other: other}
	s := h.store
	if err := s.DB.QueryRow("SELECT feed_id FROM entries WHERE id=?", story).Scan(&f.feed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("UPDATE entries SET body=?,body_html='<p>Feed only markup</p>' WHERE id=?", shareSummary, story); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateGroup(t.Context(), User{ID: 2}, shareGroupName, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO subscription_tags(user_id,feed_id,tag) VALUES(2,?,?)", f.feed, shareTag); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	insert := func(user, entry int64, quote string) int64 {
		res, err := s.DB.Exec("INSERT INTO highlights(user_id,entry_id,quote,created,updated) VALUES(?,?,?,?,?)", user, entry, quote, now, now)
		if err != nil {
			t.Fatal(err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	f.highlight = insert(2, story, shareQuote)
	f.otherHighlight = insert(2, other, shareOtherQuote)
	insert(3, story, shareBobQuote)
	return f
}

// cacheArticle gives alice a full-story copy of the story.
func (f shareFixture) cacheArticle(t *testing.T) {
	t.Helper()
	rich := `<h2>` + shareArticleTitle + `</h2><p>Paragraph with <a href="https://example.org/ref">a reference</a>.</p>` +
		`<img src="https://images.example.org/photo.jpg" alt="Photo"><script>alert("article script")</script><p onclick="x()">Clickable</p>`
	if _, err := f.h.store.DB.Exec("INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) VALUES(2,?,?,?,?)",
		f.story, "Deep dive heading from the article. Paragraph with a reference.", rich, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
}

var shareTokenRE = regexp.MustCompile(`https://tidings\.example\.test/share/(tdl_[0-9a-z]{12}_[0-9a-z]{32})"`)

// makeLink creates a link through the router and returns its token.
func (f shareFixture) makeLink(t *testing.T, member int64, form url.Values) string {
	t.Helper()
	w := f.h.request(member, http.MethodPost, fmt.Sprintf("/story/%d/share-link", f.story), form)
	match := shareTokenRE.FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusOK || match == nil {
		t.Fatalf("create = %d without a link: %s", w.Code, w.Body.String())
	}
	return match[1]
}

// storeLink mints a link straight into the store with the given times.
func storeLink(t *testing.T, s *Store, member, entry int64, created, expires time.Time) (sharelink.Link, string) {
	t.Helper()
	minted := shareLinkScheme.New()
	link, err := s.shareLinks().Create(t.Context(), sharelink.Link{Item: storyItem(entry), Member: member, Key: minted.Key,
		Created: created.UTC().Truncate(time.Second), Expires: expires.UTC().Truncate(time.Second)}, sharelink.Limits{PerItem: 1000, PerMember: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return link, minted.Full
}

func visit(h *harness, method, tok string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://tidings.example.test/share/"+url.PathEscape(tok), nil)
	r.RemoteAddr = "203.0.113.9:4000"
	w := httptest.NewRecorder()
	h.app.ServeHTTP(w, r)
	return w
}

func TestShareLinkStoreContract(t *testing.T) {
	t.Parallel()
	sharelinktest.CheckStore(t, sharelinktest.StoreSetup{
		Open: func(t *testing.T) sharelink.Store {
			s := testStore(t)
			if _, err := s.DB.Exec("INSERT INTO feeds(id,url,title) VALUES(1,'https://example.org/contract','Contract')"); err != nil {
				t.Fatal(err)
			}
			for id := 1; id <= 3; id++ {
				if _, err := s.DB.Exec("INSERT INTO entries(id,feed_id,key,title,url,body,published) VALUES(?,1,?,?,?,'',1)",
					id, fmt.Sprint(id), fmt.Sprint("Story ", id), fmt.Sprint("https://example.org/contract/", id)); err != nil {
					t.Fatal(err)
				}
			}
			return s.shareLinks()
		},
		Items:   [3]sharelink.Item{storyItem(1), storyItem(2), storyItem(3)},
		Include: []string{"h:12", "h:3"},
	})
}

func TestShareLinkPublicContract(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	h, s := f.h, f.h.store
	if _, err := s.DB.Exec("INSERT INTO users(id,username,password) VALUES(4,'quillon','x'),(5,'marrowvane','x')"); err != nil {
		t.Fatal(err)
	}
	// Members 4 and 5 follow the story's source so they can share it.
	for _, id := range []int64{4, 5} {
		if _, err := s.DB.Exec("INSERT INTO subscriptions(user_id,feed_id) VALUES(?,?)", id, f.feed); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	working := func(member int64) string {
		_, tok := storeLink(t, s, member, f.story, now, now.Add(24*time.Hour))
		return tok
	}
	sharelinktest.CheckPublic(t, sharelinktest.PublicSetup{
		Handler: h.app,
		Path:    func(tok string) string { return "/share/" + tok },
		Scheme:  shareLinkScheme,
		Working: func(t *testing.T) string {
			return f.makeLink(t, 2, url.Values{"include": {fmt.Sprint("h:", f.highlight)}, "note": {"Worth it"}})
		},
		Failures: []sharelinktest.Failure{
			{Name: "expired by one second", Arrange: func(t *testing.T) string {
				_, tok := storeLink(t, s, 2, f.story, now.Add(-24*time.Hour), now.Add(-time.Second))
				return tok
			}},
			{Name: "revoked", Arrange: func(t *testing.T) string {
				link, tok := storeLink(t, s, 2, f.story, now, now.Add(time.Hour))
				if err := h.app.links.Revoke(t.Context(), sharelink.Actor{Member: 2}, link.ID); err != nil {
					t.Fatal(err)
				}
				return tok
			}},
			{Name: "story purged", Arrange: func(t *testing.T) string {
				res, err := s.DB.Exec("INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(?,'purged','Purged story','https://example.org/purged','',1)", f.feed)
				if err != nil {
					t.Fatal(err)
				}
				id, _ := res.LastInsertId()
				_, tok := storeLink(t, s, 2, id, now, now.Add(time.Hour))
				if _, err := s.DB.Exec("DELETE FROM entries WHERE id=?", id); err != nil {
					t.Fatal(err)
				}
				return tok
			}},
			{Name: "sharer can no longer open the story", Arrange: func(t *testing.T) string {
				tok := working(5)
				if _, err := s.DB.Exec("DELETE FROM subscriptions WHERE user_id=5"); err != nil {
					t.Fatal(err)
				}
				return tok
			}},
			{Name: "sharer suspended", Arrange: func(t *testing.T) string {
				tok := working(4)
				if _, err := s.DB.Exec("UPDATE users SET suspended=1 WHERE id=4"); err != nil {
					t.Fatal(err)
				}
				return tok
			}},
			{Name: "a reading token", Arrange: func(t *testing.T) string { return "tds_" + strings.Repeat("ab", 32) }},
			{Name: "sharing off", Arrange: func(t *testing.T) string {
				tok := working(2)
				if err := s.SetOutsideSharing(t.Context(), 1, false); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := s.SetOutsideSharing(context.Background(), 1, true); err != nil {
						t.Error(err)
					}
				})
				return tok
			}},
		},
		Forbidden: []string{"bob", shareGroupName, shareTag, shareOtherTitle, shareBobQuote, shareOtherQuote, "Feed only markup", "unread"},
	})
}

func TestShareLinkVisitorSeesFullStoryWhenCached(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	f.cacheArticle(t)
	tok := f.makeLink(t, 2, url.Values{"include": {fmt.Sprint("h:", f.highlight)}, "note": {"Read this\u202e one\x07 please"}, "lifetime": {"30"}})
	w := visit(f.h, http.MethodGet, tok)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	for _, want := range []string{shareStoryTitle, shareArticleTitle, "comfy-share-full", shareQuote, "Read this one please", "Shared by <bdi>alice</bdi>",
		"alice-household-reads", `href="https://example.org/story/passed"`, "Read the original article", `href="https://example.org/ref"`, "This link works until"} {
		if !strings.Contains(body, want) {
			t.Errorf("full story page lacks %q", want)
		}
	}
	for _, unwanted := range []string{"<script", "article script", "<img", `src="https://images.example.org`, "onclick", "\u202e", "\x07", shareSummary, "Feed only markup", "Set-Cookie"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("full story page contains %q", unwanted)
		}
	}
	// With images off, the story's picture is a link the page never loads.
	if !strings.Contains(body, `href="https://images.example.org/photo.jpg"`) || !strings.Contains(body, "Image") {
		t.Error("the story's picture left no link")
	}
	if w.Header().Get("Set-Cookie") != "" {
		t.Error("the public page set a cookie")
	}
	if policy := w.Header().Get("Content-Security-Policy"); !strings.Contains(policy, "img-src 'self'") || strings.Contains(policy, "images.example.org") {
		t.Errorf("policy %q", policy)
	}
}

func TestShareLinkVisitorSeesPreviewWithoutCachedArticle(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	if _, err := f.h.store.DB.Exec("UPDATE entries SET body=? WHERE id=?", "Summary with <b>bold</b> and <script>alert(1)</script>\nSecond paragraph.", f.story); err != nil {
		t.Fatal(err)
	}
	tok := f.makeLink(t, 2, nil)
	w := visit(f.h, http.MethodGet, tok)
	body := w.Body.String()
	for _, want := range []string{shareStoryTitle, "Summary with &lt;b&gt;bold&lt;/b&gt; and &lt;script&gt;", "Second paragraph.", "comfy-share-summary",
		`href="https://example.org/story/passed"`, "Shared by <bdi>alice</bdi>"} {
		if !strings.Contains(body, want) {
			t.Errorf("preview lacks %q", want)
		}
	}
	for _, unwanted := range []string{"<script", "<b>", "comfy-share-full", "Feed only markup", "Highlights", shareQuote} {
		if strings.Contains(body, unwanted) {
			t.Errorf("preview contains %q", unwanted)
		}
	}
	for name, address := range map[string]string{"javascript": "javascript:alert(1)", "private network": "http://192.168.1.10/story", "loopback": "http://127.0.0.1/x", "credentials": "https://user:pw@example.org/"} {
		if _, err := f.h.store.DB.Exec("UPDATE entries SET url=? WHERE id=?", address, f.story); err != nil {
			t.Fatal(err)
		}
		w := visit(f.h, http.MethodGet, tok)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Read the original article") || strings.Contains(w.Body.String(), "192.168") {
			t.Errorf("%s story address: %d, link shown", name, w.Code)
		}
	}
}

func TestShareLinkCreateRejectsAdversarialInput(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	path := fmt.Sprintf("/story/%d/share-link", f.story)
	var bobHighlight int64
	if err := f.h.store.DB.QueryRow("SELECT id FROM highlights WHERE user_id=3").Scan(&bobHighlight); err != nil {
		t.Fatal(err)
	}
	for name, form := range map[string]url.Values{
		"another member's highlight":   {"include": {fmt.Sprint("h:", bobHighlight)}},
		"a highlight on another story": {"include": {fmt.Sprint("h:", f.otherHighlight)}},
		"non-canonical highlight":      {"include": {fmt.Sprintf("h:0%d", f.highlight)}},
		"not a highlight":              {"include": {"download"}},
		"repeated include":             {"include": {fmt.Sprint("h:", f.highlight), fmt.Sprint("h:", f.highlight)}},
		"too many includes":            {"include": strings.Fields(strings.Repeat("h:1 ", sharelink.MaxInclude+1))},
		"lifetime between choices":     {"lifetime": {"8"}},
		"lifetime forever":             {"lifetime": {"0"}},
		"negative lifetime":            {"lifetime": {"-7"}},
		"oversized note":               {"note": {strings.Repeat("x", sharelink.MaxNote+1)}},
		"invalid UTF-8 note":           {"note": {"\xff\xfe"}},
		"two notes":                    {"note": {"a", "b"}},
		"two lifetimes":                {"lifetime": {"1", "7"}},
	} {
		w := f.h.request(2, http.MethodPost, path, form)
		if w.Code != http.StatusBadRequest || shareTokenRE.MatchString(w.Body.String()) {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if n := shareLinkCount(t, f.h.store, "1=1"); n != 0 {
		t.Fatalf("rejected forms made %d links", n)
	}
	// Bob cannot open alice's story, so he cannot share it either.
	if w := f.h.request(3, http.MethodPost, path, nil); w.Code != http.StatusNotFound {
		t.Fatalf("a story the member cannot open: %d", w.Code)
	}
	for _, p := range []string{path, "/share-links/1/revoke", "/admin/share-links"} {
		if w := f.h.request(1, http.MethodPost, p, url.Values{"csrf": {"forged"}}); w.Code != http.StatusForbidden {
			t.Errorf("%s without CSRF: %d", p, w.Code)
		}
	}
	if w := f.h.request(2, http.MethodPost, "/story/999999/share-link", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown story: %d", w.Code)
	}
}

func shareLinkCount(t *testing.T, s *Store, where string, args ...any) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow("SELECT count(*) FROM share_links WHERE "+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestShareLinkNeedsPublicAddress(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	f.h.app.config.BaseURL = ""
	w := f.h.request(2, http.MethodPost, fmt.Sprintf("/story/%d/share-link", f.story), nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "TIDINGS_BASE_URL") || shareLinkCount(t, f.h.store, "1=1") != 0 {
		t.Fatalf("without a public address: %d", w.Code)
	}
}

func TestShareLinkTokensAreNotReadingTokens(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	tok := f.makeLink(t, 2, nil)
	if readingTokenShape(tok) {
		t.Fatal("a share link token has the shape of a reading token")
	}
	if w := shelfRequest(f.h, http.MethodGet, "https://read.example"+shelfAPI, tok, "192.0.2.1:1234"); w.Code != http.StatusUnauthorized {
		t.Fatalf("a share link token used as a reading token: %d", w.Code)
	}
	if _, err := shareLinkScheme.Parse("tds_" + strings.Repeat("ab", 32)); err == nil {
		t.Fatal("a reading token parsed as a share link")
	}
	var stored int
	if err := f.h.store.DB.QueryRow("SELECT count(*) FROM share_links WHERE digest=? AND prefix=?", token.Hash(tok), tok[4:16]).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("the link is not stored by digest: %d %v", stored, err)
	}
	var dump string
	if err := f.h.store.DB.QueryRow("SELECT group_concat(prefix||digest||note||include,'') FROM share_links").Scan(&dump); err != nil || strings.Contains(dump, tok) || strings.Contains(dump, tok[17:]) {
		t.Fatal("the token's secret is stored")
	}
}

func TestShareLinkRevokeAndLists(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	h := f.h
	tok := f.makeLink(t, 2, url.Values{"note": {"for my sister"}})
	var id int64
	if err := h.store.DB.QueryRow("SELECT id FROM share_links").Scan(&id); err != nil {
		t.Fatal(err)
	}
	story := h.request(2, http.MethodGet, fmt.Sprintf("/story/%d", f.story), nil).Body.String()
	if !strings.Contains(story, "Share by link") || !strings.Contains(story, "Your links to this story") || !strings.Contains(story, fmt.Sprintf("/share-links/%d/revoke", id)) {
		t.Fatal("the story page does not list the member's link")
	}
	if strings.Contains(story, tok) {
		t.Fatal("the story page repeats the token after creation")
	}
	mine := h.request(2, http.MethodGet, "/shared/links", nil)
	if mine.Code != http.StatusOK || !strings.Contains(mine.Body.String(), shareStoryTitle) || !strings.Contains(mine.Body.String(), "for my sister") {
		t.Fatalf("own list: %d", mine.Code)
	}
	if other := h.request(3, http.MethodGet, "/shared/links", nil).Body.String(); strings.Contains(other, shareStoryTitle) {
		t.Fatal("another member sees alice's links")
	}
	if !strings.Contains(h.request(2, http.MethodGet, "/shared/sent", nil).Body.String(), `href="/shared/links"`) {
		t.Fatal("Stories you sent does not link to share links")
	}
	// Another member's link id is not theirs to revoke.
	if w := h.request(3, http.MethodPost, fmt.Sprintf("/share-links/%d/revoke", id), nil); w.Code != http.StatusNotFound {
		t.Fatalf("bob revoked alice's link: %d", w.Code)
	}
	if w := h.request(2, http.MethodPost, "/share-links/99999/revoke", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown link: %d", w.Code)
	}
	if visit(h, http.MethodGet, tok).Code != http.StatusOK {
		t.Fatal("a failed revoke stopped the link")
	}
	// The owner sees and can revoke every member's working links.
	admin := h.request(1, http.MethodGet, "/admin", nil).Body.String()
	if !strings.Contains(admin, "Sharing by link") || !strings.Contains(admin, shareStoryTitle) || !strings.Contains(admin, "made by <bdi>alice</bdi>") {
		t.Fatal("the owner does not see alice's link")
	}
	w := h.request(2, http.MethodPost, fmt.Sprintf("/share-links/%d/revoke?return=story", id), nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != fmt.Sprintf("/story/%d?notice=link-revoked#share-by-link", f.story) {
		t.Fatalf("revoke: %d %s", w.Code, w.Header().Get("Location"))
	}
	if visit(h, http.MethodGet, tok).Code != http.StatusNotFound {
		t.Fatal("a revoked link still works")
	}
	if !strings.Contains(h.request(2, http.MethodGet, "/shared/links", nil).Body.String(), "Revoked") {
		t.Fatal("a revoked link left the member's list")
	}
	second := f.makeLink(t, 2, nil)
	var secondID int64
	if err := h.store.DB.QueryRow("SELECT id FROM share_links WHERE digest=?", token.Hash(second)).Scan(&secondID); err != nil {
		t.Fatal(err)
	}
	if w := h.request(1, http.MethodPost, fmt.Sprintf("/share-links/%d/revoke?return=admin", secondID), nil); w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/admin") {
		t.Fatalf("owner revoke: %d", w.Code)
	}
	if visit(h, http.MethodGet, second).Code != http.StatusNotFound {
		t.Fatal("the owner's revoke did not stop the link")
	}
	// A member's "return=admin" goes to their own list instead.
	third := f.makeLink(t, 2, nil)
	var thirdID int64
	if err := h.store.DB.QueryRow("SELECT id FROM share_links WHERE digest=?", token.Hash(third)).Scan(&thirdID); err != nil {
		t.Fatal(err)
	}
	if w := h.request(2, http.MethodPost, fmt.Sprintf("/share-links/%d/revoke?return=admin", thirdID), nil); w.Header().Get("Location") != "/shared/links?notice=link-revoked" {
		t.Fatalf("member revoke target %q", w.Header().Get("Location"))
	}
}

func TestShareLinkOwnerSwitch(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	h := f.h
	tok := f.makeLink(t, 2, nil)
	if w := h.request(2, http.MethodPost, "/admin/share-links", url.Values{}); w.Code != http.StatusForbidden {
		t.Fatalf("a member turned sharing off: %d", w.Code)
	}
	for _, bad := range []url.Values{{"enabled": {"true"}}, {"enabled": {"1", "1"}}} {
		if w := h.request(1, http.MethodPost, "/admin/share-links", bad); w.Code != http.StatusBadRequest {
			t.Fatalf("switch accepted %v: %d", bad, w.Code)
		}
	}
	if w := h.request(1, http.MethodPost, "/admin/share-links", url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatalf("owner switch off: %d", w.Code)
	}
	if visit(h, http.MethodGet, tok).Code != http.StatusNotFound {
		t.Fatal("a link works while sharing is off")
	}
	story := h.request(2, http.MethodGet, fmt.Sprintf("/story/%d", f.story), nil).Body.String()
	if !strings.Contains(story, "turned off sharing by link") || strings.Contains(story, fmt.Sprintf(`action="/story/%d/share-link"`, f.story)) {
		t.Fatal("the story page offers links while sharing is off")
	}
	if w := h.request(2, http.MethodPost, fmt.Sprintf("/story/%d/share-link", f.story), nil); w.Code != http.StatusBadRequest || shareTokenRE.MatchString(w.Body.String()) {
		t.Fatalf("created a link while sharing is off: %d", w.Code)
	}
	if err := h.store.SetOutsideSharing(t.Context(), 2, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a member changed the switch in the store: %v", err)
	}
	if w := h.request(1, http.MethodPost, "/admin/share-links", url.Values{"enabled": {"1"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("owner switch on: %d", w.Code)
	}
	if visit(h, http.MethodGet, tok).Code != http.StatusOK {
		t.Fatal("the link did not come back with sharing on")
	}
}

func TestShareLinkLimitsUnderConcurrency(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	var made, refused atomic.Int32
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			_, err := f.h.app.links.Create(context.Background(), sharelink.Request{Member: 2, Item: storyItem(f.story), Lifetime: sharelink.DefaultLifetime()})
			switch {
			case err == nil:
				made.Add(1)
			case errors.Is(err, sharelink.ErrItemLimit):
				refused.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if made.Load() != 10 || refused.Load() != 20 {
		t.Fatalf("30 concurrent creates: %d made, %d refused", made.Load(), refused.Load())
	}
	w := f.h.request(2, http.MethodPost, fmt.Sprintf("/story/%d/share-link", f.story), nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "already has 10 working links") {
		t.Fatalf("the eleventh link: %d", w.Code)
	}
}

func TestShareLinkSuspensionRevokesInTheSameTransaction(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	s := f.h.store
	tok := f.makeLink(t, 2, nil)
	// An expired link is left alone: only working links are revoked.
	storeLink(t, s, 2, f.story, time.Now().Add(-48*time.Hour), time.Now().Add(-24*time.Hour))
	tx, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE users SET suspended=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	var revoked int
	if err := tx.QueryRow("SELECT count(*) FROM share_links WHERE revoked_at IS NOT NULL").Scan(&revoked); err != nil || revoked != 1 {
		t.Fatalf("inside the suspension, %d links revoked: %v", revoked, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n := shareLinkCount(t, s, "revoked_at IS NOT NULL"); n != 0 {
		t.Fatal("a rolled-back suspension revoked links")
	}
	if visit(f.h, http.MethodGet, tok).Code != http.StatusOK {
		t.Fatal("link stopped after a rolled-back suspension")
	}
	if err := s.ManageMember(t.Context(), 1, 2, "suspend", "alice", testPassword); err != nil {
		t.Fatal(err)
	}
	if n := shareLinkCount(t, s, "revoked_at IS NOT NULL"); n != 1 {
		t.Fatalf("suspension revoked %d links, want the one working link", n)
	}
	if err := s.ManageMember(t.Context(), 1, 2, "resume", "alice", testPassword); err != nil {
		t.Fatal(err)
	}
	if visit(f.h, http.MethodGet, tok).Code != http.StatusNotFound {
		t.Fatal("reinstating the member brought a revoked link back")
	}
	if err := s.ManageMember(t.Context(), 1, 2, "remove", "alice", testPassword); err != nil {
		t.Fatal(err)
	}
	if n := shareLinkCount(t, s, "1=1"); n != 0 {
		t.Fatal("removing the member kept their links")
	}
}

func TestShareLinkRouteExistenceAndRateLimit(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	h := f.h
	if w := h.request(0, http.MethodGet, "/shared/links", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("signed-out list: %d", w.Code)
	}
	for _, path := range []string{"/share/", "/share/nothing", "/share/a/b"} {
		w := visit(h, http.MethodGet, strings.TrimPrefix(path, "/share/"))
		if w.Code != http.StatusNotFound || w.Header().Get("Location") != "" || w.Header().Get("Set-Cookie") != "" || !strings.Contains(w.Body.String(), sharelink.UnavailableTitle) {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := h.request(2, http.MethodPost, "/share/anything", nil); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST to the public route: %d", w.Code)
	}
	tok := f.makeLink(t, 2, nil)
	h.app.shareLimit = ratelimit.New(1, 3)
	for i := range 3 {
		if w := visit(h, http.MethodGet, tok); w.Code != http.StatusOK {
			t.Fatalf("visit %d: %d", i, w.Code)
		}
	}
	w := visit(h, http.MethodGet, tok)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("over the limit: %d %v", w.Code, w.Header())
	}
}

func TestShareLinksInPersonalExport(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	tok := f.makeLink(t, 2, url.Values{"note": {"for the book club"}, "include": {fmt.Sprint("h:", f.highlight)}})
	data, err := f.h.store.Export(t.Context(), User{ID: 2, Username: "alice"})
	if err != nil || len(data.ShareLinks) != 1 {
		t.Fatalf("export: %+v %v", data.ShareLinks, err)
	}
	got := data.ShareLinks[0]
	if got.Title != shareStoryTitle || got.Note != "for the book club" || got.Highlights != 1 || got.Expires-got.Created != 7*24*3600 || got.Revoked != 0 {
		t.Fatalf("exported link %+v", got)
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), tok[4:16]) || strings.Contains(string(encoded), token.Hash(tok)) {
		t.Fatal("the export contains the token's prefix or digest")
	}
	decoded, err := DecodeExport(encoded)
	if err != nil || len(decoded.ShareLinks) != 1 {
		t.Fatalf("decode: %v", err)
	}
	if err := f.h.store.RestorePersonal(t.Context(), User{ID: 3}, decoded); err != nil {
		t.Fatal(err)
	}
	if n := shareLinkCount(t, f.h.store, "user_id=3"); n != 0 {
		t.Fatal("a personal import recreated share links")
	}
	if other, err := f.h.store.Export(t.Context(), User{ID: 3, Username: "bob"}); err != nil || len(other.ShareLinks) != 0 {
		t.Fatal("another member's export includes alice's links")
	}
	for name, mutate := range map[string]func(*shareLinkExport){
		"oversized note":      func(l *shareLinkExport) { l.Note = strings.Repeat("x", 4*sharelink.MaxNote+1) },
		"expires before":      func(l *shareLinkExport) { l.Expires = l.Created - 1 },
		"negative revoked":    func(l *shareLinkExport) { l.Revoked = -1 },
		"too many highlights": func(l *shareLinkExport) { l.Highlights = sharelink.MaxInclude + 1 },
	} {
		bad := decoded
		bad.ShareLinks = []shareLinkExport{decoded.ShareLinks[0]}
		mutate(&bad.ShareLinks[0])
		if err := validateExport(bad); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	many := decoded
	many.ShareLinks = make([]shareLinkExport, maxExportedShareLinks+1)
	if err := validateExport(many); err == nil {
		t.Fatal("too many share links accepted")
	}
}

func TestShareLinkMigrationFromSchema23(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := testSource(t, s, 2, "before-share-links", false)
	if err := s.SetState(t.Context(), 2, entryID(t, s, feed), "saved", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(dropShareLinks + "ALTER TABLE instance_options DROP COLUMN outside_sharing; PRAGMA user_version=23"); err != nil {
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
	var version, saved int
	if err := upgraded.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchema {
		t.Fatalf("schema %d: %v", version, err)
	}
	if err := upgraded.DB.QueryRow("SELECT count(*) FROM states WHERE saved=1").Scan(&saved); err != nil || saved != 1 {
		t.Fatal("upgrade lost reading state")
	}
	if on, err := upgraded.OutsideSharingEnabled(t.Context()); err != nil || !on {
		t.Fatalf("sharing by link is not on after the upgrade: %v %v", on, err)
	}
	checkShareLinkSchema(t, upgraded, entryID(t, upgraded, feed))
	// Opening again changes nothing.
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close() })
}

func TestShareLinkSchemaOnFreshInstall(t *testing.T) {
	t.Parallel()
	s, err := OpenStore(filepath.Join(t.TempDir(), "fresh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.DB.Exec("INSERT INTO users(id,username,password) VALUES(1,'host','x'),(2,'alice','x'),(3,'bob','x'); INSERT INTO feeds(id,url,title) VALUES(1,'https://example.org/f','F'); INSERT INTO entries(id,feed_id,key,title,url,body,published) VALUES(1,1,'k','T','https://example.org/s','',1)"); err != nil {
		t.Fatal(err)
	}
	if on, err := s.OutsideSharingEnabled(t.Context()); err != nil || !on {
		t.Fatalf("fresh install: sharing %v %v", on, err)
	}
	checkShareLinkSchema(t, s, 1)
}

func checkShareLinkSchema(t *testing.T, s *Store, entry int64) {
	t.Helper()
	digest := strings.Repeat("a", 64)
	valid := fmt.Sprintf("INSERT INTO share_links(entry_id,user_id,prefix,digest,created_at,expires_at) VALUES(%d,2,'abcdefghijkl','%s',10,20)", entry, digest)
	for name, bad := range map[string]string{
		"short digest":      strings.Replace(valid, digest, "abc", 1),
		"uppercase digest":  strings.Replace(valid, digest, strings.Repeat("A", 64), 1),
		"short prefix":      strings.Replace(valid, "abcdefghijkl", "abc", 1),
		"prefix symbols":    strings.Replace(valid, "abcdefghijkl", "abcdefghij_-", 1),
		"expires first":     strings.Replace(valid, "10,20)", "20,10)", 1),
		"unknown member":    strings.Replace(valid, ",2,'", ",99,'", 1),
		"unknown story":     strings.Replace(valid, fmt.Sprintf("VALUES(%d,", entry), "VALUES(99999,", 1),
		"oversized note":    strings.Replace(strings.Replace(valid, "digest,created_at", "digest,note,created_at", 1), "',10,20)", "','"+strings.Repeat("n", 501)+"',10,20)", 1),
		"switch not a flag": "UPDATE instance_options SET outside_sharing=2",
		"places not a flag": "UPDATE instance_options SET link_places=2",
	} {
		if _, err := s.DB.Exec(bad); err == nil {
			t.Errorf("schema accepted %s", name)
		}
	}
	if _, err := s.DB.Exec(valid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(strings.Replace(valid, "abcdefghijkl", "zbcdefghijkl", 1)); err == nil {
		t.Error("schema accepted a repeated digest")
	}
	if _, err := s.DB.Exec("UPDATE share_links SET revoked_at=5"); err == nil {
		t.Error("schema accepted a revocation before creation")
	}
	if _, err := s.DB.Exec("DELETE FROM entries WHERE id=?", entry); err != nil {
		t.Fatal(err)
	}
	if n := shareLinkCount(t, s, "1=1"); n != 0 {
		t.Error("deleting the story kept its link")
	}
}

func TestRestoredStoryKeepsShareLinkWhenPublisherReturns(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	feed := recommendationSource(t, s, 2, "restored-share-link", false)
	restored := recommendationStory(t, s, feed.ID, 2, "Restored copy", time.Now())
	if _, err := s.DB.Exec("UPDATE entries SET original_key='canon',url='https://example.org/story/canon' WHERE id=?", restored); err != nil {
		t.Fatal(err)
	}
	_, tok := storeLink(t, s, 2, restored, time.Now(), time.Now().Add(time.Hour))
	applyRepeatStories(t, s, feed, repeatStory("canon", "Restored copy", time.Now().Unix()))
	canonical := repeatID(t, s, feed, "canon")
	if n := shareLinkCount(t, s, "entry_id=?", canonical); n != 1 {
		t.Fatal("the link did not move to the publisher's entry")
	}
	if visit(h, http.MethodGet, tok).Code != http.StatusOK {
		t.Fatal("the link stopped when the publisher's entry returned")
	}
}

func TestStoryItemProperties(t *testing.T) {
	t.Parallel()
	roundTrip := func(n int64) bool {
		if n < 1 {
			n = -n + 1
			if n < 1 {
				n = 1
			}
		}
		id, ok := storyID(storyItem(n))
		return ok && id == n && sharelink.ValidItem(storyItem(n))
	}
	if err := quick.Check(roundTrip, nil); err != nil {
		t.Fatal(err)
	}
	canonicalOnly := func(raw string) bool {
		id, ok := storyID(sharelink.Item{Kind: shareLinkKind, ID: raw})
		return !ok || storyItem(id).ID == raw
	}
	if err := quick.Check(canonicalOnly, nil); err != nil {
		t.Fatal(err)
	}
	highlights := func(raw string) bool {
		id, ok := highlightID(raw)
		return !ok || fmt.Sprint(highlightInclude, id) == raw
	}
	if err := quick.Check(highlights, nil); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []sharelink.Item{{Kind: "album", ID: "1"}, {Kind: shareLinkKind, ID: "0"}, {Kind: shareLinkKind, ID: "-1"}, {Kind: shareLinkKind, ID: "01"},
		{Kind: shareLinkKind, ID: "1 "}, {Kind: shareLinkKind, ID: "+1"}, {Kind: shareLinkKind, ID: "99999999999999999999"}, {Kind: shareLinkKind, ID: "١"}} {
		if _, ok := storyID(bad); ok {
			t.Errorf("storyID accepted %+v", bad)
		}
	}
	for _, bad := range []string{"h:", "h:0", "h:-1", "h:01", "H:1", "h1", "h:1:2", "h: 1"} {
		if _, ok := highlightID(bad); ok {
			t.Errorf("highlightID accepted %q", bad)
		}
	}
}

func TestShareLinkStoreListFiltersOtherKinds(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	feed := testSource(t, s, 2, "kinds", false)
	story := entryID(t, s, feed)
	storeLink(t, s, 2, story, time.Now(), time.Now().Add(time.Hour))
	if links, err := s.shareLinks().List(t.Context(), sharelink.Filter{Item: sharelink.Item{Kind: "album", ID: fmt.Sprint(story)}}); err != nil || len(links) != 0 {
		t.Fatalf("another kind listed %d links: %v", len(links), err)
	}
	if _, err := s.shareLinks().Create(t.Context(), sharelink.Link{Item: sharelink.Item{Kind: "album", ID: "1"}, Member: 2}, sharelink.DefaultLimits()); !errors.Is(err, sharelink.ErrItem) {
		t.Fatalf("created a link to another kind: %v", err)
	}
	if links, err := s.shareLinks().List(t.Context(), sharelink.Filter{Item: storyItem(story)}); err != nil || len(links) != 1 || links[0].Include != nil {
		t.Fatalf("list: %+v %v", links, err)
	}
	if _, err := s.DB.Exec("UPDATE users SET suspended=1 WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	minted := shareLinkScheme.New()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := s.shareLinks().Create(t.Context(), sharelink.Link{Item: storyItem(story), Member: 3, Key: minted.Key, Created: now, Expires: now.Add(time.Hour)}, sharelink.DefaultLimits()); !errors.Is(err, errShareLinkMember) {
		t.Fatalf("a suspended member made a link: %v", err)
	}
	if _, err := s.shareLinks().Create(t.Context(), sharelink.Link{Item: storyItem(story), Member: 99, Key: minted.Key, Created: now, Expires: now.Add(time.Hour)}, sharelink.DefaultLimits()); !errors.Is(err, errShareLinkMember) {
		t.Fatalf("an unknown member made a link: %v", err)
	}
}

func TestShareLinkStoreRefusesWhileSharingIsOff(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	story := entryID(t, s, testSource(t, s, 2, "switched-off", false))
	if err := s.SetOutsideSharing(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	minted := shareLinkScheme.New()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := s.shareLinks().Create(t.Context(), sharelink.Link{Item: storyItem(story), Member: 2, Key: minted.Key, Created: now, Expires: now.Add(time.Hour)}, sharelink.DefaultLimits()); !errors.Is(err, sharelink.ErrDisabled) {
		t.Fatalf("the store made a link while sharing is off: %v", err)
	}
}

// A link only ever shows the sharer's own highlights on the shared story,
// even if a stored include names someone else's or another story's.
func TestShareLinkCardShowsOnlySharersHighlightsOnThatStory(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	var bobHighlight int64
	if err := f.h.store.DB.QueryRow("SELECT id FROM highlights WHERE user_id=3").Scan(&bobHighlight); err != nil {
		t.Fatal(err)
	}
	minted := shareLinkScheme.New()
	now := time.Now().UTC().Truncate(time.Second)
	include := []string{fmt.Sprint("h:", bobHighlight), fmt.Sprint("h:", f.otherHighlight), fmt.Sprint("h:", f.highlight), "h:999999"}
	if _, err := f.h.store.shareLinks().Create(t.Context(), sharelink.Link{Item: storyItem(f.story), Member: 2, Key: minted.Key, Include: include,
		Created: now, Expires: now.Add(time.Hour)}, sharelink.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	body := visit(f.h, http.MethodGet, minted.Full).Body.String()
	if !strings.Contains(body, shareQuote) || strings.Contains(body, shareBobQuote) || strings.Contains(body, shareOtherQuote) {
		t.Fatal("the card shows highlights that are not the sharer's on this story")
	}
}

// Available, through storyShareableBy, stops a link on its own, before the
// card is built: the story must exist and its sharer be able to open it and
// not be suspended.
func TestStoryShareableBy(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	s := f.h.store
	check := func(name string, entry, member int64, want bool) {
		t.Helper()
		if got, err := s.storyShareableBy(t.Context(), entry, member); err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", name, got, err, want)
		}
	}
	check("the sharer's story", f.story, 2, true)
	check("a member who cannot open it", f.story, 3, false)
	check("an unknown story", 999999, 2, false)
	check("an unknown member", f.story, 99, false)
	if _, err := s.DB.Exec("UPDATE users SET suspended=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	check("a suspended sharer", f.story, 2, false)
	if _, err := s.DB.Exec("UPDATE users SET suspended=0 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if err := s.Unsubscribe(t.Context(), 2, f.feed, false); err != nil {
		t.Fatal(err)
	}
	check("after the sharer unfollows the source", f.story, 2, false)
}

// Changing your own password keeps your share links; an account recovery
// with ResetPassword revokes your working links, and only yours, in the same
// transaction as the new password.
func TestPasswordChangeKeepsLinksAndResetRevokesThem(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	s := f.h.store
	tok := f.makeLink(t, 2, nil)
	if w := f.h.request(2, http.MethodPost, "/account/password", url.Values{"current": {testPassword}, "password": {"another quiet morning"}, "confirm": {"another quiet morning"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("password change: %d", w.Code)
	}
	if visit(f.h, http.MethodGet, tok).Code != http.StatusOK {
		t.Fatal("an ordinary password change stopped a share link")
	}
	if _, err := s.DB.Exec("INSERT INTO subscriptions(user_id,feed_id) VALUES(3,?)", f.feed); err != nil {
		t.Fatal(err)
	}
	_, bobs := storeLink(t, s, 3, f.story, time.Now(), time.Now().Add(time.Hour))
	expired, _ := storeLink(t, s, 2, f.story, time.Now().Add(-48*time.Hour), time.Now().Add(-24*time.Hour))
	if err := s.ResetPassword(t.Context(), "alice", "short"); err == nil {
		t.Fatal("a short password was accepted")
	}
	if visit(f.h, http.MethodGet, tok).Code != http.StatusOK {
		t.Fatal("a failed reset revoked a share link")
	}
	if err := s.ResetPassword(t.Context(), "alice", "a recovered quiet morning"); err != nil {
		t.Fatal(err)
	}
	if visit(f.h, http.MethodGet, tok).Code != http.StatusNotFound {
		t.Fatal("an account reset kept a share link working")
	}
	if visit(f.h, http.MethodGet, bobs).Code != http.StatusOK {
		t.Fatal("resetting alice's password stopped bob's link")
	}
	if got, err := s.shareLinks().Lookup(t.Context(), expired.Key); err != nil || !got.Revoked.IsZero() {
		t.Fatalf("the reset touched an expired link: %+v %v", got.Revoked, err)
	}
}

func TestRevokeAllMyShareLinks(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	// CheckRevokeAll wants members 1 and 2 to be ordinary members.
	if _, err := s.DB.Exec("UPDATE users SET owner=(id=3)"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO feeds(id,url,title) VALUES(1,'https://example.org/revoke-all','Revoke all')"); err != nil {
		t.Fatal(err)
	}
	for id := 1; id <= 3; id++ {
		if _, err := s.DB.Exec("INSERT INTO entries(id,feed_id,key,title,url,body,published) VALUES(?,1,?,?,?,'',1)",
			id, fmt.Sprint(id), fmt.Sprint("Story ", id), fmt.Sprint("https://example.org/revoke-all/", id)); err != nil {
			t.Fatal(err)
		}
	}
	// The empty state shows no revoke-all control.
	if body := h.request(1, http.MethodGet, "/shared/links", nil).Body.String(); strings.Contains(body, `action="/shared/links/revoke-all"`) {
		t.Fatal("a member with no links is offered revoke-all")
	}
	if w := h.request(1, http.MethodPost, "/shared/links/revoke-all", url.Values{"csrf": {"forged"}, "confirm": {"1"}}); w.Code != http.StatusForbidden {
		t.Fatalf("revoke all with a forged CSRF token: %d", w.Code)
	}
	sharelinktest.CheckRevokeAll(t, sharelinktest.RevokeAllSetup{
		Store: s.shareLinks(),
		Items: [3]sharelink.Item{storyItem(1), storyItem(2), storyItem(3)},
		Post: func(t *testing.T, member int64, form url.Values, csrf bool) int {
			if csrf {
				form.Set("csrf", token.SessionCSRF(h.tokens[member], "tidings:forms"))
			}
			r := httptest.NewRequest(http.MethodPost, "/shared/links/revoke-all", strings.NewReader(form.Encode()))
			r.RemoteAddr = "198.51.100.4:1234"
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.AddCookie(&http.Cookie{Name: h.app.cookieName(), Value: h.tokens[member]})
			w := httptest.NewRecorder()
			h.app.ServeHTTP(w, r)
			return w.Code
		},
		Disable: func(t *testing.T) {
			if err := s.SetOutsideSharing(t.Context(), 3, false); err != nil {
				t.Fatal(err)
			}
		},
	})
}

// The revoke-all flash words its notice from a bounded count and asks for
// the confirmation box; nothing else in the query reaches the page.
func TestRevokeAllNoticesAndConfirmation(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	f.makeLink(t, 2, nil)
	page := f.h.request(2, http.MethodGet, "/shared/links", nil).Body.String()
	if !strings.Contains(page, `action="/shared/links/revoke-all"`) || !strings.Contains(page, `name="confirm"`) || !strings.Contains(page, "required") {
		t.Fatal("the page lacks the revoke-all form with its required confirmation box")
	}
	w := f.h.request(2, http.MethodPost, "/shared/links/revoke-all", url.Values{"confirm": {"yes"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/shared/links?notice=links-confirm#revoke-all" || shareLinkCount(t, f.h.store, "revoked_at IS NOT NULL") != 0 {
		t.Fatalf("an unconfirmed revoke-all: %d %s", w.Code, w.Header().Get("Location"))
	}
	if body := f.h.request(2, http.MethodGet, "/shared/links?notice=links-confirm", nil).Body.String(); !strings.Contains(body, "tick the box to confirm") {
		t.Fatal("the confirmation request is not shown")
	}
	w = f.h.request(2, http.MethodPost, "/shared/links/revoke-all", url.Values{"confirm": {"1"}, "member": {"3"}, "owner": {"1"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/shared/links?notice=links-revoked&n=1" {
		t.Fatalf("a confirmed revoke-all: %d %s", w.Code, w.Header().Get("Location"))
	}
	for query, want := range map[string]string{
		"n=1":   sharelink.RevokedNotice(1),
		"n=0":   sharelink.RevokedNotice(0),
		"n=100": sharelink.RevokedNotice(100),
	} {
		if body := f.h.request(2, http.MethodGet, "/shared/links?notice=links-revoked&"+query, nil).Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s: the notice %q is missing", query, want)
		}
	}
	for _, query := range []string{"n=101", "n=-1", "n=1e3", "n=", "n=%3Cb%3E", "n=99999999999999999999"} {
		if body := f.h.request(2, http.MethodGet, "/shared/links?notice=links-revoked&"+query, nil).Body.String(); strings.Contains(body, "Revoked ") {
			t.Errorf("%s: a notice was shown", query)
		}
	}
}

func TestShareLinkTerminalPreview(t *testing.T) {
	f := newShareFixture(t)
	tok := f.makeLink(t, 2, url.Values{"note": {"See this"}, "include": {fmt.Sprint("h:", f.highlight)}})
	read := func(method, code string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://tidings.example.test/share/"+code, nil)
		r.RemoteAddr = "203.0.113.9:4000"
		r.Header.Set("Accept", "text/plain")
		w := httptest.NewRecorder()
		f.h.app.ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Fatalf("unsafe preview headers %v", w.Header())
		}
		return w
	}
	w := read("GET", tok)
	for _, want := range []string{shareStoryTitle, shareSummary, "https://example.org/story/passed", shareQuote, "See this", "Expires", "Shared by alice"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatal("missing preview field", want)
		}
	}
	for _, forbidden := range []string{tok, shareTag, shareBobQuote, shareOtherQuote, shareGroupName, "<html", "Feed only markup"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Fatal("preview included private or HTML content")
		}
	}
	if head := read("HEAD", tok); head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != fmt.Sprint(w.Body.Len()) {
		t.Fatal("HEAD mismatch")
	}
	f.cacheArticle(t)
	if body := read("GET", tok).Body.String(); !strings.Contains(body, shareArticleTitle) || strings.Contains(body, shareSummary) || strings.Contains(body, "images.example.org") {
		t.Fatal("wrong cached preview", body)
	}
	if w := f.h.request(2, "POST", "/shared/links/revoke-all", url.Values{"confirm": {"1"}}); w.Code != 303 {
		t.Fatal(w.Code)
	}
	revoked := read("GET", tok)
	if revoked.Code != 404 || revoked.Body.String() != read("GET", "invalid").Body.String() || strings.Contains(revoked.Body.String(), shareStoryTitle) {
		t.Fatal("revoked link was distinguishable")
	}
}

func TestOlderWorkingStoryLink(t *testing.T) {
	f := newShareFixture(t)
	now := time.Now()
	old, _ := storeLink(t, f.h.store, 2, f.story, now.Add(-3*time.Hour), now.Add(time.Hour))
	for range maxListedShareLinks {
		storeLink(t, f.h.store, 2, f.story, now.Add(-2*time.Hour), now.Add(-time.Hour))
	}
	for _, path := range []string{fmt.Sprintf("/story/%d", f.story), "/shared/links"} {
		page := f.h.request(2, http.MethodGet, path, nil)
		if page.Code != 200 || !strings.Contains(page.Body.String(), fmt.Sprintf("/share-links/%d/revoke", old.ID)) {
			t.Fatal("history hid working link", path, page.Code)
		}
	}
}

func TestSharePageReadsLikeTheStoryAndPreviews(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	if _, err := f.h.store.DB.Exec("UPDATE entries SET body=? WHERE id=?", "What the story says.\nRead full article\nComments", f.story); err != nil {
		t.Fatal(err)
	}
	panel := func() string { return f.h.request(2, "GET", fmt.Sprintf("/story/%d", f.story), nil).Body.String() }
	if !strings.Contains(panel(), "share-summary-only") {
		t.Error("the panel does not say the link shows only a summary")
	}
	tok := f.makeLink(t, 2, url.Values{"note": {"just for you"}})
	body := visit(f.h, http.MethodGet, tok).Body.String()
	if !strings.Contains(body, "What the story says.") || strings.Contains(body, "Read full article") || strings.Contains(body, "Comments") {
		t.Error("the summary keeps links that lead nowhere")
	}
	head, _, _ := strings.Cut(body, "</head>")
	if !strings.Contains(head, `property="og:title" content="`+shareStoryTitle) || !strings.Contains(head, `content="What the story says.`) {
		t.Error("no link preview:", head)
	}
	for _, private := range []string{"just for you", "alice<", "by alice", `"alice"`, tok} {
		if strings.Contains(head, private) {
			t.Errorf("the preview gives away %q", private)
		}
	}
	f.cacheArticle(t)
	if strings.Contains(panel(), "share-summary-only") {
		t.Error("the panel warns about a full story")
	}
	if body := visit(f.h, http.MethodGet, tok).Body.String(); !strings.Contains(body, `<div class="comfy-share-body"><div class="reader-body">`) {
		t.Error("a shared article does not use the reading styles")
	}
}

func TestWithoutEndLinks(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"": "", "Comments": "Comments", "Story.\nRead full article\n\nComments": "Story.", "Story.\nRead more →": "Story.",
		"Comments\nare the story": "Comments\nare the story", "Story.\nComments were closed": "Story.\nComments were closed",
	} {
		if got := withoutEndLinks(in); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
	shrinks := func(s string) bool {
		got := withoutEndLinks(s)
		return strings.HasPrefix(strings.TrimSpace(s), got) && withoutEndLinks(got) == got
	}
	if err := quick.Check(shrinks, nil); err != nil {
		t.Error(err)
	}
}
