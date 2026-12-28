// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/airencracken/comfylib/apiscope"
	"github.com/airencracken/comfylib/plaintext"
)

// GET /api/v1/for-you lists stories other members sent the token's owner
// that the owner has not opened or dismissed, with who sent each and their
// note, for Overlook's Today page. It reads what From your people shows and
// changes nothing. After forYouAge a story waits only on that shelf.
const (
	forYouDefault = 10
	forYouMax     = 20
	forYouAge     = 14 * 24 * time.Hour
	forYouText    = 280
)

// Reading tokens issued before senders and notes could be read, and stories
// searched, were approved for titles, sources and dates only. reading_tokens.terms keeps which wording
// a member approved, so those tokens go on reading what they did and nothing
// more until the member connects again or makes a new one.
const (
	tokenTermsShelves = 1
	tokenTerms        = 2
)

// shelvesOnly is what a token with tokenTermsShelves was approved for.
const shelvesOnly = "See the titles, sources and dates on your Unread, Saved and From your people shelves. Cannot change anything."

// forYouItem has the same shape in every Comfyware app that serves this
// route. It carries IDs, not addresses: the caller knows where Tidings is.
type forYouItem struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
	// Page is the story that was sent.
	Page  int64     `json:"page_id"`
	From  string    `json:"from"`
	Text  string    `json:"text"`
	About string    `json:"about"`
	At    time.Time `json:"at"`
}

type forYouPage struct {
	Items []forYouItem `json:"items"`
	More  bool         `json:"more"`
}

func (s *Store) forYou(ctx context.Context, user int64, limit int, now time.Time) (forYouPage, error) {
	page := forYouPage{Items: []forYouItem{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT ss.id,ss.entry_id,sender.username,ss.note,e.title,ss.sent
 FROM shared_stories ss JOIN entries e ON e.id=ss.entry_id JOIN users sender ON sender.id=ss.sender_id
 WHERE ss.recipient_id=? AND ss.dismissed=0 AND ss.opened IS NULL AND ss.sent>=?
 AND sender.suspended=0 AND sender.join_nonce IS NULL
 ORDER BY ss.sent DESC,ss.id DESC LIMIT ?`, user, now.Add(-forYouAge).Unix(), limit+1)
	if err != nil {
		return page, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		item := forYouItem{Kind: "story"}
		var note, title string
		var sent int64
		if err := rows.Scan(&item.ID, &item.Page, &item.From, &note, &title, &sent); err != nil {
			return page, err
		}
		// A note is plain text already, so an angle bracket in it stays.
		item.Text, item.About, item.At = noteText(note, forYouText), shelfText(title, 240), time.Unix(sent, 0).UTC()
		if item.About == "" {
			item.About = "Untitled story"
		}
		page.Items = append(page.Items, item)
	}
	if page.More = len(page.Items) > limit; page.More {
		page.Items = page.Items[:limit]
	}
	return page, rows.Err()
}

// noteText is a member's note as one line of at most limit characters.
func noteText(note string, limit int) string {
	line := plaintext.Line(note, len(note))
	if utf8.RuneCountInString(line) <= limit {
		return line
	}
	return plaintext.Line(line, limit-1) + "…"
}

func forYouLimit(raw string) (int, error) {
	query, err := url.ParseQuery(raw)
	if err != nil || len(query) > 1 || (len(query) == 1 && len(query["limit"]) != 1) {
		return 0, errors.New("give a limit once, and nothing else")
	}
	if !query.Has("limit") {
		return forYouDefault, nil
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 || limit > forYouMax || strconv.Itoa(limit) != query.Get("limit") {
		return 0, errors.New("choose a limit of 1 to 20 stories")
	}
	return limit, nil
}

// approvedTerms refuses a token whose owner approved only the shelves.
func (a *App) approvedTerms(w http.ResponseWriter, r *http.Request, user int64) bool {
	// A member has one token, so theirs is the one this request presented.
	var terms int
	if err := a.Store.DB.QueryRowContext(r.Context(), "SELECT terms FROM reading_tokens WHERE user_id=?", user).Scan(&terms); err != nil {
		http.Error(w, "Reading shelf unavailable.", http.StatusServiceUnavailable)
		return false
	}
	if terms < tokenTerms {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{ // the client went away; nothing to do
			"error":   "approval_needed",
			"message": "This reading token was made before it could show the stories people send each other, or search. Connect again, or create a new token, to allow that.",
		})
		return false
	}
	return true
}

// apiForYou serves a reading token holding the read scope whose owner
// approved the wording that covers senders and notes.
func (a *App) apiForYou(w http.ResponseWriter, r *http.Request) {
	user := tokenUser(r.Context())
	if user == 0 {
		// Unreachable through the router, as in apiReadingShelf.
		http.Error(w, "A reading token is required.", http.StatusUnauthorized)
		return
	}
	limit, err := forYouLimit(r.URL.RawQuery)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !a.approvedTerms(w, r, user) {
		return
	}
	page, err := a.Store.forYou(r.Context(), user, limit, time.Now())
	if err != nil {
		http.Error(w, "Reading shelf unavailable.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page) // the client went away; nothing to do
}

// approvedScopes is what a token holding grant under terms may do, in the
// words its owner approved.
func approvedScopes(grant apiscope.Grant, terms int) []apiscope.Scope {
	scopes := grant.Scopes()
	for i := range scopes {
		if scopes[i].Name == ScopeRead && terms < tokenTerms {
			scopes[i].Description = shelvesOnly
		}
	}
	return scopes
}
