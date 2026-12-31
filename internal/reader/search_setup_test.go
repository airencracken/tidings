// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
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
	"testing/quick"
)

const (
	searchSave   = "/admin/search"
	searchRemove = "/admin/search/remove"
	searchKey    = "private-search-key"
)

func searxServer(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	asked := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path != "/search" || r.FormValue("format") != "json" {
			http.NotFound(w, r)
			return
		}
		if status >= 300 && status < 400 {
			w.Header().Set("Location", "https://elsewhere.org/search")
		}
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	return server, asked
}

const oneSearchResult = `{"results":[{"url":"https://garden-notes.org/"}]}`

func savedSearch(t *testing.T, h *harness) []string {
	t.Helper()
	return migratedTestColumn(t, h.store.DB, "SELECT id||' '||value||' '||engines FROM search_services ORDER BY id")
}

func searchIDs(a *App) []string {
	var ids []string
	if search := a.interestSearch.Load(); search != nil {
		for _, p := range search.providers {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

// An owner enters the address of the front page, and members can search at
// once. It is still there after a restart, and gone after it is removed.
func TestSetUpSearchInAdmin(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	server, asked := searxServer(t, 200, oneSearchResult)
	if page := h.request(1, "GET", "/admin", nil).Body.String(); !strings.Contains(page, "Set up SearXNG") || !strings.Contains(page, "Set up Brave Search") || !strings.Contains(page, "Not set up yet") {
		t.Fatal("Admin does not offer to set up a search service")
	}
	w := h.request(1, "POST", searchSave, url.Values{"service": {"searxng"}, "address": {" " + server.URL + "/ "}, "engines": {"google, bing"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin?notice=search-saved#interest-provider" || asked.Load() != 1 {
		t.Fatal(w.Code, w.Header(), asked.Load(), w.Body.String())
	}
	if got := savedSearch(t, h); !slices.Equal(got, []string{"searxng " + server.URL + "/search google,bing"}) {
		t.Fatal("saved", got)
	}
	want := []string{"searxng", "searxng:google", "searxng:bing"}
	if got := searchIDs(h.app); !slices.Equal(got, want) {
		t.Fatal("not in use without a restart", got)
	}
	admin := h.request(1, "GET", "/admin?notice=search-saved", nil).Body.String()
	for _, want := range []string{"SearXNG</strong> The provider responded", "Google via SearXNG</strong> The provider is configured", "Change SearXNG", "Remove SearXNG", `value="` + server.URL + `/search"`, "Web search works"} {
		if !strings.Contains(admin, want) {
			t.Error("Admin does not say", want)
		}
	}
	if page := h.request(2, "GET", "/sources", nil).Body.String(); !strings.Contains(page, "Find feeds by interest") || strings.Contains(page, server.URL) {
		t.Error("a member cannot search, or sees the address")
	}
	again, err := NewApp(t.Context(), h.store, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if got := searchIDs(again); !slices.Equal(got, want) {
		t.Fatal("lost by a restart", got)
	}
	for range 2 { // The second time there is nothing left to remove.
		if w := h.request(1, "POST", searchRemove, url.Values{"service": {"searxng"}}); w.Code != http.StatusSeeOther {
			t.Fatal(w.Code)
		}
	}
	if got := savedSearch(t, h); len(got) != 0 || h.app.interestSearch.Load() != nil {
		t.Fatal("still there after removal", got)
	}
	if w := h.request(2, "POST", interestTestSearch, url.Values{"interest": {"gardens"}}); w.Code != http.StatusNotFound {
		t.Fatal("still searches", w.Code)
	}
}

// Nothing is saved until it works, and the owner learns what to do.
func TestSearchThatDoesNotWorkIsNotSaved(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		status int
		body   string
		want   string
	}{
		{403, "", "search.formats"},
		{429, "", "limiter"},
		{302, "", "somewhere else"},
		{404, "", "no search at that address"},
		{500, "", "not with search results"},
		{200, "<html>hello</html>", "not with search results"},
	} {
		h := webHarness(t)
		server, _ := searxServer(t, test.status, test.body)
		w := h.request(1, "POST", searchSave, url.Values{"service": {"searxng"}, "address": {server.URL}, "engines": {"bing"}})
		page := w.Body.String()
		if w.Code != http.StatusBadGateway || !strings.Contains(page, test.want) {
			t.Errorf("%d: %d does not say %q", test.status, w.Code, test.want)
		}
		if !strings.Contains(page, `value="`+server.URL+`/search"`) || !strings.Contains(page, `value="bing"`) || !strings.Contains(page, `<details class="search-service" open>`) {
			t.Errorf("%d: what the owner entered is gone", test.status)
		}
		if got := savedSearch(t, h); len(got) != 0 || h.app.interestSearch.Load() != nil {
			t.Errorf("%d: saved anyway: %v", test.status, got)
		}
	}
	h := webHarness(t)
	server, _ := searxServer(t, 200, `{"results":[]}`)
	if w := h.request(1, "POST", searchSave, url.Values{"service": {"searxng"}, "address": {server.URL}}); w.Header().Get("Location") != "/admin?notice=search-empty#interest-provider" {
		t.Error("an empty search is not mentioned", w.Code, w.Header())
	}
	server.Close()
	w := h.request(1, "POST", searchSave, url.Values{"service": {"searxng"}, "address": {server.URL + "/other"}})
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "Nothing answered") {
		t.Error(w.Code)
	}
	if got := savedSearch(t, h); !slices.Equal(got, []string{"searxng " + server.URL + "/search "}) {
		t.Error("a failed change replaced what worked", got)
	}
}

// A key goes to its service and nowhere else: not to a page, whether it
// works or not.
func TestSearchKeyIsNeverShown(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	var tried []searchService
	var answer error
	h.app.trySearch = func(_ context.Context, s searchService) (int, error) {
		tried = append(tried, s)
		return 1, answer
	}
	form := url.Values{"service": {"brave"}, "key": {searchKey}}
	for text, want := range map[string]string{
		"search provider returned HTTP 422":   "did not accept that key",
		"search provider returned HTTP 401":   "did not accept that key",
		"search provider returned HTTP 429":   "no searches left",
		"search provider returned HTTP 500":   "Try again later",
		"could not reach the search provider": "could not reach Brave Search",
		"odd " + searchKey:                    "Try again later",
	} {
		answer = errors.New(text)
		w := h.request(1, "POST", searchSave, form)
		if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), searchKey) {
			t.Error(text, w.Code)
		}
	}
	answer = context.DeadlineExceeded
	if w := h.request(1, "POST", searchSave, form); !strings.Contains(w.Body.String(), "took too long") {
		t.Error("a slow service is not explained")
	}
	if got := savedSearch(t, h); len(got) != 0 {
		t.Fatal(got)
	}
	answer, tried = nil, nil
	if w := h.request(1, "POST", searchSave, form); w.Code != http.StatusSeeOther || !slices.Equal(tried, []searchService{{ID: "brave", Value: searchKey}}) {
		t.Fatal(w.Code, tried)
	}
	if w := h.request(1, "POST", searchSave, url.Values{"service": {"kagi"}, "key": {searchKey}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if got := searchIDs(h.app); !slices.Equal(got, []string{"brave", "kagi"}) {
		t.Fatal(got)
	}
	for id, path := range map[int64][]string{1: {"/admin", "/sources", "/account"}, 2: {"/sources", "/discover"}} {
		for _, p := range path {
			if strings.Contains(h.request(id, "GET", p, nil).Body.String(), searchKey) {
				t.Error("the key is on", p)
			}
		}
	}
	if !strings.Contains(h.request(1, "GET", "/admin", nil).Body.String(), "A key is saved.") {
		t.Error("Admin does not say a key is saved")
	}
	// Changing one service keeps how the other's last check went.
	h.app.interestSearch.Load().providers[1].recordHealth(errors.New("down"))
	if w := h.request(1, "POST", searchSave, form); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if got := h.app.interestSearch.Load().providers; got[0].health.Load() != interestProviderHealthy || got[1].health.Load() != interestProviderFailed {
		t.Error("checks mixed up", got[0].Status(), got[1].Status())
	}
}

func TestSearchSetupIsForTheOwner(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	h.app.trySearch = func(context.Context, searchService) (int, error) {
		t.Error("asked a service")
		return 1, nil
	}
	// A new form each time: the harness adds the sender's form token to it.
	form := func() url.Values { return url.Values{"service": {"brave"}, "key": {searchKey}} }
	for _, id := range []int64{0, 2} {
		for _, path := range []string{searchSave, searchRemove} {
			w := h.request(id, "POST", path, form())
			if id == 2 && w.Code != http.StatusForbidden || id == 0 && w.Code != http.StatusSeeOther {
				t.Error(id, path, w.Code)
			}
		}
	}
	ctx := t.Context()
	for _, actor := range []int64{0, 2, 99} {
		if h.store.setSearchService(ctx, actor, searchService{ID: "brave", Value: "x"}) == nil || h.store.removeSearchService(ctx, actor, "brave") == nil {
			t.Error("the store lets", actor)
		}
	}
	h.app.config.Demo = true
	if w := h.request(1, "POST", searchSave, form()); w.Code != http.StatusForbidden {
		t.Error("the demo takes a service", w.Code)
	}
	if w := h.request(1, "POST", searchRemove, form()); w.Code != http.StatusForbidden {
		t.Error("the demo removes a service", w.Code)
	}
	if strings.Contains(h.request(1, "GET", "/admin", nil).Body.String(), "/admin/search") {
		t.Error("the demo offers the form")
	}
	if got := savedSearch(t, h); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestSearchSetupRefusesOddInput(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	h.app.trySearch = func(_ context.Context, s searchService) (int, error) {
		t.Error("tried", s)
		return 1, nil
	}
	many := strings.TrimSuffix(strings.Repeat("a,", 13), ",")
	for _, form := range []url.Values{
		{}, {"service": {"bing"}}, {"service": {"brave", "kagi"}, "key": {"x"}},
		{"service": {"brave"}}, {"service": {"brave"}, "key": {"two words"}}, {"service": {"kagi"}, "key": {"a", "b"}},
		{"service": {"kagi"}, "key": {"a\r\nX-Other: b"}}, {"service": {"brave"}, "key": {strings.Repeat("k", 1025)}},
		{"service": {"searxng"}}, {"service": {"searxng"}, "address": {"searx.lan"}},
		{"service": {"searxng"}, "address": {"file:///etc/passwd"}}, {"service": {"searxng"}, "address": {"javascript:alert(1)"}},
		{"service": {"searxng"}, "address": {"http://me:pass@searx.lan/search"}}, {"service": {"searxng"}, "address": {"http://searx.lan/search?q=x"}},
		{"service": {"searxng"}, "address": {"http://searx.lan/#x"}}, {"service": {"searxng"}, "address": {"http://a.org", "http://b.org"}},
		{"service": {"searxng"}, "address": {"http://a.org/" + strings.Repeat("x", 2048)}},
		{"service": {"searxng"}, "address": {"http://a.org"}, "engines": {"bing,bing"}},
		{"service": {"searxng"}, "address": {"http://a.org"}, "engines": {many}},
		{"service": {"searxng"}, "address": {"http://a.org"}, "engines": {"bing,,google"}},
	} {
		if w := h.request(1, "POST", searchSave, form); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "TIDINGS_") {
			t.Error(form, w.Code)
		}
	}
	for _, form := range []url.Values{{}, {"service": {"bing"}}, {"service": {"brave", "kagi"}}} {
		if w := h.request(1, "POST", searchRemove, form); w.Code != http.StatusBadRequest {
			t.Error(form, w.Code)
		}
	}
	// Whatever is accepted is something the service can be made from.
	property := func(address, engines, key string) bool {
		for _, form := range []url.Values{{"service": {"searxng"}, "address": {address}, "engines": {engines}}, {"service": {"searxng"}, "address": {"http://a.org/" + address}, "engines": {engines}}, {"service": {"brave"}, "key": {key}}} {
			if service, wrong := readSearchService(form); wrong == "" {
				if search, err := newInterestSearch(Config{}.with(service)); err != nil || search == nil {
					return false
				}
			}
		}
		return true
	}
	if err := quick.Check(property, nil); err != nil {
		t.Error(err)
	}
}

// The server's configuration comes first, and a saved service that is broken
// does not keep Tidings from starting.
func TestSearchFromConfigurationComesFirst(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	for _, s := range []searchService{{"searxng", "http://saved.org/search", "bing"}, {"brave", "not a key", ""}, {"kagi", "saved-key", ""}} {
		if err := h.store.setSearchService(t.Context(), 1, s); err != nil {
			t.Fatal(err)
		}
	}
	app, err := NewApp(t.Context(), h.store, Config{SearXNGURL: "http://configured.org/search"})
	if err != nil {
		t.Fatal("a broken saved service stops Tidings:", err)
	}
	if got := searchIDs(app); !slices.Equal(got, []string{"searxng", "kagi"}) {
		t.Fatal(got)
	}
	c := Config{SearXNGURL: "http://configured.org/search"}.with(searchService{"searxng", "http://saved.org/search", "bing"})
	if c.SearXNGURL != "http://configured.org/search" || c.SearXNGEngines != "" {
		t.Error("the saved address won", c.SearXNGURL)
	}
	if _, err := NewApp(t.Context(), h.store, Config{BraveAPIKey: "bad key"}); err == nil {
		t.Error("a broken configuration goes unnoticed")
	}
	h.app.config.SearXNGURL = "http://configured.org/search"
	h.app.trySearch = func(context.Context, searchService) (int, error) { t.Error("tried"); return 1, nil }
	if w := h.request(1, "POST", searchSave, url.Values{"service": {"searxng"}, "address": {"http://other.org"}}); w.Code != http.StatusConflict {
		t.Error(w.Code)
	}
	page := h.request(1, "GET", "/admin", nil).Body.String()
	if !strings.Contains(page, "configuration sets SearXNG") || !strings.Contains(page, "/etc/conf.d/tidings") || !strings.Contains(page, "Remove SearXNG from Admin") || strings.Contains(page, `id="search-searxng"`) {
		t.Error("Admin offers to change what the configuration sets")
	}
}

// Members search while the owner changes the services.
func TestChangingSearchWhileItIsUsed(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	server, _ := searxServer(t, 200, `{"results":[]}`)
	ctx := t.Context()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 10 {
				switch w := h.request(2, "POST", interestTestSearch, url.Values{"interest": {"gardens"}}); w.Code {
				case http.StatusOK, http.StatusNotFound, http.StatusServiceUnavailable:
				default:
					t.Error(w.Code)
				}
			}
		})
	}
	for range 10 {
		if err := errors.Join(h.store.setSearchService(ctx, 1, searchService{"searxng", server.URL + "/search", ""}), h.app.loadSearch(ctx, "searxng"),
			h.store.removeSearchService(ctx, 1, "searxng"), h.app.loadSearch(ctx, "searxng")); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	// Only one try at a time, so this can't be used to flood a service.
	h.app.searchTries <- struct{}{}
	if w := h.request(1, "POST", searchSave, url.Values{"service": {"searxng"}, "address": {server.URL}}); w.Code != http.StatusServiceUnavailable {
		t.Error(w.Code)
	}
}

func TestSearchServicesSchema(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	for _, values := range []string{"'bing','x',''", "'brave','',''", "'brave','x','bing'", "'searxng','x','" + strings.Repeat("e", 801) + "'", "'kagi','" + strings.Repeat("k", 2049) + "',''", "'kagi',NULL,''"} {
		if _, err := h.store.DB.Exec("INSERT INTO search_services(id,value,engines) VALUES(" + values + ")"); err == nil {
			t.Error("the database takes", values[:12])
		}
	}
	tasteExec(t, h.store, "DROP TABLE search_services; PRAGMA user_version=39")
	dir := h.store.Directory
	if err := h.store.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if services, err := s.searchServices(t.Context()); err != nil || len(services) != 0 {
		t.Fatal("not upgraded", services, err)
	}
}
