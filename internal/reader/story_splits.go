// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxStorySplits = 2000

var (
	errStorySplit      = errors.New("choose the story that does not belong and how far off it is")
	errStorySplitLimit = errors.New("you have separated as many stories as Tidings keeps, so put some back first")
)

// splitAnswers are the answers in forms and downloads, by their number.
var splitAnswers = []string{"", "related", "unrelated"}

type storySplit struct {
	ID, Entry            int64
	Title, Other, Answer string
	opening, other       string
}

// splitFrom says that owner took one of these stories out of its stack. A
// story taken out stands alone for them, whatever Tidings groups it with.
func splitFrom(owner, stories string) string {
	return `EXISTS(SELECT 1 FROM story_splits split WHERE split.user_id=` + owner + ` AND split.entry_id IN (` + stories + `))`
}

// storyGroupFor is the group of story e as one member has it, with
// story_variants joined as v. A story taken out gets a group of its own, which
// is negative since other stories may still use its ID.
func storyGroupFor(owner string) string {
	return `CASE WHEN ` + splitFrom(owner, "e.id") + ` THEN -e.id ELSE coalesce(v.anchor_id,e.id) END`
}

// stackedWith joins story e to each other story, peer, that a member sees it
// stacked with. Its values are the member twice, the story, and the member
// four times.
func stackedWith(uid int64) string {
	return `
 FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 JOIN entries peer ON peer.id<>e.id AND peer.id IN (` + relatedStoryIDs + `)
 LEFT JOIN states marker ON marker.entry_id=peer.id AND marker.user_id=?
 WHERE e.id=? AND ` + visible + ` AND ` + visibleStoryPeer + ` AND NOT ` + splitFrom(strconv.FormatInt(uid, 10), "e.id,peer.id")
}

// stackedStories are the other stories in a story's stack, newest first.
func (s *Store) stackedStories(ctx context.Context, uid, id int64) ([]StoryVersion, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT peer.id,peer.title,source.title`+strings.Replace(stackedWith(uid), "JOIN entries peer", "JOIN feeds source JOIN entries peer", 1)+`
 AND source.id=peer.feed_id ORDER BY peer.published DESC,peer.id DESC`, uid, uid, id, uid, uid, uid, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []StoryVersion
	for rows.Next() {
		var v StoryVersion
		if err := rows.Scan(&v.ID, &v.Title, &v.Source); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// separateForm is what the form to take a story out of a stack needs.
type separateForm struct {
	Entry
	CSRF, ReturnTo string
}

func newSeparateForm(csrf, returnTo string, e Entry) separateForm {
	return separateForm{e, csrf, returnTo}
}

func (s *Store) storySplits(ctx context.Context, uid int64) ([]storySplit, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,coalesce(entry_id,0),answer,title,opening,other_title,other_opening FROM story_splits WHERE user_id=? ORDER BY id DESC`, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []storySplit
	for rows.Next() {
		var f storySplit
		var answer int
		if err := rows.Scan(&f.ID, &f.Entry, &answer, &f.Title, &f.opening, &f.Other, &f.other); err != nil {
			return nil, err
		}
		f.Answer = splitAnswers[answer]
		out = append(out, f)
	}
	return out, rows.Err()
}

// splitStory takes a story out of its stack for one member. It becomes unread
// again, since reading the stack may have marked it.
func (s *Store) splitStory(ctx context.Context, uid, id int64, answer string, now time.Time) error {
	number := slices.Index(splitAnswers, answer)
	if number < 1 {
		return errStorySplit
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// The group's first story is what the others were matched with, so it
	// comes before the newest of the rest.
	result, err := tx.ExecContext(ctx, `INSERT INTO story_splits(user_id,entry_id,answer,title,opening,other_title,other_opening,created)
 SELECT ?,e.id,?,substr(e.title,1,2000),substr(e.body,1,1000),substr(peer.title,1,2000),substr(peer.body,1,1000),?`+stackedWith(uid)+`
 ORDER BY peer.id=`+storyAnchor+` DESC,peer.published DESC,peer.id DESC LIMIT 1`,
		uid, number, now.Unix(), uid, uid, id, uid, uid, uid, uid)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, sql.ErrNoRows)
	}
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM story_splits WHERE user_id=?`, uid).Scan(&total); err != nil {
		return err
	}
	if total > maxStorySplits {
		return errStorySplitLimit
	}
	if _, err := tx.ExecContext(ctx, `UPDATE states SET read=0 WHERE user_id=? AND entry_id=?`, uid, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) separateStory(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostForm.Get("entry"), 10, 64)
	if err != nil || id < 1 || len(r.PostForm["entry"]) != 1 || len(r.PostForm["answer"]) != 1 {
		a.bad(w, r, errStorySplit.Error())
		return
	}
	err = a.Store.splitStory(r.Context(), current(r).User.ID, id, r.PostForm.Get("answer"), time.Now())
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
	case errors.Is(err, errStorySplit), errors.Is(err, errStorySplitLimit):
		a.bad(w, r, err.Error())
	case err != nil:
		a.fail(w, r, err)
	default:
		target, err := url.Parse(back(r))
		if err != nil {
			target = &url.URL{Path: "/"}
		}
		http.Redirect(w, r, target.String(), http.StatusSeeOther)
	}
}

func (a *App) removeStorySplit(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	result, err := a.Store.DB.ExecContext(r.Context(), `DELETE FROM story_splits WHERE id=? AND user_id=?`, id, current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	http.Redirect(w, r, "/names/review?notice=undone#separated", http.StatusSeeOther)
}

// downloadStorySplits writes one pair a line, to tune the grouping with. The
// member decides whether anyone else sees the file.
func (a *App) downloadStorySplits(w http.ResponseWriter, r *http.Request) {
	splits, err := a.Store.storySplits(r.Context(), current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tidings-separated.jsonl"`)
	w.Header().Set("Cache-Control", "private, no-store")
	out := json.NewEncoder(w)
	out.SetEscapeHTML(false)
	for _, f := range slices.Backward(splits) {
		row := struct {
			Title     string `json:"title"`
			Body      string `json:"body"`
			With      string `json:"with_title"`
			WithBody  string `json:"with_body"`
			Different string `json:"answer"`
		}{f.Title, f.opening, f.Other, f.other, f.Answer}
		if err := out.Encode(row); err != nil {
			return
		}
	}
}
