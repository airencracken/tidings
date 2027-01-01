// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/comfylib/sharelink"
)

// Share links show one story to somebody without an account until they
// expire. comfylib's sharelink package mints and checks the tokens, renders
// the public page and the management pieces; Tidings keeps the links in
// share_links and decides what a visitor sees.

// shareLinkScheme starts every share link token: "tdl_<12>_<32>". Reading
// tokens start "tds_", so neither can be mistaken for the other, by people
// or by secret scanners, even though their lengths already differ.
const shareLinkScheme = sharelink.Scheme("tdl")

// shareLinkKind is the sharelink item kind for a story.
const shareLinkKind = "story"

// sharePath is where a share link points: sharePath + token.
const sharePath = "/share/"

// maxListedShareLinks bounds the member's and the owner's link lists.
const maxListedShareLinks = 200

// highlightInclude is the include value prefix naming one of the sharer's
// highlights: "h:" and the highlight's id.
const highlightInclude = "h:"

var errShareLinkMember = errors.New("this account cannot share stories right now")

// storyItem names a story for sharelink.
func storyItem(id int64) sharelink.Item {
	return sharelink.Item{Kind: shareLinkKind, ID: strconv.FormatInt(id, 10)}
}

// storyID reads a story id back from an item: the story kind and a positive
// decimal id written the way storyItem writes it, nothing else.
func storyID(item sharelink.Item) (int64, bool) {
	if item.Kind != shareLinkKind {
		return 0, false
	}
	id, err := strconv.ParseInt(item.ID, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != item.ID {
		return 0, false
	}
	return id, true
}

// highlightID reads an include value naming a highlight.
func highlightID(value string) (int64, bool) {
	raw, ok := strings.CutPrefix(value, highlightInclude)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != raw {
		return 0, false
	}
	return id, true
}

// shareLinkStore keeps share links in the reader database. It implements
// sharelink.Store; sharelinktest.CheckStore runs against it.
type shareLinkStore struct{ db *sql.DB }

// shareLinks returns the store's share links.
func (s *Store) shareLinks() shareLinkStore { return shareLinkStore{db: s.DB} }

const shareLinkColumnsSQL = `l.id,l.entry_id,l.user_id,l.prefix,l.digest,l.note,l.include,l.created_at,l.expires_at,coalesce(l.revoked_at,0)`

type rowScanner interface{ Scan(...any) error }

func scanShareLink(row rowScanner) (sharelink.Link, error) {
	var (
		link                      sharelink.Link
		entry                     int64
		include                   string
		created, expires, revoked int64
	)
	if err := row.Scan(&link.ID, &entry, &link.Member, &link.Prefix, &link.Digest, &link.Note, &include, &created, &expires, &revoked); err != nil {
		return sharelink.Link{}, err
	}
	link.Item = storyItem(entry)
	if fields := strings.Fields(include); len(fields) > 0 {
		link.Include = fields
	}
	link.Created, link.Expires = time.Unix(created, 0).UTC(), time.Unix(expires, 0).UTC()
	if revoked != 0 {
		link.Revoked = time.Unix(revoked, 0).UTC()
	}
	return link, nil
}

// Create counts the story's and the member's working links and inserts the
// new one in one transaction. The single database connection serializes
// transactions, so concurrent creates cannot pass a limit together. The
// member must be active and the owner's switch on at the moment of insert.
func (s shareLinkStore) Create(ctx context.Context, link sharelink.Link, limits sharelink.Limits) (sharelink.Link, error) {
	entry, ok := storyID(link.Item)
	if !ok {
		return sharelink.Link{}, sharelink.ErrItem
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sharelink.Link{}, err
	}
	defer func() { _ = tx.Rollback() }() // after Commit this is a no-op
	created := link.Created.Unix()
	var active, enabled bool
	var forItem, forMember int
	err = tx.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM users WHERE id=?2 AND suspended=0 AND join_nonce IS NULL),
 coalesce((SELECT outside_sharing FROM instance_options WHERE id=1),0),
 (SELECT count(*) FROM share_links WHERE entry_id=?1 AND revoked_at IS NULL AND expires_at>?3),
 (SELECT count(*) FROM share_links WHERE user_id=?2 AND revoked_at IS NULL AND expires_at>?3)`,
		entry, link.Member, created).Scan(&active, &enabled, &forItem, &forMember)
	if err != nil {
		return sharelink.Link{}, err
	}
	switch {
	case !enabled:
		return sharelink.Link{}, sharelink.ErrDisabled
	case !active:
		return sharelink.Link{}, errShareLinkMember
	case forItem >= limits.PerItem:
		return sharelink.Link{}, sharelink.ErrItemLimit
	case forMember >= limits.PerMember:
		return sharelink.Link{}, sharelink.ErrMemberLimit
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO share_links(entry_id,user_id,prefix,digest,note,include,created_at,expires_at)
 VALUES(?,?,?,?,?,?,?,?)`, entry, link.Member, link.Prefix, link.Digest, link.Note, strings.Join(link.Include, " "), created, link.Expires.Unix())
	if err != nil {
		return sharelink.Link{}, err
	}
	if link.ID, err = result.LastInsertId(); err != nil {
		return sharelink.Link{}, err
	}
	if err = makePlaces(ctx, tx, link); err != nil {
		return sharelink.Link{}, err
	}
	return link, tx.Commit()
}

// Lookup finds a link by its digest, in any state.
func (s shareLinkStore) Lookup(ctx context.Context, key sharelink.Key) (sharelink.Link, error) {
	link, err := scanShareLink(s.db.QueryRowContext(ctx, `SELECT `+shareLinkColumnsSQL+` FROM share_links l WHERE l.digest=?`, key.Digest))
	if errors.Is(err, sql.ErrNoRows) {
		return sharelink.Link{}, sharelink.ErrNotFound
	}
	return link, err
}

// List returns links newest first.
func (s shareLinkStore) List(ctx context.Context, filter sharelink.Filter) ([]sharelink.Link, error) {
	var where []string
	var args []any
	if filter.Member > 0 {
		where, args = append(where, "l.user_id=?"), append(args, filter.Member)
	}
	if filter.Item.Kind != "" {
		entry, ok := storyID(filter.Item)
		if !ok {
			return nil, nil
		}
		where, args = append(where, "l.entry_id=?"), append(args, entry)
	}
	if !filter.WorkingAt.IsZero() {
		where, args = append(where, "l.revoked_at IS NULL AND l.expires_at>?"), append(args, filter.WorkingAt.Unix())
	}
	q := `SELECT ` + shareLinkColumnsSQL + ` FROM share_links l`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY l.created_at DESC,l.id DESC"
	if filter.Limit > 0 {
		q, args = q+" LIMIT ?", append(args, filter.Limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // read-only; rows.Err reports failures
	var out []sharelink.Link
	for rows.Next() {
		link, err := scanShareLink(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, link)
	}
	return out, rows.Err()
}

func matchedOne(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// Revoke revokes the member's own link, keeping an earlier revocation.
func (s shareLinkStore) Revoke(ctx context.Context, id, member int64, at time.Time) (bool, error) {
	return matchedOne(s.db.ExecContext(ctx, `UPDATE share_links SET revoked_at=coalesce(revoked_at,max(?,created_at)) WHERE id=? AND user_id=?`, at.Unix(), id, member))
}

// RevokeAny revokes any member's link, for the household owner.
func (s shareLinkStore) RevokeAny(ctx context.Context, id int64, at time.Time) (bool, error) {
	return matchedOne(s.db.ExecContext(ctx, `UPDATE share_links SET revoked_at=coalesce(revoked_at,max(?,created_at)) WHERE id=?`, at.Unix(), id))
}

// RevokeMember revokes the member's working links.
func (s shareLinkStore) RevokeMember(ctx context.Context, member int64, at time.Time) (int, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE share_links SET revoked_at=max(?,created_at) WHERE user_id=? AND revoked_at IS NULL AND expires_at>?`, at.Unix(), member, at.Unix())
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return int(n), err
}

// OutsideSharingEnabled reports the owner's switch for share links.
func (s *Store) OutsideSharingEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	err := s.DB.QueryRowContext(ctx, "SELECT outside_sharing FROM instance_options WHERE id=1").Scan(&enabled)
	return enabled, err
}

// SetOutsideSharing changes the switch; only an active owner may.
func (s *Store) SetOutsideSharing(ctx context.Context, actor int64, enabled bool) error {
	return changedOne(s.DB.ExecContext(ctx, `UPDATE instance_options SET outside_sharing=? WHERE id=1
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)`, enabled, actor))
}

// storyShareableBy reports whether a link may still show the story: it
// exists, the member who made the link can still open it, and the member is
// not suspended. A removed member's links are already gone.
func (s *Store) storyShareableBy(ctx context.Context, entry, member int64) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE e.id=? AND `+readableStory+`) AND EXISTS(SELECT 1 FROM users WHERE id=? AND suspended=0 AND join_nonce IS NULL)`,
		member, entry, member, member, member, member).Scan(&ok)
	return ok, err
}

// sharedQuotes returns the quotes of the highlights a link includes, in the
// link's order, keeping only the sharer's own highlights on that story.
func (s *Store) sharedQuotes(ctx context.Context, member, entry int64, include []string) ([]string, error) {
	if len(include) == 0 {
		return nil, nil
	}
	quotes := map[int64]string{}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,quote FROM highlights WHERE user_id=? AND entry_id=?`, member, entry)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // read-only; rows.Err reports failures
	for rows.Next() {
		var id int64
		var quote string
		if err := rows.Scan(&id, &quote); err != nil {
			return nil, err
		}
		quotes[id] = quote
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []string
	for _, value := range include {
		if id, ok := highlightID(value); ok && quotes[id] != "" {
			out = append(out, quotes[id])
		}
	}
	return out, nil
}

// shareLinkSummary names a link's story and maker for the lists.
type shareLinkSummary struct {
	EntryID      int64
	Title, Maker string
}

// shareLinkSummaries looks up the story title and maker of each link.
func (s *Store) shareLinkSummaries(ctx context.Context, links []sharelink.Link) (map[int64]shareLinkSummary, error) {
	out := map[int64]shareLinkSummary{}
	if len(links) == 0 {
		return out, nil
	}
	marks := make([]string, len(links))
	args := make([]any, len(links))
	for i, link := range links {
		marks[i], args[i] = "?", link.ID
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT l.id,e.id,e.title,u.username FROM share_links l
 JOIN entries e ON e.id=l.entry_id JOIN users u ON u.id=l.user_id WHERE l.id IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // read-only; rows.Err reports failures
	for rows.Next() {
		var id int64
		var summary shareLinkSummary
		if err := rows.Scan(&id, &summary.EntryID, &summary.Title, &summary.Maker); err != nil {
			return nil, err
		}
		out[id] = summary
	}
	return out, rows.Err()
}

// shareLinkExport is one share link in a personal export. The token is never
// stored, so it cannot be exported; neither is its lookup prefix.
type shareLinkExport struct {
	Title      string `json:"title"`
	URL        string `json:"url"`
	Source     string `json:"source"`
	Note       string `json:"note,omitempty"`
	Highlights int    `json:"highlights,omitempty"`
	Created    int64  `json:"created"`
	Expires    int64  `json:"expires"`
	Revoked    int64  `json:"revoked,omitempty"`
}

const maxExportedShareLinks = 10000

func exportShareLinks(ctx context.Context, tx *sql.Tx, uid int64) ([]shareLinkExport, error) {
	rows, err := tx.QueryContext(ctx, `SELECT e.title,e.url,`+storySource+`,l.note,l.include,l.created_at,l.expires_at,coalesce(l.revoked_at,0)
 FROM share_links l JOIN entries e ON e.id=l.entry_id JOIN feeds f ON f.id=e.feed_id
 WHERE l.user_id=? ORDER BY l.created_at,l.id LIMIT ?`, uid, maxExportedShareLinks)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // read-only; rows.Err reports failures
	var out []shareLinkExport
	for rows.Next() {
		var item shareLinkExport
		var include string
		if err := rows.Scan(&item.Title, &item.URL, &item.Source, &item.Note, &include, &item.Created, &item.Expires, &item.Revoked); err != nil {
			return nil, err
		}
		item.URL = CleanArticleURL(item.URL)
		item.Highlights = includedHighlights(include)
		out = append(out, item)
	}
	return out, rows.Err()
}

func validateShareLinkExport(items []shareLinkExport) error {
	if len(items) > maxExportedShareLinks {
		return errors.New("reading-data file has too many share links")
	}
	for _, item := range items {
		if len(item.Title) > 4000 || len(item.URL) > 4096 || len(item.Source) > 1000 || len(item.Note) > 4*sharelink.MaxNote ||
			item.Highlights < 0 || item.Highlights > sharelink.MaxInclude || item.Created < 0 || item.Expires < item.Created || item.Revoked < 0 {
			return fmt.Errorf("invalid or oversized share link")
		}
	}
	return nil
}
