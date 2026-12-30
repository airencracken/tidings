// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/tidings/internal/topics"
)

const (
	maxFixedTopics = 3
	maxTopicFixes  = 2000
	topicOpening   = 1200
	// oldTopicStories is how many earlier stories Tidings reads for topics at
	// a time, and oldTopicBatch how many of them it saves together.
	oldTopicStories = 5000
	oldTopicBatch   = 250
)

var (
	errTopicFix      = errors.New("choose up to three topics from the list")
	errTopicFixLimit = errors.New("you have corrected as many stories as Tidings keeps, so undo some first")
	errTopicsGiven   = errors.New("this story’s topics come from its publisher")
)

// topicsFor are a story's topics as one member has them: what they say comes
// first, then the publisher, then Tidings' own guess.
func topicsFor(uid int64) string {
	return `coalesce((SELECT labels FROM topic_fixes WHERE entry_id=e.id AND user_id=` + strconv.FormatInt(uid, 10) + `),` + entryTopics + `)`
}

// topicsBy says where topicsFor come from: "you", "guess", or "" for the
// publisher.
func topicsBy(uid int64) string {
	return `CASE WHEN EXISTS(SELECT 1 FROM topic_fixes WHERE entry_id=e.id AND user_id=` + strconv.FormatInt(uid, 10) + `) THEN 'you'
 WHEN EXISTS(SELECT 1 FROM story_topics WHERE entry_id=e.id) THEN '' ELSE 'guess' END`
}

// mutingTopics are the topics that may hide a story from member m.uid. A
// guess has to be all but certain.
func mutingTopics(story string) string {
	return `coalesce((SELECT labels FROM topic_fixes WHERE entry_id=` + story + `.id AND user_id=m.uid),
   (SELECT labels FROM story_topics WHERE entry_id=` + story + `.id),(SELECT sure FROM guessed_topics WHERE entry_id=` + story + `.id),'[]')`
}

func topicJSON(labels []string) string {
	if len(labels) == 0 {
		return "[]"
	}
	out, _ := json.Marshal(labels)
	return string(out)
}

const saveGuess = `INSERT INTO guessed_topics(entry_id,labels,sure,net) SELECT id,?,?,? FROM entries e
WHERE id=? AND NOT EXISTS(SELECT 1 FROM story_topics WHERE entry_id=e.id)
ON CONFLICT(entry_id) DO UPDATE SET labels=excluded.labels,sure=excluded.sure,net=excluded.net
WHERE labels<>excluded.labels OR sure<>excluded.sure OR net<>excluded.net`

// guessStoryTopics works out what a story without a publisher's topics is
// about. Publishers know better, so theirs end the guess.
func guessStoryTopics(ctx context.Context, tx *sql.Tx, id int64, e Entry) error {
	if len(e.Topics) > 0 {
		_, err := tx.ExecContext(ctx, `DELETE FROM guessed_topics WHERE entry_id=?`, id)
		return err
	}
	net, err := topics.Default()
	if err != nil {
		return err
	}
	likely, sure := net.Judged(e.Title, e.Body)
	_, err = tx.ExecContext(ctx, saveGuess, topicJSON(likely), topicJSON(sure), topics.Version, id)
	return err
}

// guessOldTopics reads stories from before Tidings guessed topics, or that an
// earlier net read, the newest first.
func (a *App) guessOldTopics(ctx context.Context) {
	for range oldTopicStories / oldTopicBatch {
		n, err := a.Store.guessTopicBatch(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.WarnContext(ctx, "work out story topics", "error", err)
			}
			return
		}
		if n < oldTopicBatch {
			return
		}
	}
}

func (s *Store) guessTopicBatch(ctx context.Context) (int, error) {
	net, err := topics.Default()
	if err != nil {
		return 0, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.title,substr(e.body,1,?) FROM entries e
WHERE NOT EXISTS(SELECT 1 FROM story_topics WHERE entry_id=e.id) AND NOT EXISTS(SELECT 1 FROM guessed_topics WHERE entry_id=e.id AND net=?)
ORDER BY e.id DESC LIMIT ?`, topicOpening, topics.Version, oldTopicBatch)
	if err != nil {
		return 0, err
	}
	var stories []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.Title, &e.Body); err != nil {
			_ = rows.Close()
			return 0, err
		}
		stories = append(stories, e)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(stories) == 0 {
		return 0, err
	}
	type guess struct{ likely, sure string }
	guesses := make([]guess, len(stories))
	for i, e := range stories {
		likely, sure := net.Judged(e.Title, e.Body)
		guesses[i] = guess{topicJSON(likely), topicJSON(sure)}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	for i, e := range stories {
		if _, err := tx.ExecContext(ctx, saveGuess, guesses[i].likely, guesses[i].sure, topics.Version, e.ID); err != nil {
			return 0, err
		}
	}
	return len(stories), tx.Commit()
}

type topicFix struct {
	ID, Entry      int64
	Title, opening string
	Topics         []string
}

func (s *Store) topicFixes(ctx context.Context, uid int64) ([]topicFix, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,coalesce(entry_id,0),title,opening,labels FROM topic_fixes WHERE user_id=? ORDER BY id DESC`, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []topicFix
	for rows.Next() {
		var f topicFix
		var labels string
		if err := rows.Scan(&f.ID, &f.Entry, &f.Title, &f.opening, &labels); err != nil {
			return nil, err
		}
		f.Topics = decodeTopics(labels)
		out = append(out, f)
	}
	return out, rows.Err()
}

// saveTopicFix keeps what a member says a story they can read is about.
func (s *Store) saveTopicFix(ctx context.Context, uid, id int64, chosen []string, now time.Time) error {
	if len(chosen) > maxFixedTopics {
		return errTopicFix
	}
	for i, topic := range chosen {
		if !slices.Contains(topics.Names, topic) || slices.Contains(chosen[:i], topic) {
			return errTopicFix
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	e, err := readEntry(ctx, tx, uid, id)
	if err != nil {
		return err
	}
	if e.TopicsBy == "" {
		return errTopicsGiven
	}
	var others int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM topic_fixes WHERE user_id=? AND entry_id IS NOT ?`, uid, id).Scan(&others); err != nil {
		return err
	}
	if others >= maxTopicFixes {
		return errTopicFixLimit
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO topic_fixes(user_id,entry_id,labels,title,opening,created)
SELECT ?,id,?,substr(title,1,2000),substr(body,1,?),? FROM entries WHERE id=?
ON CONFLICT(user_id,entry_id) DO UPDATE SET labels=excluded.labels,title=excluded.title,opening=excluded.opening,created=excluded.created`,
		uid, topicJSON(chosen), topicOpening, now.Unix(), id); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) fixTopics(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	err = a.Store.saveTopicFix(r.Context(), current(r).User.ID, id, r.PostForm["topic"], time.Now())
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
	case errors.Is(err, errTopicFix), errors.Is(err, errTopicFixLimit), errors.Is(err, errTopicsGiven):
		a.bad(w, r, err.Error())
	case err != nil:
		a.fail(w, r, err)
	default:
		target, _ := url.Parse(back(r))
		if target == nil || !strings.HasPrefix(target.Path, "/story/") {
			target = &url.URL{Path: "/story/" + strconv.FormatInt(id, 10)}
		}
		target.Fragment = "topics"
		http.Redirect(w, r, target.String(), http.StatusSeeOther)
	}
}

func (a *App) removeTopicFix(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	result, err := a.Store.DB.ExecContext(r.Context(), `DELETE FROM topic_fixes WHERE id=? AND user_id=?`, id, current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	http.Redirect(w, r, "/names/review?notice=undone#topic-corrections", http.StatusSeeOther)
}

// downloadTopicFixes writes one correction a line, as scripts/topics reads
// them. The member decides whether anyone else sees the file.
func (a *App) downloadTopicFixes(w http.ResponseWriter, r *http.Request) {
	fixes, err := a.Store.topicFixes(r.Context(), current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tidings-topics.jsonl"`)
	w.Header().Set("Cache-Control", "private, no-store")
	out := json.NewEncoder(w)
	out.SetEscapeHTML(false)
	for _, f := range slices.Backward(fixes) {
		row := struct {
			Title  string   `json:"title"`
			Body   string   `json:"body"`
			Topics []string `json:"topics"`
		}{f.Title, f.opening, append([]string{}, f.Topics...)}
		if err := out.Encode(row); err != nil {
			return
		}
	}
}
