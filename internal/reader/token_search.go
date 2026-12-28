// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/airencracken/comfylib/plaintext"
)

// searchItem is one story in GET /api/v1/search, which has the same shape in
// every Comfyware app that serves it. It carries IDs, not addresses: the
// caller knows where Tidings is.
type searchItem struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
	Page int64  `json:"page_id"`
	// From is the source the story came from.
	From  string    `json:"from"`
	Text  string    `json:"text"`
	About string    `json:"about"`
	At    time.Time `json:"at"`
}

type searchItems struct {
	Items []searchItem `json:"items"`
	More  bool         `json:"more"`
}

// passage is the part of text around the first match of word, as one line of
// at most limit characters, with an ellipsis wherever something was left out.
func passage(text, word string, limit int) string {
	const before = 60
	line := plaintext.Line(text, len(text))
	runes := []rune(line)
	if len(runes) <= limit {
		return line
	}
	// Lowering a letter can change its bytes but never how many letters there are.
	head, _, found := strings.Cut(strings.ToLower(line), strings.ToLower(word))
	start := len([]rune(head)) - before
	if !found || start <= 0 {
		return noteText(line, limit)
	}
	return "…" + noteText(string(runes[start:]), limit-1)
}

func searchParameters(raw string) (string, int, error) {
	values, err := url.ParseQuery(raw)
	if err != nil || len(values["q"]) != 1 {
		return "", 0, errors.New("give one search, as q")
	}
	query := strings.TrimSpace(values.Get("q"))
	values.Del("q")
	limit, err := forYouLimit(values.Encode())
	if err != nil {
		return "", 0, errors.New("give a search and a limit of 1 to 20 stories, once each, and nothing else")
	}
	// The same bounds as the search page.
	if query == "" || len(query) > 300 {
		return "", 0, errors.New("search for up to 300 bytes of text")
	}
	return query, limit, validateStoryQuery(query)
}

// apiSearch finds what the token's owner would find on the story search page,
// newest first. It marks nothing, and what was asked is never logged.
func (a *App) apiSearch(w http.ResponseWriter, r *http.Request) {
	user := tokenUser(r.Context())
	if user == 0 {
		// Unreachable through the router, as in apiReadingShelf.
		http.Error(w, "A reading token is required.", http.StatusUnauthorized)
		return
	}
	query, limit, err := searchParameters(r.URL.RawQuery)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !a.approvedTerms(w, r, user) {
		return
	}
	entries, more, err := a.Store.Entries(r.Context(), user, Filter{View: storySearchView, Query: query})
	if err != nil {
		http.Error(w, "Search unavailable.", http.StatusServiceUnavailable)
		return
	}
	page := searchItems{Items: []searchItem{}, More: more || len(entries) > limit}
	word := strings.Fields(query)[0]
	for _, e := range entries[:min(limit, len(entries))] {
		item := searchItem{Kind: "story", ID: e.ID, Page: e.ID, From: shelfText(e.Source, 120), Text: passage(e.Body, word, forYouText),
			About: shelfText(e.Title, 240), At: time.Unix(e.Published, 0).UTC()}
		if item.About == "" {
			item.About = "Untitled story"
		}
		page.Items = append(page.Items, item)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page) // the client went away; nothing to do
}
