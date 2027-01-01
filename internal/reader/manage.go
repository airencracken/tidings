package reader

import (
	"context"
	"database/sql"
	"errors"
	"github.com/airencracken/comfylib/displaytime"
	"github.com/airencracken/comfylib/invitation"
	"github.com/airencracken/comfylib/join"
	"html/template"
	"net/http"
	"strings"
	"time"
)

type Invitation struct {
	rowID   int64
	Token   string
	Expires int64
	Status  string
	// Story is the title of the shared story whose link offers this place,
	// or empty for an ordinary invitation.
	Story string
}

func (s *Store) invitations(ctx context.Context, b invitation.Browse) ([]Invitation, error) {
	now := time.Now().Unix()
	rows, err := s.DB.QueryContext(ctx, `SELECT rowid,token,expires,CASE WHEN revoked=1 THEN 'Revoked' WHEN used=1 THEN 'Used' WHEN expires<>-1 AND expires<=? THEN 'Expired'
 WHEN share_link_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM instance_options WHERE id=1 AND link_places=1) THEN 'Paused' ELSE 'Available' END,
 coalesce((SELECT e.title FROM share_links l JOIN entries e ON e.id=l.entry_id WHERE l.id=invites.share_link_id),'') FROM invites
 WHERE rowid<=? AND (NOT ? OR (revoked=0 AND used=0 AND (expires=-1 OR expires>?)))
 ORDER BY rowid DESC LIMIT ?`, now, b.UpperID(), b.OnlyOpen, now, invitation.PageSize+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invitation{}
	for rows.Next() {
		var v Invitation
		if err = rows.Scan(&v.rowID, &v.Token, &v.Expires, &v.Status, &v.Story); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Member is an account on the owner's members panel, with the record of how
// it joined when it began as an approved request to join.
type Member struct {
	User
	// Record is join.Record: "Joined by request on ..., approved by ..."
	// and the original message, or nothing.
	Record template.HTML
}

// Members lists every account but pending ones, which wait in the requests
// queue instead.
func (s *Store) Members(ctx context.Context, times displaytime.Formatter) ([]Member, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT u.id,u.username,u.owner,u.suspended,u.join_requested_at,u.join_message,u.join_via,
 u.join_approved_at,coalesce(u.join_approved_by,0),coalesce(a.username,'')
 FROM users u LEFT JOIN users a ON a.id=u.join_approved_by WHERE u.join_nonce IS NULL ORDER BY u.username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		var requested, approved sql.NullInt64
		var request join.Request
		var approver string
		if err = rows.Scan(&m.ID, &m.Username, &m.Owner, &m.Suspended, &requested, &request.Message, &request.Via,
			&approved, &request.Approver, &approver); err != nil {
			return nil, err
		}
		if approved.Valid {
			request.ID, request.Username, request.State = m.ID, m.Username, join.Member
			request.Approved = time.Unix(approved.Int64, 0).UTC()
			if requested.Valid {
				request.Requested = time.Unix(requested.Int64, 0).UTC()
			}
			m.Record = join.Record{Request: request, Approver: approver, Times: times}.HTML()
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// errNoMember reports a member action on an id that is no member.
var errNoMember = errors.New("no such member")

// Authorization and the last-active-owner invariant are checked in the same transaction.
func (s *Store) ManageMember(ctx context.Context, actor, target int64, action, confirmation, currentPassword string) error {
	if action != "suspend" && action != "resume" && action != "remove" {
		return errors.New("unknown member action")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var hash []byte
	if err = tx.QueryRowContext(ctx, "SELECT password FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL", actor).Scan(&hash); err != nil {
		return sql.ErrNoRows
	}
	if err = checkPassword(hash, currentPassword); err != nil {
		return errors.New("current password is incorrect")
	}
	var name string
	var owner, suspended bool
	// A pending account is answered from the requests queue, never here.
	err = tx.QueryRowContext(ctx, "SELECT username,owner,suspended FROM users WHERE id=? AND join_nonce IS NULL", target).Scan(&name, &owner, &suspended)
	if errors.Is(err, sql.ErrNoRows) {
		return errNoMember
	}
	if err != nil {
		return err
	}
	if action == "remove" && confirmation != name {
		return errors.New("type the member's username to confirm removal")
	}
	if owner && !suspended && action != "resume" {
		var n int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE owner=1 AND suspended=0 AND join_nonce IS NULL").Scan(&n); err != nil {
			return err
		}
		if n <= 1 {
			return errors.New("keep at least one active owner")
		}
	}
	if action == "remove" {
		if err := displaytime.ForgetMember(ctx, tx, target); err != nil {
			return err
		}
		if err := handOverPages(ctx, tx, target); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM users WHERE id=?", target)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE users SET suspended=? WHERE id=?", action == "suspend", target)
	}
	if err != nil {
		return err
	}
	if action != "resume" {
		if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=?", target); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (a *App) memberAction(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	if !u.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	id, err := pathID(r)
	if err == nil {
		err = a.Store.ManageMember(r.Context(), u.ID, id, r.PostFormValue("action"), r.PostFormValue("confirm"), r.PostFormValue("current"))
	}
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	http.Redirect(w, r, adminReturn(r, ""), 303)
}
func (a *App) revokeInvite(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if _, err := a.Store.DB.ExecContext(r.Context(), "UPDATE invites SET revoked=1 WHERE token=?", r.PostFormValue("invitation")); err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/account/invitations", 303)
}
func (s *Store) RenameGroup(ctx context.Context, u User, id int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 60 || strings.ContainsAny(name, "\r\n\x00") {
		return errors.New("group name must be 1–60 characters on one line")
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE feed_groups SET name=? WHERE id=? AND (user_id=? OR (user_id IS NULL AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)))`, name, id, u.ID, u.ID)
	if err != nil {
		return errors.New("could not rename group; choose a unique name")
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}
func (a *App) renameGroup(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = a.Store.RenameGroup(r.Context(), current(r).User, id, r.PostFormValue("name"))
	}
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	http.Redirect(w, r, "/groups", 303)
}
