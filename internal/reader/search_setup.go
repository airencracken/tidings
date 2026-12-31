// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/airencracken/comfylib/websearch"
)

// searchService is a web search service set up in Admin. Value is SearXNG's
// address or a key, which never leaves the server except to that service.
type searchService struct{ ID, Value, Engines string }

// searchServiceNames are the services in the order they are offered.
var searchServiceNames = []struct{ ID, Name string }{{"searxng", "SearXNG"}, {"brave", "Brave Search"}, {"kagi", "Kagi"}}

func searchServiceName(id string) string {
	for _, s := range searchServiceNames {
		if s.ID == id {
			return s.Name
		}
	}
	return ""
}

func (s *Store) searchServices(ctx context.Context) ([]searchService, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id,value,engines FROM search_services ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var services []searchService
	for rows.Next() {
		var service searchService
		if err := rows.Scan(&service.ID, &service.Value, &service.Engines); err != nil {
			return nil, err
		}
		services = append(services, service)
	}
	return services, rows.Err()
}

const activeOwner = "EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)"

func (s *Store) setSearchService(ctx context.Context, actor int64, service searchService) error {
	return changedOne(s.DB.ExecContext(ctx, `INSERT INTO search_services(id,value,engines) SELECT ?,?,? WHERE `+activeOwner+`
 ON CONFLICT(id) DO UPDATE SET value=excluded.value,engines=excluded.engines`, service.ID, service.Value, service.Engines, actor))
}

func (s *Store) removeSearchService(ctx context.Context, actor int64, id string) error {
	return changedOne(s.DB.ExecContext(ctx, "DELETE FROM search_services WHERE id=? AND "+activeOwner, id, actor))
}

// configured says whether the server's configuration sets the service.
func (c Config) configured(id string) bool {
	return map[string]string{"searxng": c.SearXNGURL, "brave": c.BraveAPIKey, "kagi": c.KagiAPIKey}[id] != ""
}

// with is the configuration with a saved service, unless it has its own.
func (c Config) with(service searchService) Config {
	if c.configured(service.ID) {
		return c
	}
	switch service.ID {
	case "searxng":
		c.SearXNGURL, c.SearXNGEngines = service.Value, service.Engines
	case "brave":
		c.BraveAPIKey = service.Value
	case "kagi":
		c.KagiAPIKey = service.Value
	}
	return c
}

// loadSearch puts the services from the configuration and from Admin to use.
// changed is the one just saved or removed; the others keep how their last
// check went.
func (a *App) loadSearch(ctx context.Context, changed string) error {
	a.searchLoading.Lock()
	defer a.searchLoading.Unlock()
	config := a.config
	next, err := newInterestSearch(config)
	if err != nil {
		return err
	}
	services, err := a.Store.searchServices(ctx)
	if err != nil {
		return err
	}
	for _, service := range services {
		with := config.with(service)
		search, err := newInterestSearch(with)
		if err != nil {
			// A saved service that no longer works must not stop the others.
			slog.WarnContext(ctx, "skip saved search service", "service", service.ID)
			continue
		}
		config, next = with, search
	}
	if old := a.interestSearch.Load(); old != nil && next != nil {
		next.slots = old.slots
		for _, p := range next.providers {
			for _, before := range old.providers {
				if p.ID == before.ID && strings.Split(p.ID, ":")[0] != changed {
					p.health.Store(before.health.Load())
				}
			}
		}
	}
	a.interestSearch.Store(next)
	return nil
}

type searchServiceView struct {
	ID, Name         string
	Keyed            bool
	Configured       bool // By the server's configuration.
	Saved            bool
	Address, Engines string // SearXNG only. A key is never shown.
	Error            string
}

// searchSetup is what Admin shows. tried is what the owner just entered, if
// it did not work, and trouble says why.
func (a *App) searchSetup(ctx context.Context, tried searchService, trouble string) ([]searchServiceView, error) {
	saved, err := a.Store.searchServices(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]searchServiceView, 0, len(searchServiceNames))
	for _, s := range searchServiceNames {
		v := searchServiceView{ID: s.ID, Name: s.Name, Keyed: s.ID != "searxng", Configured: a.config.configured(s.ID)}
		for _, service := range saved {
			if service.ID == s.ID {
				v.Saved = true
				if !v.Keyed {
					v.Address, v.Engines = service.Value, service.Engines
				}
			}
		}
		if tried.ID == s.ID && trouble != "" {
			v.Error = trouble
			if !v.Keyed {
				v.Address, v.Engines = tried.Value, tried.Engines
			}
		}
		views = append(views, v)
	}
	return views, nil
}

// readSearchService checks what the owner entered. What it
// returns with it is for them, and empty if all is well.
func readSearchService(form url.Values) (searchService, string) {
	one := func(name string) (string, bool) {
		values := form[name]
		if len(values) > 1 {
			return "", false
		}
		return strings.TrimSpace(strings.Join(values, "")), true
	}
	id, ok := one("service")
	if !ok || searchServiceName(id) == "" {
		return searchService{}, "Choose a search service"
	}
	service := searchService{ID: id}
	if id != "searxng" {
		if service.Value, ok = one("key"); !ok || service.Value == "" {
			return service, "Paste your " + searchServiceName(id) + " key."
		}
		if _, err := newInterestSearch(Config{}.with(service)); err != nil {
			return service, "That does not look like a key. Copy it again, without spaces."
		}
		return service, ""
	}
	var okEngines bool
	service.Value, ok = one("address")
	service.Engines, okEngines = one("engines")
	if !ok || !okEngines || service.Value == "" || len(service.Value) > 2048 {
		return service, "Enter SearXNG’s address, such as http://127.0.0.1:8080."
	}
	if u, err := url.Parse(service.Value); err == nil && u.Host != "" && strings.Trim(u.Path, "/") == "" {
		// The address people know is the one of its front page.
		u.Path = "/search"
		service.Value = u.String()
	}
	if _, err := websearch.NewSearXNG(service.Value, ""); err != nil {
		return service, "Enter an address that starts with http:// or https://, without a name, password or question mark in it."
	}
	if service.Engines != "" {
		engines := strings.Split(service.Engines, ",")
		for i := range engines {
			engines[i] = strings.TrimSpace(engines[i])
		}
		service.Engines = strings.Join(engines, ",")
		if _, err := newInterestSearch(Config{}.with(service)); err != nil {
			return service, "List up to 12 different search engines, separated by commas."
		}
	}
	return service, ""
}

var searchStatus = regexp.MustCompile(`HTTP (\d{3})$`)

// searchTrouble says what to do about a service that failed its test.
func searchTrouble(id string, err error) string {
	name := searchServiceName(id)
	if errors.Is(err, context.DeadlineExceeded) {
		return name + " took too long to answer. Try again in a moment."
	}
	status := 0
	if m := searchStatus.FindStringSubmatch(err.Error()); m != nil {
		status, _ = strconv.Atoi(m[1])
	}
	unreachable := strings.HasPrefix(err.Error(), "could not reach")
	if id != "searxng" {
		switch {
		case unreachable:
			return "Tidings could not reach " + name + ". Check this server’s connection and try again."
		case status == 401, status == 403, status == 422:
			return name + " did not accept that key. Check that you copied all of it, and that it is for web search."
		case status == 402, status == 429:
			return name + " says this key has no searches left for now."
		}
		return name + " answered with an error. Try again later."
	}
	switch {
	case unreachable:
		return "Nothing answered at that address. If Tidings or SearXNG runs in a container, 127.0.0.1 means the container itself, so use the other one’s name or address."
	case status >= 300 && status < 400:
		return "That address sends visitors somewhere else. Use the one it leads to, which often starts with https://."
	case status == 403:
		return "SearXNG answered, but does not give out results as JSON. Add json under search.formats in its settings.yml, restart it, and try again."
	case status == 404:
		return "There is no search at that address. It usually ends in /search."
	case status == 429:
		return "SearXNG answered, but its limiter is turning Tidings away. Let this server’s address through, and try again."
	}
	return "Something answered at that address, but not with search results. Check that it is SearXNG’s."
}

// saveSearchService tries a service and keeps it only if it works.
func (a *App) saveSearchService(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner || a.config.Demo {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	service, wrong := readSearchService(r.PostForm)
	if service.ID == "" {
		a.bad(w, r, wrong)
		return
	}
	refuse := func(status int, why string) {
		a.adminPage(w, r, status, adminTrouble{Tried: service, Search: why})
	}
	if wrong != "" {
		refuse(http.StatusBadRequest, wrong)
		return
	}
	if a.config.configured(service.ID) {
		refuse(http.StatusConflict, "The server’s configuration sets "+searchServiceName(service.ID)+". Change it there.")
		return
	}
	select {
	case a.searchTries <- struct{}{}:
		defer func() { <-a.searchTries }()
	default:
		refuse(http.StatusServiceUnavailable, "Tidings is still trying another one. Try again in a moment.")
		return
	}
	found, err := a.trySearch(r.Context(), service)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		refuse(http.StatusBadGateway, searchTrouble(service.ID, err))
		return
	}
	if !a.changeSearch(w, r, service.ID, a.Store.setSearchService(r.Context(), current(r).User.ID, service)) {
		return
	}
	if search := a.interestSearch.Load(); search != nil {
		if p := search.selectProvider([]string{service.ID}); p != nil {
			p.recordHealth(nil)
		}
	}
	http.Redirect(w, r, "/admin?notice="+map[bool]string{true: "search-saved", false: "search-empty"}[found > 0]+"#interest-provider", http.StatusSeeOther)
}

// forgetSearchService removes a service that was set up in Admin.
func (a *App) forgetSearchService(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner || a.config.Demo {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	ids := r.PostForm["service"]
	if len(ids) != 1 || searchServiceName(ids[0]) == "" {
		a.bad(w, r, "Choose a search service")
		return
	}
	err := a.Store.removeSearchService(r.Context(), current(r).User.ID, ids[0])
	if errors.Is(err, sql.ErrNoRows) {
		err = nil // Already gone.
	}
	if a.changeSearch(w, r, ids[0], err) {
		http.Redirect(w, r, "/admin?notice=search-removed#interest-provider", http.StatusSeeOther)
	}
}

// changeSearch puts a saved change to use, and answers if that failed.
func (a *App) changeSearch(w http.ResponseWriter, r *http.Request, id string, err error) bool {
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return false
	}
	// The change is saved. A closed tab must not keep it from being used.
	if err == nil {
		err = a.loadSearch(context.WithoutCancel(r.Context()), id)
	}
	if err != nil {
		a.fail(w, r, fmt.Errorf("change search service: %w", err))
		return false
	}
	return true
}

// searchOnce asks a service for one ordinary search.
func searchOnce(ctx context.Context, service searchService) (int, error) {
	search, err := newInterestSearch(Config{}.with(service))
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, interestSearchLimit)
	defer cancel()
	results, err := search.providers[0].search.Search(ctx, "RSS feeds")
	return len(results), err
}
