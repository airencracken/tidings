// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func parseSourceMutes(raw string) ([]string, error) {
	if !utf8.ValidString(raw) || len(raw) > 4096 {
		return nil, errors.New("Enter up to 12 phrases of 80 characters each")
	}
	phrases := make([]string, 0)
	seen := make(map[string]bool)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		words := interestWords(line)
		if words == "" || utf8.RuneCountInString(line) > 80 || strings.ContainsFunc(line, unicode.IsControl) {
			return nil, errors.New("Enter a word or phrase of up to 80 characters on each line")
		}
		if !seen[words] {
			phrases = append(phrases, line)
			seen[words] = true
		}
	}
	if len(phrases) > 12 {
		return nil, errors.New("Mute up to 12 phrases per source")
	}
	return phrases, nil
}

func (s *Store) sourceMutes(ctx context.Context, user, feed int64) (string, []string, error) {
	var title, phrases string
	err := s.DB.QueryRowContext(ctx, `SELECT f.title,coalesce(m.phrases,'[]') FROM subscriptions sub
 JOIN feeds f ON f.id=sub.feed_id LEFT JOIN source_mutes m ON m.user_id=sub.user_id AND m.feed_id=sub.feed_id
 WHERE sub.user_id=? AND sub.feed_id=?`, user, feed).Scan(&title, &phrases)
	return title, decodeTopics(phrases), err
}

func (s *Store) saveSourceMutes(ctx context.Context, user, feed int64, phrases []string) error {
	value, err := json.Marshal(phrases)
	if err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, `INSERT INTO source_mutes(user_id,feed_id,phrases)
 SELECT user_id,feed_id,? FROM subscriptions WHERE user_id=? AND feed_id=?
 ON CONFLICT(user_id,feed_id) DO UPDATE SET phrases=excluded.phrases`, string(value), user, feed)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if n == 0 && err == nil {
		return sql.ErrNoRows
	}
	return err
}

func (a *App) sourceMutePage(w http.ResponseWriter, r *http.Request) {
	uid := current(r).User.ID
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		a.problem(w, r, http.StatusNotFound, "Source not found", nil)
		return
	}
	title, phrases, err := a.Store.sourceMutes(r.Context(), uid, id)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "Source not found", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p := page{Title: "Mute phrases", Kind: "source-mutes", MuteSource: Feed{ID: id, Title: title}, MutePhrases: strings.Join(phrases, "\n")}
	if r.URL.Query().Get("saved") == "1" {
		p.Notice = "Muted phrases saved."
	}
	if r.Method == http.MethodGet {
		a.render(w, r, p, http.StatusOK)
		return
	}
	if len(r.PostForm["phrases"]) != 1 {
		a.bad(w, r, "Enter the phrases in a single field")
		return
	}
	phrases, err = parseSourceMutes(r.PostForm.Get("phrases"))
	if err != nil {
		p.Error, p.MutePhrases = err.Error(), r.PostForm.Get("phrases")
		a.render(w, r, p, http.StatusBadRequest)
		return
	}
	if err := a.Store.saveSourceMutes(r.Context(), uid, id, phrases); errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "Source not found", nil)
		return
	} else if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/sources/%d/mutes?saved=1", id), http.StatusSeeOther)
}
