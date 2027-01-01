// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/airencracken/comfylib/displaytime"
	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/keyfile"
	"golang.org/x/crypto/bcrypt"
)

// Requests to join. Tidings is invitation-only unless an owner turns on
// "Let people ask to join" under Admin. Then anybody can ask at /ask: they
// choose a username and password and write to the owners, which makes a
// pending account. A pending account can do nothing: it never gets a
// session, a reading token, a share link, sent stories, the household table
// or SSH access, and signing in with its password shows only the waiting
// page. Owners approve or decline it in the members panel under Admin.
// Invitations keep working and skip approval.

// joinPrefix is where the request form and the waiting page live.
const joinPrefix = "/ask"

// joinTicketKey is the file in the data directory whose 32 random bytes
// sign waiting tickets. A restore into a new directory makes a new one,
// which only sends people waiting back to the sign-in page.
const joinTicketKey = "join-ticket.key"

// joinTaken is what the request form says about a username somebody already
// has, pending or not: the wording the invitation form uses.
const joinTaken = "That username is already taken."

// joinUsernameHint describes usernameRE on the request form.
const joinUsernameHint = "2 to 40 letters, numbers, underscores or hyphens."

// joinStore keeps pending accounts on the users table for comfylib join.
// Pending is join_nonce IS NOT NULL. The database has one connection, so
// each transaction below runs alone.
type joinStore struct{ db *sql.DB }

func (s *Store) joinStore() joinStore { return joinStore{db: s.DB} }

var _ join.Store = joinStore{}

// Create makes a pending account in one transaction, refusing a username
// any account holds (usernames compare without case) and refusing once
// limit live requests wait.
func (j joinStore) Create(ctx context.Context, account join.NewAccount, limit int) (join.Request, error) {
	if !account.Identity.IsZero() || account.PasswordHash == "" {
		return join.Request{}, fmt.Errorf("tidings makes no accounts through a provider: %w", join.ErrConfig)
	}
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return join.Request{}, err
	}
	defer func() { _ = tx.Rollback() }() // a no-op after Commit
	var taken bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE username=?)", account.Username).Scan(&taken); err != nil {
		return join.Request{}, err
	}
	if taken {
		return join.Request{}, join.ErrTaken
	}
	var waiting int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE join_nonce IS NOT NULL AND join_requested_at>?",
		account.Requested.Add(-join.Lifetime).Unix()).Scan(&waiting); err != nil {
		return join.Request{}, err
	}
	if waiting >= limit {
		return join.Request{}, join.ErrPaused
	}
	var id int64
	if err = tx.QueryRowContext(ctx, `INSERT INTO users(username,password,owner,join_nonce,join_requested_at,join_message,join_via)
 VALUES(?,?,0,?,?,?,?) RETURNING id`, account.Username, []byte(account.PasswordHash), account.Nonce, account.Requested.Unix(),
		account.Message, account.Via).Scan(&id); err != nil {
		return join.Request{}, err
	}
	if err = tx.Commit(); err != nil {
		return join.Request{}, err
	}
	return join.Request{ID: id, Username: account.Username, Message: account.Message, Via: account.Via,
		Requested: account.Requested, Nonce: account.Nonce, State: join.Pending}, nil
}

const joinColumns = `id,username,join_nonce,join_requested_at,join_message,join_via,join_approved_at,coalesce(join_approved_by,0)`

type joinScanner interface{ Scan(...any) error }

// scanJoin reads joinColumns into a Request: a pending account with every
// field, a member who joined by request with their record, or any other
// member with only id and username.
func scanJoin(row joinScanner) (join.Request, error) {
	var r join.Request
	var nonce sql.NullString
	var requested, approved sql.NullInt64
	var message, via string
	var approver int64
	if err := row.Scan(&r.ID, &r.Username, &nonce, &requested, &message, &via, &approved, &approver); err != nil {
		return join.Request{}, err
	}
	r.State = join.Member
	switch {
	case nonce.Valid:
		r.State, r.Nonce = join.Pending, nonce.String
	case !approved.Valid:
		return r, nil
	default:
		r.Approved, r.Approver = time.Unix(approved.Int64, 0).UTC(), approver
	}
	r.Message, r.Via = message, via
	if requested.Valid {
		r.Requested = time.Unix(requested.Int64, 0).UTC()
	}
	return r, nil
}

func (j joinStore) Lookup(ctx context.Context, id int64) (join.Request, error) {
	r, err := scanJoin(j.db.QueryRowContext(ctx, "SELECT "+joinColumns+" FROM users WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return join.Request{}, join.ErrNotFound
	}
	return r, err
}

func (j joinStore) List(ctx context.Context, since time.Time) ([]join.Request, error) {
	rows, err := j.db.QueryContext(ctx, "SELECT "+joinColumns+` FROM users
 WHERE join_nonce IS NOT NULL AND join_requested_at>? ORDER BY join_requested_at,id`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // read-only; rows.Err reports failures
	var out []join.Request
	for rows.Next() {
		r, err := scanJoin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (j joinStore) Count(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := j.db.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE join_nonce IS NOT NULL AND join_requested_at>?", since.Unix()).Scan(&n)
	return n, err
}

// Approve makes a live pending account an ordinary member in one
// statement. It never touches owner and keeps the request as the record.
func (j joinStore) Approve(ctx context.Context, key join.Key, approver int64, at, since time.Time) (bool, error) {
	return affectedOne(j.db.ExecContext(ctx, `UPDATE users SET join_nonce=NULL,join_approved_by=?3,join_approved_at=?4
 WHERE id=?1 AND join_nonce=?2 AND join_requested_at>?5`, key.ID, key.Nonce, approver, at.Unix(), since.Unix()))
}

// Remove deletes a pending account whose nonce matches, never a member.
func (j joinStore) Remove(ctx context.Context, key join.Key) (bool, error) {
	return affectedOne(j.db.ExecContext(ctx, "DELETE FROM users WHERE id=? AND join_nonce=?", key.ID, key.Nonce))
}

// Expire deletes every pending account requested at or before before.
func (j joinStore) Expire(ctx context.Context, before time.Time) (int, error) {
	result, err := j.db.ExecContext(ctx, "DELETE FROM users WHERE join_nonce IS NOT NULL AND join_requested_at<=?", before.Unix())
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return int(n), err
}

func affectedOne(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// AskToJoin reports whether the owner lets people ask to join.
func (s *Store) AskToJoin(ctx context.Context) (bool, error) {
	var on bool
	err := s.DB.QueryRowContext(ctx, "SELECT ask_to_join FROM instance_options WHERE id=1").Scan(&on)
	return on, err
}

// SetAskToJoin turns requests to join on or off. Only an active owner can;
// otherwise it returns sql.ErrNoRows and changes nothing.
func (s *Store) SetAskToJoin(ctx context.Context, actor int64, on bool) error {
	return changedOne(s.DB.ExecContext(ctx, `UPDATE instance_options SET ask_to_join=? WHERE id=1
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)`, on, actor))
}

// joinMode is the sign-up mode join sees. Tidings offers two: invitation
// only, and requests when the owner turns them on. Invitations work in both.
func (s *Store) joinMode(ctx context.Context) (join.Mode, error) {
	on, err := s.AskToJoin(ctx)
	if err != nil {
		return "", err
	}
	if on {
		return join.ModeRequests, nil
	}
	return join.ModeInviteOnly, nil
}

// JoinLimits returns the owner's two limits for requests to join.
func (s *Store) JoinLimits(ctx context.Context) (join.Limits, error) {
	var l join.Limits
	err := s.DB.QueryRowContext(ctx, "SELECT join_waiting_limit,join_hourly_limit FROM instance_options WHERE id=1").Scan(&l.Waiting, &l.PerHour)
	return l, err
}

// SetJoinLimits stores the owner's limits. Only an active owner can; it
// returns join.ErrLimits for limits outside their bounds.
func (s *Store) SetJoinLimits(ctx context.Context, actor int64, l join.Limits) error {
	if !l.Valid() {
		return join.ErrLimits
	}
	return changedOne(s.DB.ExecContext(ctx, `UPDATE instance_options SET join_waiting_limit=?,join_hourly_limit=? WHERE id=1
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)`, l.Waiting, l.PerHour, actor))
}

// joinUsername is the request form's username rule: the same as an
// invitation's, in a sentence the form shows.
func joinUsername(username string) error {
	if !usernameRE.MatchString(username) {
		return join.Problem("Usernames are " + joinUsernameHint)
	}
	return nil
}

func hashJoinPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

// now is the clock requests to join use; tests move it with joinSkew.
func (a *App) now() time.Time { return time.Now().Add(time.Duration(a.joinSkew.Load())) }

// newJoin wires comfylib join to the users table, the owner's settings and
// the Tidings layout.
func (a *App) newJoin() error {
	secret, err := keyfile.LoadOrCreate(filepath.Join(a.Store.Directory, joinTicketKey), 32, keyfile.Hex)
	if err != nil {
		return fmt.Errorf("join ticket key: %w", err)
	}
	a.requests, err = join.New(join.Config{
		Store: a.Store.joinStore(), Mode: a.Store.joinMode, Hash: hashJoinPassword, Username: joinUsername,
		Secret: secret, Limits: a.Store.JoinLimits, Taken: joinTaken, Now: a.now,
	})
	if err != nil {
		return err
	}
	a.joinPages, err = a.requests.Pages(join.PagesConfig{
		Prefix: joinPrefix, SignIn: "/login", Cookie: "tidings", Secure: a.config.SecureCookies,
		RateKey: a.clientKey, Site: "Tidings", UsernameHint: joinUsernameHint, Layout: a.joinLayout, From: a.shareLinkSource,
	})
	return err
}

// joinLayout shows a join page inside the Tidings layout, signed out.
func (a *App) joinLayout(w http.ResponseWriter, r *http.Request, status int, title string, content template.HTML) {
	if err := a.renderPage(w, r, a.withPageData(r, page{Title: title, Kind: "ask", JoinContent: content}), status); err != nil {
		slog.ErrorContext(r.Context(), "render a join page", "error", err)
		http.Error(w, "Something went wrong", http.StatusInternalServerError)
	}
}

// isJoinPath reports whether r is for the request form or waiting page.
func isJoinPath(path string) bool {
	return path == joinPrefix || strings.HasPrefix(path, joinPrefix+"/")
}

// expireJoinRequests deletes requests nobody answered within 30 days.
func (a *App) expireJoinRequests(ctx context.Context) {
	if n, err := a.requests.Expire(ctx); err != nil {
		slog.WarnContext(ctx, "expire requests to join", "error", err)
	} else if n > 0 {
		slog.InfoContext(ctx, "expired unanswered requests to join", "count", n)
	}
}

// joinPanel is the requests part of the members panel under Admin.
type joinPanel struct {
	Enabled bool
	// LimitsOpen opens the limits form to show its error or notice.
	LimitsOpen    bool
	Queue, Limits template.HTML
}

// fillJoinPanel builds the owner's switch, queue and limits form.
func (a *App) fillJoinPanel(r *http.Request, p *page, limitsError string) error {
	ctx := r.Context()
	a.expireJoinRequests(ctx)
	on, err := a.Store.AskToJoin(ctx)
	if err != nil {
		return err
	}
	list, err := a.requests.List(ctx)
	if err != nil {
		return err
	}
	labels, err := a.Store.requestLabels(ctx, list)
	if err != nil {
		return err
	}
	limits, err := a.requests.Limits(ctx)
	if err != nil {
		return err
	}
	paused, err := a.requests.Paused(ctx)
	if err != nil {
		return err
	}
	times := displaytime.New(preferredTimezone(r))
	notice := map[string]string{"request-approved": "Request approved. They can sign in now.",
		"request-declined": "Request declined. The account was deleted.",
		"request-gone":     "That request is no longer waiting."}[r.URL.Query().Get("notice")]
	limitsNotice := ""
	if r.URL.Query().Get("notice") == "join-limits" {
		limitsNotice = "Limits saved."
	}
	p.JoinPanel = &joinPanel{
		Enabled: on, LimitsOpen: limitsError != "" || limitsNotice != "",
		Queue: join.Queue{Requests: list, Action: "/admin/requests", CSRFField: "csrf", CSRF: current(r).CSRF,
			Labels: labels, Now: a.now(), Times: times, Notice: notice, Paused: paused && on}.HTML(),
		Limits: join.LimitsForm{Action: "/admin/requests/limits", CSRFField: "csrf", CSRF: current(r).CSRF, Limits: limits,
			Error: limitsError, Notice: limitsNotice}.HTML(),
	}
	return nil
}

// saveAskToJoin is the owner's "Let people ask to join" switch.
func (a *App) saveAskToJoin(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	values := r.PostForm["enabled"]
	if len(values) > 1 || len(values) == 1 && values[0] != "true" {
		a.bad(w, r, "Choose whether people may ask to join")
		return
	}
	err := a.Store.SetAskToJoin(r.Context(), current(r).User.ID, len(values) == 1)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin?notice=ask-to-join#join-requests", http.StatusSeeOther)
}

// saveJoinLimits stores the owner's two limits from join.LimitsForm.
func (a *App) saveJoinLimits(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	limits, err := join.ParseLimitsForm(r.PostForm)
	if err == nil {
		err = a.Store.SetJoinLimits(r.Context(), current(r).User.ID, limits)
	}
	switch {
	case errors.Is(err, join.ErrLimits):
		a.adminPage(w, r, http.StatusBadRequest, adminTrouble{Limits: join.ErrLimits.Error()})
		return
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	case err != nil:
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin?notice=join-limits#join-requests", http.StatusSeeOther)
}

// decideRequest applies an owner's Approve or Decline from the queue. The
// owner is recorded as the approver. A request already answered, withdrawn
// or expired, or an id that is not a pending account, changes nothing.
func (a *App) decideRequest(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	if !u.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	d, err := join.ParseDecision(r.PostForm)
	if err != nil {
		a.bad(w, r, "Choose Approve or Decline for a request")
		return
	}
	err = a.requests.Decide(r.Context(), d, u.ID)
	switch {
	case errors.Is(err, join.ErrNotFound):
		http.Redirect(w, r, "/admin?notice=request-gone#join-requests", http.StatusSeeOther)
	case err != nil:
		a.fail(w, r, err)
	case d.Action == join.Approve:
		http.Redirect(w, r, "/admin?notice=request-approved#join-requests", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/admin?notice=request-declined#join-requests", http.StatusSeeOther)
	}
}
