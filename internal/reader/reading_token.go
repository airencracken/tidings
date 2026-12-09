// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/airencracken/comfylib/token"
)

func (s *Store) replaceReadingToken(ctx context.Context, user int64) (string, error) {
	raw, _ := token.New()
	raw = "tds_" + raw
	report, err := s.DB.ExecContext(ctx, `INSERT INTO reading_tokens(user_id,digest)
 SELECT id,? FROM users WHERE id=? AND suspended=0
 ON CONFLICT(user_id) DO UPDATE SET digest=excluded.digest`, token.Hash(raw), user)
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
			p.ReadingToken, err = a.Store.replaceReadingToken(r.Context(), user)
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
	if err := a.Store.DB.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM reading_tokens WHERE user_id=?)", user).Scan(&p.ReadingTokenActive); err != nil {
		a.fail(w, r, err)
		return
	}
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

func readingBearer(r *http.Request) string {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return ""
	}
	scheme, raw, ok := strings.Cut(headers[0], " ")
	digits, prefixed := strings.CutPrefix(raw, "tds_")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !prefixed || len(digits) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(digits); err != nil {
		return ""
	}
	return raw
}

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

func (a *App) apiReadingShelf(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
		return
	}
	if !canReadOverTransport(r) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "Use a secure connection for the reading shelf.", http.StatusForbidden)
		return
	}
	raw := readingBearer(r)
	var user int64
	if raw != "" {
		err := a.Store.DB.QueryRowContext(r.Context(), `SELECT u.id FROM reading_tokens t JOIN users u ON u.id=t.user_id
 WHERE t.digest=? AND u.suspended=0`, token.Hash(raw)).Scan(&user)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Reading shelf unavailable.", http.StatusServiceUnavailable)
			return
		}
	}
	if user == 0 || a.config.Demo {
		w.Header().Set("WWW-Authenticate", `Bearer realm="Tidings reading shelf"`)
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
