// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/airencracken/comfylib/connect"
	"github.com/airencracken/comfylib/token"
	"github.com/airencracken/comfylib/ui"
)

// signedInPath is where every sign-in finishes, with or without a second
// factor: twofactor takes one fixed address. It leads on to the approval page
// or the reading table.
const signedInPath = "/signed-in"

func (a *App) newConnect() (*connect.Provider, error) {
	return connect.NewProvider(connect.Config{
		App:    "tidings",
		Scopes: newReadingTokenGrant().Scopes(),
		Member: a.connectMember,
		CSRF: func(r *http.Request) (string, string) {
			return "csrf", formToken(a.sessionCookie(r))
		},
		CheckCSRF: func(r *http.Request) bool {
			return token.Equal(r.PostFormValue("csrf"), formToken(a.sessionCookie(r)))
		},
		Prompt:    a.connectPrompt,
		Confirm:   a.connectConfirm,
		Mint:      a.Store.connectReadingToken,
		Stamp:     a.Store.readingTokenStamp,
		End:       a.Store.endReadingToken,
		SignIn:    "/login",
		Cookie:    "tidings",
		Secure:    func(*http.Request) bool { return a.config.SecureCookies },
		PlainHTTP: a.config.PlainHTTP,
		Page: connect.Page{
			Stylesheets: []string{"/static/style.css", "/static/comfyware/palettes.css", "/static/comfyware/components.css"},
			Palette: func(r *http.Request) ui.Palette {
				palette, err := a.Store.SitePalette(r.Context())
				if err != nil {
					slog.WarnContext(r.Context(), "read site palette", "error", err)
				}
				return palette
			},
		},
	})
}

// serveConnect runs the approval page and the two server-to-server routes.
// Those carry a code or a reading token, so they keep the reading-shelf API's
// rule about secure connections.
func (a *App) serveConnect(w http.ResponseWriter, r *http.Request) {
	carriesToken := r.URL.Path == connect.TokenPath || r.URL.Path == connect.EndPath
	if carriesToken && !a.secureTransport(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{ // the client went away; nothing to do
			"error": "insecure_transport", "message": "Tidings needs a secure connection to connect a reading shelf.",
		})
		return
	}
	http.NewCrossOriginProtection().Handler(a.activityHandler).ServeHTTP(w, r)
}

func (a *App) signedIn(w http.ResponseWriter, r *http.Request) {
	target := a.connect.AfterSignIn(r, "")
	if target == "" {
		target = a.afterSignIn(w, r)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *App) sessionCookie(r *http.Request) string {
	c, err := r.Cookie(a.cookieName())
	if err != nil {
		return ""
	}
	return c.Value
}

func (a *App) connectMember(r *http.Request) (connect.Member, bool) {
	u, err := a.Store.Session(r.Context(), a.sessionCookie(r))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.ErrorContext(r.Context(), "read session for a connection", "error", err)
		}
		return connect.Member{}, false
	}
	return connect.Member{ID: u.ID, Name: u.Username}, true
}

func (a *App) connectPrompt(r *http.Request, m connect.Member) (connect.Prompt, error) {
	if a.config.Demo {
		return connect.Prompt{Blocked: "This demo cannot be connected to other apps."}, nil
	}
	if !a.secureTransport(r) {
		blocked := "Tidings cannot tell that this connection is secure, so it cannot be connected. Whoever runs Tidings needs to serve it over HTTPS and list its proxy in TIDINGS_TRUSTED_PROXIES."
		if advice := connect.HomeAdvice("tidings", r.Host); advice != "" {
			blocked += " On a home network, " + advice + " allows it without encryption."
		}
		return connect.Prompt{Blocked: blocked}, nil
	}
	prompt := connect.Prompt{Password: true}
	var active bool
	err := a.Store.DB.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM reading_tokens WHERE user_id=?)", m.ID).Scan(&active)
	if active {
		prompt.Notice = "You already have a reading token, and Tidings keeps one per account. Allowing this replaces it, so anything else using the current token will stop working."
	}
	return prompt, err
}

func (a *App) connectConfirm(r *http.Request, m connect.Member, password string) error {
	confirmed, err := a.Store.currentPasswordMatches(r.Context(), m.ID, password)
	if err == nil && !confirmed {
		return connect.Problem("Current password is incorrect.")
	}
	return err
}

// connectReadingToken replaces the member's reading token for a connection.
// A member has one token and it has no name, so the label is not kept.
func (s *Store) connectReadingToken(ctx context.Context, user int64, _ string) (string, string, error) {
	raw, err := s.replaceReadingToken(ctx, user, newReadingTokenGrant())
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", connect.Problem("This Tidings account can no longer sign in.")
	}
	if err != nil {
		return "", "", err
	}
	var username string
	err = s.DB.QueryRowContext(ctx, "SELECT username FROM users WHERE id=?", user).Scan(&username)
	return username, raw, err
}

// readingTokenStamp changes with the password and with suspension, the two
// changes that revoke a member's reading token.
func (s *Store) readingTokenStamp(ctx context.Context, user int64) (string, error) {
	var credentials string
	err := s.DB.QueryRowContext(ctx, "SELECT password||':'||suspended FROM users WHERE id=?", user).Scan(&credentials)
	return token.Hash(credentials), err
}

// endReadingToken deletes the reading token it is given, if there is one.
func (s *Store) endReadingToken(ctx context.Context, raw string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM reading_tokens WHERE digest=?", token.Hash(raw))
	return err
}
