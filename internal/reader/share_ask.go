// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/token"
)

// A share link can also let whoever opens it ask to join, or join straight
// away. The member who makes the link chooses, each time.
//
// Asking needs an owner who takes requests, and an owner still answers each
// one. The request keeps the link's public prefix, and the owners' queue
// looks up whose link it was.
//
// Joining straight away is for owners, the only members who can invite
// people. Such a link has an ordinary invitation for each place, tied to it,
// so the places show under Invitations, each admits one person, and they end
// when the link does. The link itself is the code.

// An owner also has to allow it for the whole site, which starts off. Turning
// it off stops links already out there letting people in.

var (
	errShareLinkInvite = errors.New("only an owner can let people join by link")
	errLinkPlacesOff   = errors.New("links that let people join straight away are turned off")
)

// LinkPlacesEnabled reports the owners' switch for links that let people join
// straight away.
func (s *Store) LinkPlacesEnabled(ctx context.Context) (bool, error) {
	var on bool
	err := s.DB.QueryRowContext(ctx, "SELECT link_places FROM instance_options WHERE id=1").Scan(&on)
	return on, err
}

// SetLinkPlaces changes the switch; only an active owner may.
func (s *Store) SetLinkPlaces(ctx context.Context, actor int64, on bool) error {
	return changedOne(s.DB.ExecContext(ctx, `UPDATE instance_options SET link_places=? WHERE id=1
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)`, on, actor))
}

// shareJoin is the line at the foot of a shared story, or nothing when the
// link's maker chose neither or it would not work now.
func (a *App) shareJoin(ctx context.Context, link sharelink.Link, presented string) (sharelink.JoinLine, error) {
	const text = "Want to read here too?"
	switch {
	case link.Places() > 0:
		left, err := a.Store.placesLeft(ctx, link.ID)
		if err != nil || left == 0 {
			return sharelink.JoinLine{}, err
		}
		return sharelink.JoinLine{Text: text, Label: "Join", URL: "/join?" + url.Values{"code": {presented}}.Encode()}, nil
	case link.Asks():
		open, err := a.requests.Open(ctx)
		if err != nil || !open {
			return sharelink.JoinLine{}, err
		}
		return sharelink.JoinLine{Text: text, URL: joinPrefix + "?" + url.Values{join.FieldLink: {presented}}.Encode()}, nil
	}
	return sharelink.JoinLine{}, nil
}

// joinChoice is what the member may offer on a share link right now.
func (a *App) joinChoice(ctx context.Context, u User) (sharelink.JoinChoice, error) {
	open, err := a.requests.Open(ctx)
	if err != nil || !u.Owner {
		return sharelink.JoinChoice{Ask: open}, err
	}
	places, err := a.Store.LinkPlacesEnabled(ctx)
	return sharelink.JoinChoice{Ask: open, Invite: places}, err
}

// makePlaces makes one invitation for each place a new link offers, in the
// transaction that stores the link. Nobody ever holds their codes: the link
// stands in for them.
func makePlaces(ctx context.Context, tx *sql.Tx, link sharelink.Link) error {
	places := link.Places()
	if places == 0 {
		return nil
	}
	var owner, on bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0),
 EXISTS(SELECT 1 FROM instance_options WHERE id=1 AND link_places=1)`, link.Member).Scan(&owner, &on); err != nil {
		return err
	}
	if !owner {
		return errShareLinkInvite
	}
	if !on {
		return errLinkPlacesOff
	}
	for range places {
		_, digest := token.New()
		if _, err := tx.ExecContext(ctx, "INSERT INTO invites(token,expires,share_link_id) VALUES(?,?,?)", digest, link.Expires.Unix(), link.ID); err != nil {
			return err
		}
	}
	return nil
}

// openPlace selects the invitations a working link still offers. It needs
// the link's id and the time. The maker must still be an owner, and the switch on.
const openPlace = `SELECT i.token FROM invites i JOIN share_links l ON l.id=i.share_link_id JOIN users u ON u.id=l.user_id
 WHERE l.id=? AND l.revoked_at IS NULL AND u.owner=1 AND u.suspended=0 AND i.used=0 AND i.revoked=0 AND i.expires>?
 AND EXISTS(SELECT 1 FROM instance_options WHERE id=1 AND link_places=1)`

func (s *Store) placesLeft(ctx context.Context, link int64) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM ("+openPlace+")", link, time.Now().Unix()).Scan(&n)
	return n, err
}

// joinWithCode makes an account with an invitation code, or with a share
// link that has a place left.
func (a *App) joinWithCode(ctx context.Context, code, username, password string) error {
	link, err := a.links.Resolve(ctx, code)
	switch {
	case errors.Is(err, sharelink.ErrUnavailable):
		return a.Store.Join(ctx, code, username, password)
	case err != nil:
		return err
	}
	return a.Store.joinByLink(ctx, link.ID, username, password)
}

// shareLinkSource looks up the share link somebody asking to join came from.
// A link that no longer works, or never let people ask, counts for nothing.
func (a *App) shareLinkSource(ctx context.Context, presented string) (join.Source, error) {
	link, err := a.links.Resolve(ctx, presented)
	if errors.Is(err, sharelink.ErrUnavailable) || err == nil && !link.Asks() {
		return join.Source{}, join.ErrNotFound
	}
	if err != nil {
		return join.Source{}, err
	}
	from, err := a.Store.shareLinkFrom(ctx, link.Prefix)
	if err != nil {
		return join.Source{}, err
	}
	if from == "" {
		return join.Source{}, join.ErrNotFound
	}
	return join.Source{Via: join.LinkVia(link.Prefix), Text: from}, nil
}

// shareLinkFrom names a link by its maker and story, or returns nothing for
// one that is gone. The title is quoted, so it cannot pass for Tidings' own
// words.
func (s *Store) shareLinkFrom(ctx context.Context, prefix string) (string, error) {
	var maker, title string
	err := s.DB.QueryRowContext(ctx, `SELECT u.username,e.title FROM share_links l JOIN entries e ON e.id=l.entry_id JOIN users u ON u.id=l.user_id
 WHERE l.prefix=?`, prefix).Scan(&maker, &title)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("name a share link: %w", err)
	}
	return maker + "’s link to “" + title + "”", nil
}

// requestLabels names where each waiting request came from.
func (s *Store) requestLabels(ctx context.Context, requests []join.Request) (map[string]string, error) {
	labels := map[string]string{"form": "Ask to join page"}
	for _, r := range requests {
		prefix, ok := join.ParseLinkVia(r.Via)
		if !ok {
			continue
		}
		from, err := s.shareLinkFrom(ctx, prefix)
		if err != nil {
			return nil, err
		}
		if from != "" {
			labels[r.Via] = from
		}
	}
	return labels, nil
}

// includedHighlights counts the highlights among a link's include values.
func includedHighlights(include string) int {
	n := 0
	for _, value := range strings.Fields(include) {
		if _, ok := highlightID(value); ok {
			n++
		}
	}
	return n
}
