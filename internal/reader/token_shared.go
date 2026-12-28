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
)

const (
	sharedMax     = 20
	sharedNote    = 500
	sharedExcerpt = 400
	// sharedSpan leaves room for a week in which the clocks change.
	sharedSpan = 8 * 24 * time.Hour
)

// sharedItem is one story in GET /api/v1/shared. Comfyware apps that serve
// this route share its shape, and it carries IDs, not addresses.
type sharedItem struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
	Page int64  `json:"page_id"`
	From string `json:"from"`
	// To names who the token's owner sent it to, when they are From.
	To []string `json:"to,omitempty"`
	// Text is the note that came with the story, and Excerpt how it begins.
	Text    string `json:"text"`
	Excerpt string `json:"excerpt"`
	About   string `json:"about"`
	// Group is the story's source.
	Group string    `json:"group"`
	At    time.Time `json:"at"`
}

type sharedItems struct {
	Items []sharedItem `json:"items"`
	More  bool         `json:"more"`
}

// sharedWindow reads which stretch of time to look at. The caller names both ends,
// so what a week is stays its business.
func sharedWindow(raw string) (from, until time.Time, limit int, ok bool) {
	values, err := url.ParseQuery(raw)
	if err != nil || len(values["from"]) != 1 || len(values["until"]) != 1 || len(values["limit"]) > 1 {
		return from, until, 0, false
	}
	from, fromErr := time.Parse(time.RFC3339, values.Get("from"))
	until, untilErr := time.Parse(time.RFC3339, values.Get("until"))
	limit = sharedMax
	if values.Has("limit") {
		limit, err = strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > sharedMax || strconv.Itoa(limit) != values.Get("limit") {
			return from, until, 0, false
		}
	}
	values.Del("from")
	values.Del("until")
	values.Del("limit")
	ok = errors.Join(fromErr, untilErr) == nil && len(values) == 0 && from.Year() >= 2000 && until.Year() < 10000 &&
		until.After(from) && until.Sub(from) <= sharedSpan
	return from, until, limit, ok
}

// sharedBetween lists the stories user sent, or was sent, from from up to
// until. A story sent to several people at once is one item. It leaves out
// what user dismissed or can no longer open, and never says what anybody
// opened, read or saved.
func (s *Store) sharedBetween(ctx context.Context, user int64, from, until time.Time, limit int) (sharedItems, error) {
	page := sharedItems{Items: []sharedItem{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT min(ss.id),ss.entry_id,sender.username,ss.sender_id=st_reader.id,json_group_array(recipient.username),
 ss.note,e.title,e.body,`+storySource+`,max(ss.sent)
 FROM shared_stories ss JOIN users st_reader ON st_reader.id=?
 JOIN entries e ON e.id=ss.entry_id JOIN feeds f ON f.id=e.feed_id
 JOIN users sender ON sender.id=ss.sender_id JOIN users recipient ON recipient.id=ss.recipient_id
 LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=st_reader.id
 WHERE (ss.sender_id=st_reader.id OR (ss.recipient_id=st_reader.id AND ss.dismissed=0 AND sender.suspended=0 AND sender.join_nonce IS NULL))
 AND ss.sent>=? AND ss.sent<? AND `+readableStory+`
 GROUP BY ss.sender_id,ss.entry_id,ss.note ORDER BY max(ss.sent) DESC,min(ss.id) DESC LIMIT ?`,
		user, from.Unix(), until.Unix(), user, user, user, limit+1)
	if err != nil {
		return page, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		item := sharedItem{Kind: "story"}
		var mine bool
		var recipients, note, title, body, source string
		var sent int64
		if err := rows.Scan(&item.ID, &item.Page, &item.From, &mine, &recipients, &note, &title, &body, &source, &sent); err != nil {
			return page, err
		}
		if mine {
			if err := json.Unmarshal([]byte(recipients), &item.To); err != nil {
				return page, err
			}
		}
		item.Text, item.Excerpt, item.About = noteText(note, sharedNote), noteText(body, sharedExcerpt), shelfText(title, 240)
		item.Group, item.At = shelfText(source, 120), time.Unix(sent, 0).UTC()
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

// apiShared lists what people sent each other, for Overlook's Sunday paper.
// Reading it marks nothing as opened.
func (a *App) apiShared(w http.ResponseWriter, r *http.Request) {
	user := tokenUser(r.Context())
	if user == 0 {
		// Unreachable through the router, as in apiReadingShelf.
		http.Error(w, "A reading token is required.", http.StatusUnauthorized)
		return
	}
	from, until, limit, ok := sharedWindow(r.URL.RawQuery)
	if !ok {
		http.Error(w, "Give from and until as times such as 2026-12-20T08:00:00Z, at most 8 days apart, and optionally a limit from 1 to 20.", http.StatusBadRequest)
		return
	}
	if !a.approvedTerms(w, r, user) {
		return
	}
	page, err := a.Store.sharedBetween(r.Context(), user, from, until, limit)
	if err != nil {
		http.Error(w, "Shared stories unavailable.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page) // the client went away; nothing to do
}
