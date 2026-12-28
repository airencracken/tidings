// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/airencracken/comfylib/apiscope"
	"github.com/airencracken/comfylib/token"
)

// replaceReadingToken issues a new reading token holding grant, replacing
// the member's current token and its scopes in one statement.
func (s *Store) replaceReadingToken(ctx context.Context, user int64, grant apiscope.Grant) (string, error) {
	if !grant.Valid() || grant.Empty() {
		return "", apiscope.ErrNoScopes
	}
	raw, _ := token.New()
	raw = readingTokenPrefix + raw
	report, err := s.DB.ExecContext(ctx, `INSERT INTO reading_tokens(user_id,digest,scopes,terms)
 SELECT id,?,?,? FROM users WHERE id=? AND suspended=0 AND join_nonce IS NULL
 ON CONFLICT(user_id) DO UPDATE SET digest=excluded.digest,scopes=excluded.scopes,terms=excluded.terms`, token.Hash(raw), grant.String(), tokenTerms, user)
	if err != nil {
		return "", err
	}
	count, err := report.RowsAffected()
	if err != nil {
		return "", err
	}
	if count != 1 {
		return "", sql.ErrNoRows
	}
	return raw, nil
}

// newReadingTokenGrant is what a token created on the connection page holds.
// Overlook only reads, so it is the read scope and nothing a later release
// might declare.
func newReadingTokenGrant() apiscope.Grant { return TokenScopes.MustGrant(ScopeRead) }

func (a *App) readingTokenSettings(w http.ResponseWriter, r *http.Request) {
	if a.config.Demo {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	user := current(r).User.ID
	p := page{Title: "Reading shelf connection", Kind: "reading-token"}
	if r.Method == http.MethodPost {
		var err error
		action := r.PostForm["action"]
		if len(action) != 1 {
			a.bad(w, r, "Choose a reading token action.")
			return
		}
		switch action[0] {
		case "create":
			// A token reads the shelf without a session, so issuing one asks
			// for the current password, as changing the password does.
			var confirmed bool
			if confirmed, err = a.Store.currentPasswordMatches(r.Context(), user, r.PostFormValue("current")); err == nil && !confirmed {
				a.bad(w, r, "Current password is incorrect")
				return
			}
			if err == nil {
				p.ReadingToken, err = a.Store.replaceReadingToken(r.Context(), user, newReadingTokenGrant())
			}
		case "revoke":
			_, err = a.Store.DB.ExecContext(r.Context(), "DELETE FROM reading_tokens WHERE user_id=?", user)
			p.Notice = "Reading token revoked."
		default:
			a.bad(w, r, "Choose a reading token action.")
			return
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
	}
	var scopes string
	var terms int
	err := a.Store.DB.QueryRowContext(r.Context(), "SELECT scopes,terms FROM reading_tokens WHERE user_id=?", user).Scan(&scopes, &terms)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		a.fail(w, r, err)
		return
	}
	p.ReadingTokenActive = err == nil
	switch grant, parseErr := TokenScopes.Parse(scopes); {
	case !p.ReadingTokenActive:
		// Without a token, the page says what a new one will be able to do.
		p.ReadingTokenScopes = newReadingTokenGrant().Scopes()
	case parseErr == nil:
		p.ReadingTokenScopes = approvedScopes(grant, terms)
		p.ReadingTokenOlder = terms < tokenTerms
	}
	// Otherwise the stored list names a scope this release does not know:
	// the page shows no permissions and the token is refused until replaced.
	a.render(w, r, p, http.StatusOK)
}

type shelfStory struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Source    string `json:"source"`
	Published int64  `json:"published"`
	Read      bool   `json:"read"`
}

type readingShelf struct {
	Shelf   string       `json:"shelf"`
	Stories []shelfStory `json:"stories"`
	More    bool         `json:"more"`
}

// sharedShelfAPI is the reading-shelf name for From your people.
const sharedShelfAPI = "shared"

// canReadOverTransport reports whether r came over TLS or from this machine.
func canReadOverTransport(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

// secureTransport reports whether nobody on the way could read a reading
// token sent with r: HTTPS, this machine, or a trusted proxy that says the
// visitor used HTTPS. With TIDINGS_HOME_HTTP it also allows the home network. A proxy's header counts only if every value in it is
// https, so one a visitor sent along with the proxy's own is refused.
func (a *App) secureTransport(r *http.Request) bool {
	if canReadOverTransport(r) || a.homeTransport(r) {
		return true
	}
	if !a.config.TrustedProxies.ForwardedHTTPS(r) {
		return false
	}
	for value := range strings.SplitSeq(strings.Join(r.Header.Values("X-Forwarded-Proto"), ","), ",") {
		if !strings.EqualFold(strings.TrimSpace(value), "https") {
			return false
		}
	}
	return true
}

// homeTransport reports whether r came over plain HTTP from the home network
// and TIDINGS_HOME_HTTP allows that. Both ends must be at home, so a proxy
// that brings in visitors from outside does not count.
func (a *App) homeTransport(r *http.Request) bool {
	plain := a.config.PlainHTTP
	return plain.AtHome() && plain.Allows(r.Host) && plain.AllowsIP(a.config.TrustedProxies.Client(r))
}

func readingShelfParameters(raw string) (string, int, error) {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return "", 0, err
	}
	for name, values := range query {
		if (name != "shelf" && name != "limit") || len(values) != 1 {
			return "", 0, errors.New("unknown or repeated reading shelf parameter")
		}
	}
	shelf := query.Get("shelf")
	if shelf != "unread" && shelf != "saved" && shelf != sharedShelfAPI {
		return "", 0, errors.New("choose the unread, saved or shared shelf")
	}
	limit := 8
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 12 {
			return "", 0, errors.New("choose a limit of 1 to 12 stories")
		}
	}
	return shelf, limit, nil
}

// apiReadingShelf serves one shelf to a reading token holding the read
// scope. serveTokenAPI and the scoped router have already checked the
// transport, the token and its scope.
func (a *App) apiReadingShelf(w http.ResponseWriter, r *http.Request) {
	user := tokenUser(r.Context())
	if user == 0 {
		// Unreachable through the router, which refuses requests without a
		// token; kept so the handler can never serve an anonymous shelf.
		http.Error(w, "A reading token is required.", http.StatusUnauthorized)
		return
	}
	shelf, limit, err := readingShelfParameters(r.URL.RawQuery)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var entries []Entry
	var more bool
	if shelf == sharedShelfAPI {
		// Read reports whether the reader has opened the shared story.
		entries, more, err = a.Store.sharedEntries(r.Context(), user, 0)
	} else {
		entries, more, err = a.Store.Entries(r.Context(), user, Filter{View: shelf})
	}
	if err != nil {
		http.Error(w, "Reading shelf unavailable.", http.StatusServiceUnavailable)
		return
	}
	result := readingShelf{Shelf: shelf, Stories: make([]shelfStory, 0, min(limit, len(entries))), More: more || len(entries) > limit}
	for _, entry := range entries[:min(limit, len(entries))] {
		title := shelfText(entry.Title, 240)
		if title == "" {
			title = "Untitled story"
		}
		result.Stories = append(result.Stories, shelfStory{
			ID: entry.ID, Title: title, Source: shelfText(entry.Source, 200), Published: entry.Published, Read: entry.Read,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func shelfText(raw string, limit int) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, plainText(raw, limit)))
}
