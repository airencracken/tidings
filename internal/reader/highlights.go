// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxHighlightNote       = 1000
	maxHighlightsPerStory  = 200
	maxHighlightsPerMember = 2000
	highlightStoriesOnPage = 20
)

var (
	errHighlightSave    = errors.New("save this story for later before highlighting it")
	errHighlightMissing = errors.New("that passage is not in this story's text; copy the exact words")
	errHighlightQuote   = fmt.Errorf("choose a passage of 1 to %d characters", maxHighlightQuote)
	errHighlightNote    = fmt.Errorf("keep the note to %d characters or fewer", maxHighlightNote)
	errHighlightLimit   = fmt.Errorf("you can keep up to %d highlights on a story and %d in all", maxHighlightsPerStory, maxHighlightsPerMember)
)

type highlight struct {
	ID, EntryID      int64
	Quote, Note      string
	Prefix, Suffix   string
	Created, Updated int64
	Found            bool
}

type highlightStory struct {
	EntryID    int64
	Title      string
	Source     string
	Available  bool
	Highlights []highlight
}

func (h highlight) anchor() textAnchor {
	return textAnchor{Quote: h.Quote, Prefix: h.Prefix, Suffix: h.Suffix}
}

// cleanHighlightNote keeps a private plain-text note with line breaks.
func cleanHighlightNote(raw string) (string, error) {
	if !utf8.ValidString(raw) || len(raw) > maxHighlightNote*8 {
		return "", errHighlightNote
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, raw))
	if utf8.RuneCountInString(raw) > maxHighlightNote {
		return "", errHighlightNote
	}
	return raw, nil
}

// readingCopy is the article a reader sees, rendered and sanitized; anchors
// are located in its text.
func readingCopy(e Entry) string { return string(renderArticle(e, false)) }

// createHighlight anchors a passage in the reader's current copy of a saved
// story. The quote must be found there; the stored quote and context are
// rebuilt from the article itself.
func (s *Store) createHighlight(ctx context.Context, uid, entry int64, raw textAnchor, note string, now time.Time) (int64, error) {
	if !utf8.ValidString(raw.Quote) || len(raw.Quote) > maxHighlightQuote*8 {
		return 0, errHighlightQuote
	}
	quote := normalizeQuote(raw.Quote)
	if quote == "" || utf8.RuneCountInString(quote) > maxHighlightQuote {
		return 0, errHighlightQuote
	}
	note, err := cleanHighlightNote(note)
	if err != nil {
		return 0, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	story, err := readEntry(ctx, tx, uid, entry)
	if err != nil {
		return 0, err
	}
	if !story.Saved {
		return 0, errHighlightSave
	}
	text := articleText(readingCopy(story))
	span := locateQuote(text, textAnchor{Quote: quote, Prefix: cleanContext(raw.Prefix, true), Suffix: cleanContext(raw.Suffix, false)})
	if !span.Found {
		return 0, errHighlightMissing
	}
	anchor := canonicalAnchor(text, span)
	if anchor.Quote == "" || utf8.RuneCountInString(anchor.Quote) > maxHighlightQuote {
		return 0, errHighlightQuote
	}
	var onStory, total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE entry_id=?),count(*) FROM highlights WHERE user_id=?`, entry, uid).Scan(&onStory, &total); err != nil {
		return 0, err
	}
	if onStory >= maxHighlightsPerStory || total >= maxHighlightsPerMember {
		return 0, errHighlightLimit
	}
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO highlights(user_id,entry_id,quote,prefix,suffix,note,created,updated)
 VALUES(?,?,?,?,?,?,?,?) RETURNING id`, uid, entry, anchor.Quote, anchor.Prefix, anchor.Suffix, note, now.Unix(), now.Unix()).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Store) storyHighlights(ctx context.Context, uid, entry int64) ([]highlight, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,entry_id,quote,prefix,suffix,note,created,updated FROM highlights
 WHERE user_id=? AND entry_id=? ORDER BY id`, uid, entry)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []highlight
	for rows.Next() {
		var h highlight
		if err := rows.Scan(&h.ID, &h.EntryID, &h.Quote, &h.Prefix, &h.Suffix, &h.Note, &h.Created, &h.Updated); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) updateHighlightNote(ctx context.Context, uid, id int64, note string, now time.Time) error {
	note, err := cleanHighlightNote(note)
	if err != nil {
		return err
	}
	return changedOne(s.DB.ExecContext(ctx, `UPDATE highlights SET note=?,updated=max(?,created) WHERE id=? AND user_id=?`, note, now.Unix(), id, uid))
}

func (s *Store) deleteHighlight(ctx context.Context, uid, id int64) error {
	return changedOne(s.DB.ExecContext(ctx, `DELETE FROM highlights WHERE id=? AND user_id=?`, id, uid))
}

func (s *Store) highlightEntry(ctx context.Context, uid, id int64) (int64, error) {
	var entry int64
	err := s.DB.QueryRowContext(ctx, `SELECT entry_id FROM highlights WHERE id=? AND user_id=?`, id, uid).Scan(&entry)
	return entry, err
}

// markHighlights places a reader's highlights in their reading copy and
// reports which could not be found in the current text.
func markHighlights(rendered string, highlights []highlight) (template.HTML, []highlight) {
	anchors := make([]textAnchor, len(highlights))
	ids := make([]int64, len(highlights))
	for i, h := range highlights {
		anchors[i], ids[i] = h.anchor(), h.ID
	}
	marked, found := markArticle(rendered, anchors, ids)
	out := make([]highlight, len(highlights))
	for i, h := range highlights {
		h.Found = found[i]
		out[i] = h
	}
	return template.HTML(marked), out
}

// highlightStories lists a page of stories with the reader's highlights,
// most recently changed first, and checks each against its current copy.
func (s *Store) highlightStories(ctx context.Context, uid int64, page int) ([]highlightStory, bool, error) {
	if page < 0 || page > 10000 {
		return nil, false, errors.New("invalid page")
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT h.entry_id,e.title,f.title FROM highlights h
 JOIN entries e ON e.id=h.entry_id JOIN feeds f ON f.id=e.feed_id
 WHERE h.user_id=? GROUP BY h.entry_id ORDER BY max(h.updated) DESC,h.entry_id DESC LIMIT ? OFFSET ?`,
		uid, highlightStoriesOnPage+1, page*highlightStoriesOnPage)
	if err != nil {
		return nil, false, err
	}
	var stories []highlightStory
	for rows.Next() {
		var story highlightStory
		if err := rows.Scan(&story.EntryID, &story.Title, &story.Source); err != nil {
			return nil, false, errors.Join(err, rows.Close())
		}
		stories = append(stories, story)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, false, err
	}
	more := len(stories) > highlightStoriesOnPage
	if more {
		stories = stories[:highlightStoriesOnPage]
	}
	for i := range stories {
		list, err := s.storyHighlights(ctx, uid, stories[i].EntryID)
		if err != nil {
			return nil, false, err
		}
		entry, err := s.Entry(ctx, uid, stories[i].EntryID)
		switch {
		case err == nil:
			stories[i].Available = true
			_, list = markHighlights(readingCopy(entry), list)
		case errors.Is(err, sql.ErrNoRows):
			// The story left the reader's shelves; the highlights stay listed.
		default:
			return nil, false, err
		}
		stories[i].Highlights = list
	}
	return stories, more, nil
}

// highlightExport is one highlight in a personal export. FeedID and Key name
// the story the same way the export's stories do.
type highlightExport struct {
	FeedID  int64  `json:"feed_id"`
	Key     string `json:"key"`
	Quote   string `json:"quote"`
	Prefix  string `json:"prefix,omitempty"`
	Suffix  string `json:"suffix,omitempty"`
	Note    string `json:"note,omitempty"`
	Created int64  `json:"created"`
	Updated int64  `json:"updated"`
}

func exportHighlights(ctx context.Context, tx *sql.Tx, uid int64) ([]highlightExport, error) {
	rows, err := tx.QueryContext(ctx, `SELECT e.feed_id,coalesce(nullif(e.original_key,''),e.key),h.quote,h.prefix,h.suffix,h.note,h.created,h.updated
 FROM highlights h JOIN entries e ON e.id=h.entry_id WHERE h.user_id=? ORDER BY h.id LIMIT ?`, uid, maxHighlightsPerMember)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []highlightExport
	for rows.Next() {
		var h highlightExport
		if err := rows.Scan(&h.FeedID, &h.Key, &h.Quote, &h.Prefix, &h.Suffix, &h.Note, &h.Created, &h.Updated); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func validateHighlightExport(items []highlightExport, sources map[int64]string) error {
	if len(items) > maxHighlightsPerMember {
		return errors.New("reading-data file has too many highlights")
	}
	for _, h := range items {
		quote := normalizeQuote(h.Quote)
		if sources[h.FeedID] == "" || h.Key == "" || len(h.Key) > 4096 || !utf8.ValidString(h.Quote) || quote == "" ||
			utf8.RuneCountInString(quote) > maxHighlightQuote || !utf8.ValidString(h.Prefix) || !utf8.ValidString(h.Suffix) ||
			utf8.RuneCountInString(h.Prefix) > maxHighlightContext || utf8.RuneCountInString(h.Suffix) > maxHighlightContext ||
			!utf8.ValidString(h.Note) || utf8.RuneCountInString(h.Note) > maxHighlightNote || h.Updated < h.Created {
			return errors.New("invalid or oversized highlight")
		}
	}
	return nil
}

// restoreHighlights attaches imported highlights to stories already merged
// in the same transaction. Unknown stories and duplicates are skipped.
func restoreHighlights(ctx context.Context, tx *sql.Tx, uid int64, items []highlightExport, feeds map[int64]int64) error {
	for _, h := range items {
		var entry int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM entries WHERE feed_id=? AND ((key=? AND import_owner IS NULL) OR (original_key=? AND import_owner=?)) ORDER BY import_owner IS NOT NULL LIMIT 1`,
			feeds[h.FeedID], h.Key, h.Key, uid).Scan(&entry)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		note, err := cleanHighlightNote(h.Note)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO highlights(user_id,entry_id,quote,prefix,suffix,note,created,updated)
 SELECT ?,?,?,?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM highlights WHERE user_id=? AND entry_id=? AND quote=? AND prefix=? AND suffix=?)`,
			uid, entry, normalizeQuote(h.Quote), h.Prefix, h.Suffix, note, h.Created, h.Updated, uid, entry, normalizeQuote(h.Quote), h.Prefix, h.Suffix); err != nil {
			return err
		}
	}
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM highlights WHERE user_id=?`, uid).Scan(&total); err != nil {
		return err
	}
	if total > maxHighlightsPerMember {
		return errHighlightLimit
	}
	return nil
}

func highlightFormError(err error) bool {
	for _, known := range []error{errHighlightSave, errHighlightMissing, errHighlightQuote, errHighlightNote, errHighlightLimit} {
		if errors.Is(err, known) {
			return true
		}
	}
	return false
}

func (a *App) addHighlight(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	for _, name := range []string{"quote", "prefix", "suffix", "note"} {
		if len(r.PostForm[name]) > 1 {
			a.bad(w, r, "send each highlight field once")
			return
		}
	}
	anchor := textAnchor{Quote: r.PostFormValue("quote"), Prefix: r.PostFormValue("prefix"), Suffix: r.PostFormValue("suffix")}
	created, err := a.Store.createHighlight(r.Context(), current(r).User.ID, id, anchor, r.PostFormValue("note"), time.Now())
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	case highlightFormError(err):
		a.bad(w, r, err.Error())
		return
	case err != nil:
		a.fail(w, r, err)
		return
	}
	target := storyTarget(r, id)
	target.Fragment = highlightAnchorID(created)
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

// storyTarget returns to the story the form came from, keeping its shelf.
func storyTarget(r *http.Request, id int64) *url.URL {
	target, _ := url.Parse(back(r))
	if target == nil || target.Path != fmt.Sprintf("/story/%d", id) {
		target = &url.URL{Path: fmt.Sprintf("/story/%d", id)}
	}
	target.Fragment = ""
	return target
}

func (a *App) changeHighlight(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	uid := current(r).User.ID
	entry, err := a.Store.highlightEntry(r.Context(), uid, id)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	action := r.PathValue("action")
	switch action {
	case "note":
		if len(r.PostForm["note"]) != 1 {
			a.bad(w, r, "send one note")
			return
		}
		err = a.Store.updateHighlightNote(r.Context(), uid, id, r.PostFormValue("note"), time.Now())
	case "delete":
		err = a.Store.deleteHighlight(r.Context(), uid, id)
	default:
		err = sql.ErrNoRows
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	case errors.Is(err, errHighlightNote):
		a.bad(w, r, err.Error())
		return
	case err != nil:
		a.fail(w, r, err)
		return
	}
	target := "/highlights"
	if raw := back(r); raw != "/" {
		target = raw
	}
	if u, _ := url.Parse(target); u != nil && u.Path == fmt.Sprintf("/story/%d", entry) && action == "note" {
		u.Fragment = highlightAnchorID(id)
		target = u.String()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *App) highlightsPage(w http.ResponseWriter, r *http.Request) {
	pageNumber, err := sharePage(r)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	p := page{Kind: "highlights", Title: "Highlights"}
	p.HighlightStories, p.More, err = a.Store.highlightStories(r.Context(), current(r).User.ID, pageNumber)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.Filter.Page = pageNumber
	p.Previous, p.Next = pageLink("/highlights", pageNumber-1), pageLink("/highlights", pageNumber+1)
	a.render(w, r, p, http.StatusOK)
}
