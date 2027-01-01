package reader

import (
	"context"
	"database/sql"
	"errors"
	comfypassword "github.com/airencracken/comfylib/password"
	"github.com/airencracken/comfylib/ratelimit"
	"regexp"
	"sync"
	"time"

	"github.com/airencracken/comfylib/invitation"
	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/token"
	"golang.org/x/crypto/bcrypt"
)

var usernameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{2,40}$`)
var ErrCredentials = errors.New("check your username and password")

// ErrInvitation means an invitation link is invalid, expired, used or revoked.
var ErrInvitation = errors.New("invitation is invalid, expired, or already used")

func checkPassword(hash []byte, password string) error {
	return bcrypt.CompareHashAndPassword(hash, []byte(password))
}

// currentPasswordMatches reports whether password is the member's current
// password. Sensitive account changes ask for it even with a session.
func (s *Store) currentPasswordMatches(ctx context.Context, user int64, password string) (bool, error) {
	var hash []byte
	if err := s.DB.QueryRowContext(ctx, "SELECT password FROM users WHERE id=?", user).Scan(&hash); err != nil {
		return false, err
	}
	return checkPassword(hash, password) == nil, nil
}

func ValidateCredentials(username, secret string) error {
	if !usernameRE.MatchString(username) {
		return errors.New("username must be 2–40 letters, numbers, underscores or hyphens")
	}
	// Comfylib owns the shared rule: 12 characters, at most 72 bytes.
	if err := comfypassword.Validate(secret); err != nil {
		return err
	}
	return nil
}

func (s *Store) CreateOwner(ctx context.Context, username, password string) error {
	if err := ValidateCredentials(username, password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, "INSERT INTO users(username,password,owner) VALUES(?,?,1)", username, hash)
	return err
}

// SetPassword changes a member's password, as the member does under Your
// account. It signs out every session and, through a trigger, revokes the
// reading token, but keeps the member's share links: those are stories the
// member chose to publish, not ways to sign in.
func (s *Store) SetPassword(ctx context.Context, username, password string) error {
	return s.setPassword(ctx, username, password, false)
}

// ResetPassword is SetPassword for recovering an account, as
// "tidings set-password" does when a member has lost their password or it
// may be known to someone else. It also revokes the member's working share
// links in the same transaction, since whoever had the account could have
// published stories with it.
func (s *Store) ResetPassword(ctx context.Context, username, password string) error {
	return s.setPassword(ctx, username, password, true)
}

func (s *Store) setPassword(ctx context.Context, username, password string, revokeLinks bool) error {
	if err := ValidateCredentials(username, password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE users SET password=? WHERE username=?", hash, username)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=(SELECT id FROM users WHERE username=?)", username); err != nil {
		return err
	}
	if revokeLinks {
		now := time.Now().Unix()
		if _, err = tx.ExecContext(ctx, `UPDATE share_links SET revoked_at=max(?,created_at)
 WHERE user_id=(SELECT id FROM users WHERE username=?) AND revoked_at IS NULL AND expires_at>?`, now, username, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Login(ctx context.Context, username, password string) (string, error) {
	id, hash, err := s.checkCredentials(ctx, username, password)
	if err != nil {
		return "", err
	}
	return s.passwordSession(ctx, id, hash)
}

func (s *Store) checkCredentials(ctx context.Context, username, password string) (int64, string, error) {
	if !comfypassword.Fits(password) {
		return 0, "", ErrCredentials
	}
	var id int64
	var hash []byte
	var pending bool
	err := s.DB.QueryRowContext(ctx, "SELECT id,password,join_nonce IS NOT NULL FROM users WHERE username=? AND suspended=0", username).Scan(&id, &hash, &pending)
	if err != nil && err != sql.ErrNoRows {
		return 0, "", err
	}
	if err == sql.ErrNoRows {
		hash = []byte("$2a$10$7EqJtq98hPqEX7fNZaFWoO5Uj3G1QYtO.JcH6r1e1V9x1sJzHth5q")
	}
	compare := bcrypt.CompareHashAndPassword(hash, []byte(password))
	if err != nil || compare != nil {
		return 0, "", ErrCredentials
	}
	// A pending account proved its password, but it is not a member yet:
	// the sign-in page sends it to the waiting page instead of a session.
	if pending {
		return id, "", join.ErrPending
	}
	return id, string(hash), nil
}

func (s *Store) passwordSession(ctx context.Context, id int64, hash string) (string, error) {
	raw, digest := token.New()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires<=?", time.Now().Unix()); err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO sessions(token,user_id,expires) SELECT ?,id,? FROM users WHERE id=? AND CAST(password AS TEXT)=? AND suspended=0 AND join_nonce IS NULL", digest, time.Now().Add(30*24*time.Hour).Unix(), id, hash)
	if err != nil {
		return "", err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if count != 1 {
		return "", ErrCredentials
	}
	return raw, tx.Commit()
}

func (s *Store) Session(ctx context.Context, raw string) (User, error) {
	var u User
	if len(raw) != 64 {
		return u, sql.ErrNoRows
	}
	err := s.DB.QueryRowContext(ctx, `SELECT u.id,u.username,u.owner,u.group_optin,u.keyboard_shortcuts,coalesce(o.auto_fetch,0),coalesce(o.auto_read,1),coalesce(l.page_width,'standard')
FROM users u JOIN sessions s ON s.user_id=u.id LEFT JOIN reading_options o ON o.user_id=u.id LEFT JOIN reader_layouts l ON l.user_id=u.id
WHERE s.token=? AND s.expires>? AND u.suspended=0 AND u.join_nonce IS NULL`, token.Hash(raw), time.Now().Unix()).Scan(&u.ID, &u.Username, &u.Owner, &u.GroupOptin, &u.KeyboardShortcuts, &u.AutoFetch, &u.AutoRead, &u.LayoutWidth)
	return u, err
}

func (s *Store) Invite(ctx context.Context) (string, error) {
	return s.inviteFor(ctx, invitation.DefaultLifetimeDays)
}

func (s *Store) inviteFor(ctx context.Context, days int) (string, error) {
	if days < 0 || days > invitation.MaxLifetimeDays {
		return "", errInviteLifetime
	}
	raw, digest := token.New()
	// Preserve the required integer column and existing expired timestamps.
	expires := int64(-1)
	if deadline := invitation.ExpiresAt(time.Now(), days); deadline != nil {
		expires = deadline.Unix()
	}
	_, err := s.DB.ExecContext(ctx, "INSERT INTO invites(token,expires) VALUES(?,?)", digest, expires)
	return raw, err
}

func (s *Store) Join(ctx context.Context, code, username, password string) error {
	return s.joinInvited(ctx, "?", []any{token.Hash(code)}, username, password)
}

// joinByLink makes an account in one of the places a share link offers.
func (s *Store) joinByLink(ctx context.Context, link int64, username, password string) error {
	return s.joinInvited(ctx, "("+openPlace+" LIMIT 1)", []any{link, time.Now().Unix()}, username, password)
}

// joinInvited uses up the invitation that which, a constant SQL expression
// over args, names, and makes the account, in one transaction.
func (s *Store) joinInvited(ctx context.Context, which string, args []any, username, password string) error {
	if err := ValidateCredentials(username, password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE invites SET used=1 WHERE token="+which+" AND used=0 AND revoked=0 AND (expires=-1 OR expires>?)", append(args, time.Now().Unix())...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrInvitation
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO users(username,password) VALUES(?,?)", username, hash); err != nil {
		return errors.New("that username is already taken")
	}
	return tx.Commit()
}

type limiter struct {
	once   sync.Once
	shared *ratelimit.Window
}

func (l *limiter) allow(key string) bool {
	l.once.Do(func() {
		l.shared = ratelimit.NewWindow(ratelimit.WindowConfig{Attempts: 20, Interval: 15 * time.Minute, Capacity: 4096, RejectNew: true})
	})
	ok, _ := l.shared.Allow(key)
	return ok
}
