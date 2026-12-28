// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/airencracken/comfylib/apiscope"
	"github.com/airencracken/comfylib/token"
)

// ScopeRead covers the titles, sources, dates and read markers on a member's
// Unread, Saved and From your people shelves, and,
// for a token approved under tokenTerms, who sent them a story and the note
// with it, what they sent, and searching the stories they can open.
// Every reading token issued so far holds exactly this scope.
const ScopeRead = "read"

// TokenScopes is what a reading token may do, with the wording the reading
// shelf connection page shows. Reading tokens exist so Overlook can show a
// shelf, so only reading is declared; the stored list leaves room for more.
var TokenScopes = apiscope.MustDeclare(
	apiscope.Scope{Name: ScopeRead, Label: "Read shelves",
		Description: "See the titles, sources and dates on your Unread, Saved and From your people shelves, which stories you have opened, who sent you a story with their note, and the stories you sent, to whom and with what note. Search every story you can open, saved, skipped and read ones too, and see its title, source, date and the words around the match, and see how a story you sent or were sent begins. Cannot change anything."},
)

// readingTokenPrefix starts every reading token, followed by 64 hex digits.
const readingTokenPrefix = "tds_"

// readingRealm names Tidings in the WWW-Authenticate challenge. Overlook and
// scripts have seen this wording since reading tokens were introduced.
const readingRealm = "Tidings reading shelf"

// readingTokenShape reports whether raw could be a reading token Tidings
// issued: "tds_" and 64 hex digits. Anything else is never looked up.
func readingTokenShape(raw string) bool {
	digits, prefixed := strings.CutPrefix(raw, readingTokenPrefix)
	if !prefixed || len(digits) != 64 {
		return false
	}
	_, err := hex.DecodeString(digits)
	return err == nil
}

// readingBearer reads a reading token from Authorization: Bearer.
var readingBearer = apiscope.Bearer{Shape: readingTokenShape}

type tokenUserKey struct{}

// tokenUser returns the member a reading token authenticated, or 0.
func tokenUser(ctx context.Context) int64 {
	user, _ := ctx.Value(tokenUserKey{}).(int64)
	return user
}

// apiRoutes registers every token-authenticated API route with the scope it
// needs. A route that is not registered here is not reachable with a token.
func (a *App) apiRoutes() *apiscope.Router {
	api := &apiscope.Router{
		Set:    TokenScopes,
		Prefix: "/api/v1/",
		Realm:  readingRealm,
		Bearer: readingBearer,
		Refuse: refuseReadingToken,
	}
	api.HandleFunc("GET /api/v1/reading-shelf", ScopeRead, a.apiReadingShelf)
	api.HandleFunc("GET /api/v1/for-you", ScopeRead, a.apiForYou)
	api.HandleFunc("GET /api/v1/search", ScopeRead, a.apiSearch)
	api.HandleFunc("GET /api/v1/shared", ScopeRead, a.apiShared)
	// tokenPaths answers whether a request belongs to the token API at all,
	// whatever its method, so a wrong method still gets the router's 405.
	a.tokenPaths = http.NewServeMux()
	for _, route := range api.Routes() {
		a.tokenPaths.Handle(route.Path, http.NotFoundHandler())
	}
	return api
}

// isTokenRoute reports whether r is for a path the token API serves.
func (a *App) isTokenRoute(r *http.Request) bool {
	_, pattern := a.tokenPaths.Handler(r)
	return pattern != ""
}

// refuseReadingToken writes a refusal in Tidings' words. The router has
// already set WWW-Authenticate and Cache-Control.
func refuseReadingToken(w http.ResponseWriter, _ *http.Request, refusal apiscope.Refusal) {
	message := "A reading token is required."
	switch refusal.Code {
	case "invalid_token":
		message = "That reading token was not recognized. It may have been replaced or revoked."
	case "insufficient_scope":
		label := refusal.Scope
		if scope, ok := TokenScopes.Lookup(refusal.Scope); ok {
			label = scope.Label
		}
		message = fmt.Sprintf("This reading token does not allow that. It needs the %q permission (scope %q); create a token that includes it.", label, refusal.Scope)
	}
	http.Error(w, message, refusal.Status)
}

// serveTokenAPI authenticates a reading token and hands the request to the
// scoped router, which refuses it unless the token holds the route's scope.
// secureTransport says where tokens are accepted from.
func (a *App) serveTokenAPI(w http.ResponseWriter, r *http.Request) {
	if !a.secureTransport(r) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "Use a secure connection for the reading shelf.", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	if !a.config.Demo {
		user, grant, err := a.authenticateReadingToken(r)
		if err != nil {
			http.Error(w, "Reading shelf unavailable.", http.StatusServiceUnavailable)
			return
		}
		if user != 0 {
			ctx = apiscope.WithGrant(context.WithValue(ctx, tokenUserKey{}, user), grant)
		}
	}
	a.api.ServeHTTP(w, r.WithContext(ctx))
}

// authenticateReadingToken returns the member and scopes of the presented
// reading token, or 0 when there is no usable token. Only a database failure
// is an error. A stored scope list this release cannot read fails closed.
func (a *App) authenticateReadingToken(r *http.Request) (int64, apiscope.Grant, error) {
	raw, err := readingBearer.Token(r)
	if err != nil {
		return 0, apiscope.Grant{}, nil
	}
	var user int64
	var scopes string
	err = a.Store.DB.QueryRowContext(r.Context(), `SELECT u.id,t.scopes FROM reading_tokens t JOIN users u ON u.id=t.user_id
 WHERE t.digest=? AND u.suspended=0 AND u.join_nonce IS NULL`, token.Hash(raw)).Scan(&user, &scopes)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, apiscope.Grant{}, nil
	}
	if err != nil {
		return 0, apiscope.Grant{}, err
	}
	grant, err := TokenScopes.Parse(scopes)
	if err != nil {
		slog.ErrorContext(r.Context(), "reading token has unreadable scopes", "user", user, "error", err)
		return 0, apiscope.Grant{}, nil
	}
	return user, grant, nil
}
