package reader

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/airencracken/comfylib/connect"
	"github.com/airencracken/comfylib/invitation"
)

// PublicOrigin validates shareable origins. Plain HTTP is for local development,
// and for a home network when plain allows it.
func PublicOrigin(raw string, plain connect.PlainHTTP) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("set this instance's public HTTPS address before creating invitations (TIDINGS_BASE_URL)")
	}
	if u.Scheme != "https" {
		if u.Scheme != "http" || strings.EqualFold(u.Hostname(), "localhost") || !plain.Allows(u.Host) {
			return "", errors.New("the public address must use HTTPS; HTTP is allowed only on a loopback IP, or at home with TIDINGS_HOME_HTTP")
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *App) invitations(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	a.renderInvitations(w, r, "", "")
}

var errInviteLifetime = errors.New("enter an expiry from 0 to 3650 days")

func (a *App) createInvitation(r *http.Request) (string, error) {
	if !r.PostForm.Has("expires_days") {
		return a.Store.Invite(r.Context())
	}
	days, err := invitation.ParseLifetimeDays(r.PostForm.Get("expires_days"), 0, invitation.MaxLifetimeDays)
	if err != nil {
		return "", errInviteLifetime
	}
	return a.Store.inviteFor(r.Context(), days)
}

func (a *App) renderInvitations(w http.ResponseWriter, r *http.Request, link, reference string) {
	var b invitation.Browse
	if r.Method == http.MethodGet {
		var err error
		b, err = invitation.ParseBrowse(r.URL.RawQuery)
		if err != nil {
			http.Error(w, "Invalid invitation page.", http.StatusBadRequest)
			return
		}
	}
	list, err := a.Store.invitations(r.Context(), b)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	older := ""
	if len(list) > invitation.PageSize {
		older = b.Older(list[invitation.PageSize].rowID)
		list = list[:invitation.PageSize]
	}
	a.render(w, r, page{InviteBrowse: b, OlderInvites: older, Title: "Invitations", Kind: "invitations", Invite: link, InviteRef: reference, Invitations: list}, http.StatusOK)
}
