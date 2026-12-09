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
		return nil, errors.New("Use up to 12 phrases per field")
	}
	return phrases, nil
}

const sourceReviewView = "unclear"

const outsideSourceKeeps = `EXISTS (SELECT 1 FROM source_keeps rule
 WHERE rule.user_id=? AND rule.feed_id=e.feed_id AND rule.phrases<>'[]'
 AND NOT tidings_story_muted(e.title,` + sourceKeepFields + `,rule.phrases))`

const sourceKeepFields = `json_insert(` + entryTopics + `,'$[#]',e.body)`

type sourceRulePreview struct {
	ID            int64
	Title, Result string
}

func (s *Store) sourceRules(ctx context.Context, user, feed int64) (string, []string, []string, error) {
	var title, mutes, keeps string
	err := s.DB.QueryRowContext(ctx, `SELECT f.title,coalesce(m.phrases,'[]'),coalesce(k.phrases,'[]') FROM subscriptions sub
 JOIN feeds f ON f.id=sub.feed_id LEFT JOIN source_mutes m ON m.user_id=sub.user_id AND m.feed_id=sub.feed_id
 LEFT JOIN source_keeps k ON k.user_id=sub.user_id AND k.feed_id=sub.feed_id
 WHERE sub.user_id=? AND sub.feed_id=?`, user, feed).Scan(&title, &mutes, &keeps)
	return title, decodeTopics(mutes), decodeTopics(keeps), err
}

func (s *Store) saveSourceRules(ctx context.Context, user, feed int64, mutes, keeps []string) error {
	hidden, err := json.Marshal(mutes)
	if err != nil {
		return err
	}
	wanted, err := json.Marshal(keeps)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO source_mutes(user_id,feed_id,phrases)
 SELECT user_id,feed_id,? FROM subscriptions WHERE user_id=? AND feed_id=?
 ON CONFLICT(user_id,feed_id) DO UPDATE SET phrases=excluded.phrases`, string(hidden), user, feed)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	if keeps != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO source_keeps(user_id,feed_id,phrases) VALUES(?,?,?)
 ON CONFLICT(user_id,feed_id) DO UPDATE SET phrases=excluded.phrases`, user, feed, string(wanted)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) previewSourceRules(ctx context.Context, user, feed int64, mutes, keeps []string) ([]sourceRulePreview, error) {
	hidden, _ := json.Marshal(mutes)
	wanted, _ := json.Marshal(keeps)
	rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.title,CASE
   WHEN tidings_story_muted(e.title,json_array(e.body),?) THEN 'Hidden'
   WHEN ? AND NOT tidings_story_muted(e.title,`+sourceKeepFields+`,?) THEN 'Unclear'
   ELSE 'Shown' END
 FROM entries e JOIN subscriptions sub ON sub.feed_id=e.feed_id AND sub.user_id=?
 WHERE e.feed_id=? AND (e.import_owner IS NULL OR e.import_owner=?)
 ORDER BY e.published DESC,e.id DESC LIMIT 12`, string(hidden), len(keeps) > 0, string(wanted), user, feed, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	previews := make([]sourceRulePreview, 0, 12)
	for rows.Next() {
		var row sourceRulePreview
		if err := rows.Scan(&row.ID, &row.Title, &row.Result); err != nil {
			return nil, err
		}
		previews = append(previews, row)
	}
	return previews, rows.Err()
}

func (a *App) sourceMutePage(w http.ResponseWriter, r *http.Request) {
	uid := current(r).User.ID
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		a.problem(w, r, http.StatusNotFound, "Source not found", nil)
		return
	}
	title, mutes, keeps, err := a.Store.sourceRules(r.Context(), uid, id)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "Source not found", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p := page{Title: "Source rules", Kind: "source-mutes", MuteSource: Feed{ID: id, Title: title},
		MutePhrases: strings.Join(mutes, "\n"), KeepPhrases: strings.Join(keeps, "\n")}
	if r.URL.Query().Get("saved") == "1" {
		p.Notice = "Muted phrases saved."
		if len(keeps) != 0 {
			p.Notice = "Source rules saved."
		}
	}
	if r.Method == http.MethodGet {
		a.render(w, r, p, http.StatusOK)
		return
	}
	if len(r.PostForm["phrases"]) != 1 || len(r.PostForm["keep"]) > 1 {
		a.bad(w, r, "Enter the phrases in their respective fields")
		return
	}
	p.MutePhrases = r.PostForm.Get("phrases")
	mutes, err = parseSourceMutes(p.MutePhrases)
	if err == nil {
		if r.PostForm.Has("keep") {
			p.KeepPhrases = r.PostForm.Get("keep")
			keeps, err = parseSourceMutes(p.KeepPhrases)
		} else if r.PostForm.Get("action") != "preview" {
			keeps = nil
		}
	}
	if err != nil {
		p.Error = err.Error()
		a.render(w, r, p, http.StatusBadRequest)
		return
	}
	if r.PostForm.Get("action") == "preview" {
		p.RulePreview, err = a.Store.previewSourceRules(r.Context(), uid, id, mutes, keeps)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		a.render(w, r, p, http.StatusOK)
		return
	}
	if err := a.Store.saveSourceRules(r.Context(), uid, id, mutes, keeps); errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "Source not found", nil)
		return
	} else if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/sources/%d/mutes?saved=1", id), http.StatusSeeOther)
}
