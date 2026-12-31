// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/airencracken/comfylib/plaintext"
)

const (
	maxShareNote       = 500
	maxShareRecipients = 20
	// A recipient's shelf stays bounded even if someone keeps sending.
	maxWaitingShares = 500
	sharesPerPage    = 30
)

// sharedWithReader grants access to exactly one entry: the one a currently
// active member sent to this reader, until the reader dismisses it.
const sharedWithReader = `EXISTS(SELECT 1 FROM shared_stories ss JOIN users sender ON sender.id=ss.sender_id
 WHERE ss.recipient_id=? AND ss.entry_id=e.id AND ss.dismissed=0 AND sender.suspended=0 AND sender.join_nonce IS NULL)`

// readableStory is the single rule for opening a story: a followed or
// household source, the reader's own saved shelf, a page they saved, or a
// story sent to them.
// It takes the reader's ID three times.
const readableStory = "(" + visible + " OR coalesce(st.saved,0)=1 OR " + ownPage + " OR " + sharedWithReader + ")"

var (
	errShareRecipients = errors.New("choose at least one person to send this story to")
	errShareTooMany    = fmt.Errorf("send a story to at most %d people at a time", maxShareRecipients)
	errShareSelf       = errors.New("you cannot send a story to yourself")
	errShareRecipient  = errors.New("one of the people you chose cannot receive stories right now")
	errShareRepeat     = errors.New("you already sent this story to one of these people")
	errShareNote       = fmt.Errorf("keep the note to %d characters or fewer", maxShareNote)
	errShareFull       = errors.New("one of the people you chose has too many stories waiting; try again later")
)

type sharedStory struct {
	ID, EntryID     int64
	Title, Source   string
	Sender, Partner string
	Note            string
	Sent, Published int64
	Opened          bool
}

// cleanShareNote keeps a short plain-text note. Line breaks survive; other
// control characters are removed. Templates escape the result.
func cleanShareNote(raw string) (string, error) {
	note, err := plaintext.Note(raw, maxShareNote)
	if err != nil {
		return "", errShareNote
	}
	return note, nil
}

// shareRecipients lists the active members who accept stories, other than
// the reader.
func (s *Store) shareRecipients(ctx context.Context, uid int64) ([]User, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT u.id,u.username FROM users u
 LEFT JOIN share_preferences p ON p.user_id=u.id
 WHERE u.id<>? AND u.suspended=0 AND u.join_nonce IS NULL AND coalesce(p.accept,1)=1
 AND EXISTS(SELECT 1 FROM users me WHERE me.id=? AND me.suspended=0 AND me.join_nonce IS NULL)
 ORDER BY u.username COLLATE NOCASE,u.id`, uid, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// checkShare is what can be told about a share before looking anything up.
// It returns the note as it will be kept.
func checkShare(sender int64, recipients []int64, note string) (string, error) {
	if len(recipients) == 0 {
		return "", errShareRecipients
	}
	if len(recipients) > maxShareRecipients {
		return "", errShareTooMany
	}
	seen := map[int64]bool{}
	for _, id := range recipients {
		if id == sender {
			return "", errShareSelf
		}
		if id < 1 || seen[id] {
			return "", errShareRecipient
		}
		seen[id] = true
	}
	return cleanShareNote(note)
}

// shareStory sends one story to every recipient or to none of them.
func (s *Store) shareStory(ctx context.Context, sender, entry int64, recipients []int64, note string, now time.Time) error {
	note, err := checkShare(sender, recipients, note)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := insertShares(ctx, tx, sender, entry, recipients, note, now); err != nil {
		return err
	}
	return tx.Commit()
}

// insertShares stores a share that checkShare allowed.
func insertShares(ctx context.Context, tx *sql.Tx, sender, entry int64, recipients []int64, note string, now time.Time) error {
	var readable bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE e.id=? AND `+readableStory+`) AND EXISTS(SELECT 1 FROM users WHERE id=? AND suspended=0 AND join_nonce IS NULL)`,
		sender, entry, sender, sender, sender, sender).Scan(&readable)
	if err != nil {
		return err
	}
	if !readable {
		return sql.ErrNoRows
	}
	for _, recipient := range recipients {
		var available bool
		var waiting int
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users u LEFT JOIN share_preferences p ON p.user_id=u.id
 WHERE u.id=? AND u.suspended=0 AND u.join_nonce IS NULL AND coalesce(p.accept,1)=1),
 (SELECT count(*) FROM shared_stories WHERE recipient_id=? AND dismissed=0)`, recipient, recipient).Scan(&available, &waiting)
		if err != nil {
			return err
		}
		if !available {
			return errShareRecipient
		}
		if waiting >= maxWaitingShares {
			return errShareFull
		}
		var repeat bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM shared_stories WHERE sender_id=? AND recipient_id=? AND entry_id=? AND dismissed=0)`,
			sender, recipient, entry).Scan(&repeat); err != nil {
			return err
		}
		if repeat {
			return errShareRepeat
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO shared_stories(sender_id,recipient_id,entry_id,note,sent) VALUES(?,?,?,?,?)`,
			sender, recipient, entry, note, now.Unix()); err != nil {
			return err
		}
	}
	return nil
}

// ShareStory sends a story to other members; see shareStory.
func (s *Store) ShareStory(ctx context.Context, sender, entry int64, recipients []int64, note string) error {
	return s.shareStory(ctx, sender, entry, recipients, note, time.Now())
}

// sharedWithMe lists a page of stories sent to the reader by active members.
func (s *Store) sharedWithMe(ctx context.Context, uid int64, page int) ([]sharedStory, bool, error) {
	return s.shareList(ctx, `SELECT ss.id,ss.entry_id,e.title,`+storySource+`,sender.username,ss.note,ss.sent,e.published,ss.opened IS NOT NULL
 FROM shared_stories ss JOIN entries e ON e.id=ss.entry_id JOIN feeds f ON f.id=e.feed_id
 JOIN users sender ON sender.id=ss.sender_id
 WHERE ss.recipient_id=? AND ss.dismissed=0 AND sender.suspended=0 AND sender.join_nonce IS NULL
 ORDER BY ss.sent DESC,ss.id DESC LIMIT ? OFFSET ?`, uid, page)
}

// sentByMe lists a page of the reader's own sends. Dismissals stay private
// to the recipient; the sender only learns whether a story was opened.
func (s *Store) sentByMe(ctx context.Context, uid int64, page int) ([]sharedStory, bool, error) {
	return s.shareList(ctx, `SELECT ss.id,ss.entry_id,e.title,`+storySource+`,recipient.username,ss.note,ss.sent,e.published,ss.opened IS NOT NULL
 FROM shared_stories ss JOIN entries e ON e.id=ss.entry_id JOIN feeds f ON f.id=e.feed_id
 JOIN users recipient ON recipient.id=ss.recipient_id
 WHERE ss.sender_id=?
 ORDER BY ss.sent DESC,ss.id DESC LIMIT ? OFFSET ?`, uid, page)
}

func (s *Store) shareList(ctx context.Context, q string, uid int64, page int) ([]sharedStory, bool, error) {
	if page < 0 || page > 10000 {
		return nil, false, errors.New("invalid page")
	}
	rows, err := s.DB.QueryContext(ctx, q, uid, sharesPerPage+1, page*sharesPerPage)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	out := []sharedStory{}
	for rows.Next() {
		var item sharedStory
		if err := rows.Scan(&item.ID, &item.EntryID, &item.Title, &item.Source, &item.Partner, &item.Note, &item.Sent, &item.Published, &item.Opened); err != nil {
			return nil, false, err
		}
		item.Sender = item.Partner
		out = append(out, item)
	}
	more := len(out) > sharesPerPage
	if more {
		out = out[:sharesPerPage]
	}
	return out, more, rows.Err()
}

// storyShares lists who sent this story to the reader, for the story page.
func (s *Store) storyShares(ctx context.Context, uid, entry int64) ([]sharedStory, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT ss.id,sender.username,ss.note,ss.sent FROM shared_stories ss
 JOIN users sender ON sender.id=ss.sender_id
 WHERE ss.recipient_id=? AND ss.entry_id=? AND ss.dismissed=0 AND sender.suspended=0 AND sender.join_nonce IS NULL
 ORDER BY ss.sent DESC,ss.id DESC LIMIT 20`, uid, entry)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []sharedStory
	for rows.Next() {
		item := sharedStory{EntryID: entry}
		if err := rows.Scan(&item.ID, &item.Sender, &item.Note, &item.Sent); err != nil {
			return nil, err
		}
		item.Partner = item.Sender
		out = append(out, item)
	}
	return out, rows.Err()
}

// sharedEntries presents the shelf as stories for the SSH reader and the
// reading-shelf API. The sender and note travel in RecommendationReason.
func (s *Store) sharedEntries(ctx context.Context, uid int64, page int) ([]Entry, bool, error) {
	items, more, err := s.sharedWithMe(ctx, uid, page)
	if err != nil {
		return nil, false, err
	}
	out := make([]Entry, 0, len(items))
	for _, item := range items {
		reason := "from " + item.Sender
		if item.Note != "" {
			reason += ": " + strings.Join(strings.Fields(item.Note), " ")
		}
		out = append(out, Entry{ID: item.EntryID, Title: item.Title, Source: item.Source, Published: item.Published, Read: item.Opened, RecommendationReason: reason})
	}
	return out, more, nil
}

func (s *Store) markSharesOpened(ctx context.Context, uid, entry int64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE shared_stories SET opened=max(?,sent)
 WHERE recipient_id=? AND entry_id=? AND opened IS NULL AND dismissed=0`, now.Unix(), uid, entry)
	return err
}

func (s *Store) hasNewShares(ctx context.Context, uid int64) (bool, error) {
	var found bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM shared_stories ss JOIN users sender ON sender.id=ss.sender_id
 WHERE ss.recipient_id=? AND ss.dismissed=0 AND ss.opened IS NULL AND sender.suspended=0 AND sender.join_nonce IS NULL)`, uid).Scan(&found)
	return found, err
}

// dismissShare removes an item from the recipient's shelf. A dismissed story
// is no longer readable through the share.
func (s *Store) dismissShare(ctx context.Context, uid, id int64) error {
	return changedOne(s.DB.ExecContext(ctx, `UPDATE shared_stories SET dismissed=1 WHERE id=? AND recipient_id=? AND dismissed=0`, id, uid))
}

// unsendShare withdraws a story the recipient has not opened yet.
func (s *Store) unsendShare(ctx context.Context, uid, id int64) error {
	return changedOne(s.DB.ExecContext(ctx, `DELETE FROM shared_stories WHERE id=? AND sender_id=? AND opened IS NULL`, id, uid))
}

func changedOne(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

func (s *Store) acceptsShares(ctx context.Context, uid int64) (bool, error) {
	var accept bool
	err := s.DB.QueryRowContext(ctx, `SELECT coalesce((SELECT accept FROM share_preferences WHERE user_id=?),1)`, uid).Scan(&accept)
	return accept, err
}

func (s *Store) setAcceptsShares(ctx context.Context, uid int64, accept bool) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO share_preferences(user_id,accept) VALUES(?,?)
 ON CONFLICT(user_id) DO UPDATE SET accept=excluded.accept`, uid, accept)
	return err
}

// moveRestoredStoryData moves member data from a private restored copy onto
// the publisher's canonical entry when it reappears. Existing rows win.
func moveRestoredStoryData(ctx context.Context, tx *sql.Tx, canonical, feed int64, key, address string) error {
	const restored = `SELECT id FROM entries WHERE import_owner IS NOT NULL AND feed_id=? AND original_key=? AND url=?`
	if _, err := tx.ExecContext(ctx, `UPDATE OR IGNORE shared_stories SET entry_id=? WHERE entry_id IN (`+restored+`)`, canonical, feed, key, address); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE OR IGNORE listening_positions SET entry_id=? WHERE entry_id IN (`+restored+`)`, canonical, feed, key, address); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE highlights SET entry_id=? WHERE entry_id IN (`+restored+`)`, canonical, feed, key, address); err != nil {
		return err
	}
	// Share links follow the story, so a link handed out keeps working.
	_, err := tx.ExecContext(ctx, `UPDATE share_links SET entry_id=? WHERE entry_id IN (`+restored+`)`, canonical, feed, key, address)
	return err
}

// sharedExport is one shared story in a personal export.
type sharedExport struct {
	Member string `json:"member"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Source string `json:"source"`
	Note   string `json:"note,omitempty"`
	Sent   int64  `json:"sent"`
	Opened bool   `json:"opened"`
}

const maxExportedShares = 10000

func exportShares(ctx context.Context, tx *sql.Tx, uid int64) (received, sent []sharedExport, err error) {
	read := func(q string) ([]sharedExport, error) {
		rows, err := tx.QueryContext(ctx, q, uid, maxExportedShares)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var out []sharedExport
		for rows.Next() {
			var item sharedExport
			if err := rows.Scan(&item.Member, &item.Title, &item.URL, &item.Source, &item.Note, &item.Sent, &item.Opened); err != nil {
				return nil, err
			}
			item.URL = CleanArticleURL(item.URL)
			out = append(out, item)
		}
		return out, rows.Err()
	}
	received, err = read(`SELECT u.username,e.title,e.url,` + storySource + `,ss.note,ss.sent,ss.opened IS NOT NULL FROM shared_stories ss
 JOIN users u ON u.id=ss.sender_id JOIN entries e ON e.id=ss.entry_id JOIN feeds f ON f.id=e.feed_id
 WHERE ss.recipient_id=? AND ss.dismissed=0 ORDER BY ss.sent,ss.id LIMIT ?`)
	if err != nil {
		return nil, nil, err
	}
	sent, err = read(`SELECT u.username,e.title,e.url,` + storySource + `,ss.note,ss.sent,ss.opened IS NOT NULL FROM shared_stories ss
 JOIN users u ON u.id=ss.recipient_id JOIN entries e ON e.id=ss.entry_id JOIN feeds f ON f.id=e.feed_id
 WHERE ss.sender_id=? ORDER BY ss.sent,ss.id LIMIT ?`)
	return received, sent, err
}

func validateSharedExport(items []sharedExport) error {
	if len(items) > maxExportedShares {
		return errors.New("reading-data file has too many shared stories")
	}
	for _, item := range items {
		if len(item.Member) > 200 || len(item.Title) > 4000 || len(item.URL) > 4096 || len(item.Source) > 1000 || utf8.RuneCountInString(item.Note) > maxShareNote {
			return errors.New("invalid or oversized shared story")
		}
	}
	return nil
}

func sharePage(r *http.Request) (int, error) {
	raw := r.URL.Query()["page"]
	if len(raw) == 0 {
		return 0, nil
	}
	n, err := strconv.Atoi(raw[0])
	if len(raw) != 1 || err != nil || n < 0 || n > 10000 {
		return 0, errors.New("invalid page")
	}
	return n, nil
}

func pageLink(path string, page int) string {
	if page <= 0 {
		return path
	}
	return path + "?page=" + strconv.Itoa(page)
}

func (a *App) sharedShelf(w http.ResponseWriter, r *http.Request) {
	a.shareListPage(w, r, false)
}

func (a *App) sentShelf(w http.ResponseWriter, r *http.Request) {
	a.shareListPage(w, r, true)
}

func (a *App) shareListPage(w http.ResponseWriter, r *http.Request, sent bool) {
	pageNumber, err := sharePage(r)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	uid := current(r).User.ID
	p := page{Kind: "shared", Title: "From your people", Notice: shareNotice(r)}
	path := "/shared"
	list := a.Store.sharedWithMe
	if sent {
		p.Kind, p.Title, path, list = "shared-sent", "Stories you sent", "/shared/sent", a.Store.sentByMe
	}
	p.SharedStories, p.More, err = list(r.Context(), uid, pageNumber)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.Filter.Page = pageNumber
	p.Previous, p.Next = pageLink(path, pageNumber-1), pageLink(path, pageNumber+1)
	a.render(w, r, p, http.StatusOK)
}

func shareNotice(r *http.Request) string {
	return map[string]string{
		"dismissed": "Removed from this shelf.",
		"unsent":    "Story withdrawn.",
	}[r.URL.Query().Get("notice")]
}

var errShareNotes = errors.New("send one note at a time")

// readShare is who a form sends a story to, and the note with it.
func readShare(r *http.Request) (recipients []int64, note string, err error) {
	if len(r.PostForm["note"]) > 1 {
		return nil, "", errShareNotes
	}
	for _, raw := range r.PostForm["recipient"] {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 {
			return nil, "", errShareRecipient
		}
		recipients = append(recipients, n)
	}
	return recipients, r.PostFormValue("note"), nil
}

// shareFailed answers a request whose share did not go through.
func (a *App) shareFailed(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
	case errors.Is(err, errShareRecipients), errors.Is(err, errShareTooMany), errors.Is(err, errShareSelf), errors.Is(err, errShareNotes),
		errors.Is(err, errShareRecipient), errors.Is(err, errShareRepeat), errors.Is(err, errShareNote), errors.Is(err, errShareFull):
		a.bad(w, r, err.Error())
	default:
		a.fail(w, r, err)
	}
	return true
}

func (a *App) sendStory(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	recipients, note, err := readShare(r)
	if err == nil {
		err = a.Store.shareStory(r.Context(), current(r).User.ID, id, recipients, note, time.Now())
	}
	if a.shareFailed(w, r, err) {
		return
	}
	target, _ := url.Parse(back(r))
	if !strings.HasPrefix(target.Path, "/story/") {
		target = &url.URL{Path: fmt.Sprintf("/story/%d", id)}
	}
	q := target.Query()
	q.Set("notice", "sent")
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

func (a *App) changeShare(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	uid := current(r).User.ID
	target := "/shared?notice=dismissed"
	switch r.PathValue("action") {
	case "dismiss":
		err = a.Store.dismissShare(r.Context(), uid, id)
	case "unsend":
		err = a.Store.unsendShare(r.Context(), uid, id)
		target = "/shared/sent?notice=unsent"
	default:
		err = sql.ErrNoRows
	}
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *App) saveSharePreference(w http.ResponseWriter, r *http.Request) {
	values := r.PostForm["enabled"]
	if len(values) > 1 || (len(values) == 1 && values[0] != "true") {
		a.bad(w, r, "Invalid sharing preference")
		return
	}
	if err := a.Store.setAcceptsShares(r.Context(), current(r).User.ID, len(values) == 1); err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/account?notice=sharing#from-your-people", http.StatusSeeOther)
}
