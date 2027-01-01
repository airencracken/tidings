// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/comfylib/analytics"
	"github.com/airencracken/comfylib/displaytime"
	"github.com/airencracken/comfylib/ratelimit"
	"github.com/airencracken/comfylib/sharelink"
)

// Visitors of share links are limited per client network: a reader opening
// a few links never notices, and guessing tokens is hopeless anyway.
const (
	shareVisitsPerHour = 600
	shareVisitBurst    = 60
)

// shareLinkView is the story page's "Share by link" panel.
type shareLinkView struct {
	Enabled bool
	Open    bool
	Form    template.HTML
	Copy    template.HTML
	List    template.HTML
	// Summary says the visitor would get only the feed's summary.
	Summary bool
	// LinkOnly says there is no text to show, only a saved page's address.
	LinkOnly bool
}

// newShareLinks connects comfylib's sharelink package to the store.
func (a *App) newShareLinks() (*sharelink.Links, error) {
	return sharelink.New(sharelink.Config{
		Scheme:  shareLinkScheme,
		Store:   a.Store.shareLinks(),
		Enabled: a.Store.OutsideSharingEnabled,
		Available: func(ctx context.Context, link sharelink.Link) (bool, error) {
			id, ok := storyID(link.Item)
			if !ok {
				return false, nil
			}
			return a.Store.storyShareableBy(ctx, id, link.Member)
		},
		// 10 working links per story and 100 per member.
		Limits: func(sharelink.Item) sharelink.Limits { return sharelink.DefaultLimits() },
	})
}

// sharePage is how the public page looks: Tidings' stylesheets and the site
// palette, and nothing about the household.
func (a *App) sharePage(ctx context.Context) sharelink.Page {
	palette, _ := a.Store.SitePalette(ctx) // a missing palette falls back to the default colors
	origin, err := PublicOrigin(a.config.BaseURL, a.config.PlainHTTP)
	if err != nil {
		origin = "" // without a public address there is no link preview
	}
	return sharelink.Page{
		Origin:      origin,
		Stylesheets: []string{"/static/style.css", "/static/comfyware/palettes.css", "/static/comfyware/components.css"},
		Palette:     palette,
	}
}

// publicShareHandler serves GET and HEAD /share/{token}.
func (a *App) publicShareHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text := sharelink.WantsText(r)
		token := r.PathValue("token")
		card := func(ctx context.Context, link sharelink.Link) (sharelink.Card, error) {
			return a.shareCard(ctx, link, token, text)
		}
		sharelink.Public{Links: a.links, Card: card, Page: a.sharePage(r.Context())}.ServeHTTP(w, r)
	})
}

// serveShareLink answers the public share route outside the signed-in area:
// no session is read and no cookie set. Visits are rate limited per client.
func (a *App) serveShareLink(w http.ResponseWriter, r *http.Request) {
	limit := a.shareLimit
	if isShareSubpath(r.URL.Path) {
		limit = a.shareImageLimit
	}
	if ok, retry := limit.Allow(a.clientKey(r)); !ok {
		a.recordSecurity(r, analytics.RecordRateLimited)
		sharelink.SetHeaders(w.Header(), sharelink.BasePolicy())
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(retry.Seconds()))))
		http.Error(w, "Too many requests. Try again shortly.", http.StatusTooManyRequests)
		return
	}
	a.activityHandler.ServeHTTP(w, r)
}

// shareCard is what a visitor sees for a working link: the full story when
// the sharer has one, fetched or sent whole by the feed, otherwise a preview, with the highlights
// the sharer chose either way. When the owner has turned feed images on, the
// page shows the story's images that Tidings already cached, through the
// link's own image route; the page loads nothing from other sites and a
// visit never makes Tidings fetch an image.
func (a *App) shareCard(ctx context.Context, link sharelink.Link, token string, text bool) (sharelink.Card, error) {
	id, ok := storyID(link.Item)
	if !ok {
		return sharelink.Card{}, sharelink.ErrUnavailable
	}
	e, err := readEntry(ctx, a.Store.DB, link.Member, id)
	if errors.Is(err, sql.ErrNoRows) {
		return sharelink.Card{}, sharelink.ErrUnavailable
	}
	if err != nil {
		return sharelink.Card{}, err
	}
	var summary, sharer string
	err = a.Store.DB.QueryRowContext(ctx, `SELECT e.body,u.username FROM entries e, users u WHERE e.id=? AND u.id=? AND u.suspended=0 AND u.join_nonce IS NULL`, id, link.Member).Scan(&summary, &sharer)
	if errors.Is(err, sql.ErrNoRows) {
		return sharelink.Card{}, sharelink.ErrUnavailable
	}
	if err != nil {
		return sharelink.Card{}, err
	}
	quotes, err := a.Store.sharedQuotes(ctx, link.Member, id, link.Include)
	if err != nil {
		return sharelink.Card{}, err
	}
	card := sharelink.Card{
		Title: e.Title, Source: e.Source, Summary: summary, Quotes: quotes, Sharer: sharer,
		Action: sharelink.Action{Label: "Read the original article", URL: e.URL, External: true},
	}
	// A saved page's date is when it was saved, which is not the visitor's
	// business and would read as when it was written. The day the page itself
	// gives is shown instead, in UTC, which is how the card writes dates.
	if e.SavedPage {
		card.Date, _ = time.Parse(time.DateOnly, e.PageDate)
	} else if e.Published > 0 {
		card.Date = time.Unix(e.Published, 0)
	}
	if text {
		if e.FullStory {
			// Use the article's text, subject to the same preview limit as a feed summary.
			card.Summary = e.Body
		}
		return card, nil
	}
	if card.Join, err = a.shareJoin(ctx, link, token); err != nil {
		return sharelink.Card{}, err
	}
	images, err := a.shareImagesFor(ctx, token)
	if err != nil {
		return sharelink.Card{}, err
	}
	if images != nil {
		card.Image = images.lead(e)
	}
	switch {
	case wholeStory(e) && images != nil:
		card.Body = images.article(e)
	case wholeStory(e):
		card.Body = renderSharedArticle(e)
	default:
		card.Summary = withoutEndLinks(card.Summary)
	}
	if card.Body != "" {
		// The same wrapper as the story page, so an article reads the same.
		card.Body = `<div class="reader-body">` + card.Body + `</div>`
	}
	return card, nil
}

// endLinks are the lines feeds put under a summary as links. On a share
// page the summary is plain text, so there they would lead nowhere.
var endLinks = map[string]bool{
	"comments": true, "source": true, "read comments": true, "read full article": true, "read the full article": true,
	"read the full story": true, "read full story": true, "read more": true, "read the rest": true, "continue reading": true, "keep reading": true,
}

// withoutEndLinks drops such lines from the end of a summary.
func withoutEndLinks(summary string) string {
	rest := strings.TrimSpace(summary)
	for {
		i := strings.LastIndexByte(rest, '\n')
		if i < 0 || !endLinks[strings.ToLower(strings.Trim(rest[i+1:], " \t\r→›»…:.!"))] {
			return rest
		}
		rest = strings.TrimSpace(rest[:i])
	}
}

func shareLinkError(err error) string {
	switch {
	case errors.Is(err, sharelink.ErrItemLimit):
		return fmt.Sprintf("This story already has %d working links. Revoke one to make another.", sharelink.DefaultLimits().PerItem)
	case errors.Is(err, sharelink.ErrMemberLimit):
		return fmt.Sprintf("You already have %d working links. Revoke one to make another.", sharelink.DefaultLimits().PerMember)
	case errors.Is(err, sharelink.ErrDisabled):
		return "Your household owner has turned off sharing by link."
	case errors.Is(err, sharelink.ErrLifetime):
		return sharelink.ErrLifetime.Error()
	case errors.Is(err, sharelink.ErrNote):
		return fmt.Sprintf("Keep the note to %d characters or fewer.", sharelink.MaxNote)
	case errors.Is(err, sharelink.ErrJoin):
		return fmt.Sprintf("Choose how many people can join straight away: 1 to %d.", sharelink.MaxPlaces)
	case errors.Is(err, errShareLinkInvite):
		return "Only an owner can let people join by link."
	case errors.Is(err, errLinkPlacesOff):
		return "Links that let people join straight away are turned off in the admin settings."
	case errors.Is(err, errShareLinkBase):
		return "Sharing by link needs this instance's public HTTPS address. Ask your host to set TIDINGS_BASE_URL."
	case errors.Is(err, sharelink.ErrInclude), errors.Is(err, errShareLinkHighlight):
		return "Choose highlights you made on this story."
	}
	return ""
}

var (
	errShareLinkHighlight = errors.New("choose highlights you made on this story")
	errShareLinkBase      = errors.New("sharing by link needs this instance's public address")
)

// createShareLink makes a link to a story the member can open and shows it
// once on the story page.
func (a *App) createShareLink(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	u := current(r).User
	e, err := a.Store.Entry(r.Context(), u.ID, id)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	for _, field := range []string{sharelink.FieldNote, sharelink.FieldLifetime} {
		if len(r.PostForm[field]) > 1 {
			a.bad(w, r, "Send one "+field+" at a time.")
			return
		}
	}
	in, err := sharelink.ParseForm(r.PostForm)
	highlights, listErr := a.Store.storyHighlights(r.Context(), u.ID, id)
	if listErr != nil {
		a.fail(w, r, listErr)
		return
	}
	if err == nil {
		mine := map[int64]bool{}
		for _, h := range highlights {
			mine[h.ID] = true
		}
		for _, value := range in.Include {
			if hid, ok := highlightID(value); !sharelink.IsJoinInclude(value) && (!ok || !mine[hid]) {
				err = errShareLinkHighlight
				break
			}
		}
	}
	var base string
	if err == nil {
		if base, err = PublicOrigin(a.config.BaseURL, a.config.PlainHTTP); err != nil {
			err = errShareLinkBase
		}
	}
	var created sharelink.Created
	if err == nil {
		created, err = a.links.Create(r.Context(), sharelink.Request{Member: u.ID, Item: storyItem(id), Lifetime: in.Lifetime, Note: in.Note, Include: in.Include})
	}
	if errors.Is(err, errShareLinkMember) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		message := shareLinkError(err)
		if message == "" {
			a.fail(w, r, err)
			return
		}
		a.renderStory(w, r, e, http.StatusBadRequest, func(form *sharelink.Form, _ *shareLinkView) {
			form.Error, form.Note, form.Lifetime = message, in.Note, in.Lifetime.Days
			if i := slices.IndexFunc(in.Include, sharelink.IsJoinInclude); i >= 0 {
				form.Join.Chosen = in.Include[i]
			}
			for i := range form.Options {
				for _, value := range in.Include {
					form.Options[i].Checked = form.Options[i].Checked || form.Options[i].Value == value
				}
			}
		})
		return
	}
	a.renderStory(w, r, e, http.StatusOK, func(_ *sharelink.Form, view *shareLinkView) {
		view.Copy = sharelink.CopyPanel(base + sharePath + created.Token)
	})
}

// shareLinkPanel builds the story page's "Share by link" panel.
func (a *App) shareLinkPanel(ctx context.Context, r *http.Request, e Entry, highlights []highlight, adjust func(*sharelink.Form, *shareLinkView)) (*shareLinkView, error) {
	u := current(r).User
	enabled, err := a.links.Enabled(ctx)
	if err != nil {
		return nil, err
	}
	view := &shareLinkView{Enabled: enabled, Summary: !wholeStory(e), LinkOnly: e.SavedPage && e.Body == ""}
	form := sharelink.Form{Action: fmt.Sprintf("/story/%d/share-link", e.ID), CSRFField: "csrf", CSRF: current(r).CSRF,
		OptionsLegend: "Highlights to include", Submit: "Make a link"}
	if form.Join, err = a.joinChoice(ctx, u); err != nil {
		return nil, err
	}
	for _, h := range highlights {
		form.Options = append(form.Options, sharelink.Option{Value: highlightInclude + strconv.FormatInt(h.ID, 10), Label: "“" + h.Quote + "”"})
	}
	if adjust != nil {
		adjust(&form, view)
		view.Open = true
	}
	if enabled {
		view.Form = form.HTML()
	}
	links, err := a.links.History(ctx, sharelink.Actor{Member: u.ID}, sharelink.Filter{Item: storyItem(e.ID), Limit: 20})
	if err != nil {
		return nil, err
	}
	rows := make([]sharelink.Row, 0, len(links))
	for _, link := range links {
		rows = append(rows, sharelink.Row{Link: link, Title: e.Title, RevokeURL: fmt.Sprintf("/share-links/%d/revoke?return=story", link.ID)})
	}
	if len(rows) > 0 {
		view.List = a.shareLinkList(r, rows, "")
	}
	return view, nil
}

func (a *App) shareLinkList(r *http.Request, rows []sharelink.Row, empty string) template.HTML {
	return sharelink.List{Rows: rows, CSRFField: "csrf", CSRF: current(r).CSRF, Times: displaytime.New(preferredTimezone(r)), Empty: empty}.HTML()
}

// shareLinkRows turns links into list rows. Owner lists name the maker and
// link only the owner's own stories, which the owner can open.
func (a *App) shareLinkRows(r *http.Request, links []sharelink.Link, owner bool, back string) ([]sharelink.Row, error) {
	summaries, err := a.Store.shareLinkSummaries(r.Context(), links)
	if err != nil {
		return nil, err
	}
	me := current(r).User.ID
	rows := make([]sharelink.Row, 0, len(links))
	for _, link := range links {
		summary := summaries[link.ID]
		row := sharelink.Row{Link: link, Title: summary.Title, RevokeURL: fmt.Sprintf("/share-links/%d/revoke?return=%s", link.ID, back)}
		if link.Member == me {
			row.ItemURL = fmt.Sprintf("/story/%d", summary.EntryID)
		}
		if owner {
			row.Member = summary.Maker
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// shareLinksPage lists the member's own links.
func (a *App) shareLinksPage(w http.ResponseWriter, r *http.Request) {
	links, err := a.links.History(r.Context(), sharelink.Actor{Member: current(r).User.ID}, sharelink.Filter{Limit: maxListedShareLinks})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	rows, err := a.shareLinkRows(r, links, false, "links")
	if err != nil {
		a.fail(w, r, err)
		return
	}
	enabled, err := a.links.Enabled(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	actor := sharelink.Actor{Member: current(r).User.ID}
	working, err := a.links.WorkingMine(r.Context(), actor)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	control := sharelink.RevokeAll{Action: "/shared/links/revoke-all", CSRFField: "csrf", CSRF: current(r).CSRF, Working: working}
	control.Notice, control.Error = revokeAllMessages(r)
	body := sharelink.MemberLinks{Enabled: enabled, RevokeAll: control,
		List: sharelink.List{Rows: rows, CSRFField: "csrf", CSRF: current(r).CSRF, Times: displaytime.New(preferredTimezone(r)),
			Empty: "You have not shared any stories by link yet."}}
	p := page{Kind: "share-links", Title: "Your share links", Notice: notice(r)}
	p.ShareLinks = &shareLinkView{Enabled: enabled, List: body.HTML()}
	a.render(w, r, p, http.StatusOK)
}

// revokeAllMessages reads the revoke-all control's flash from the query: the
// count of links a revoke-all stopped, which only words the notice and is
// shown only when it is a count a member could have, or the request to tick
// the confirmation box.
func revokeAllMessages(r *http.Request) (notice, problem string) {
	q := r.URL.Query()
	switch q.Get("notice") {
	case "links-revoked":
		n, err := strconv.Atoi(q.Get("n"))
		if err == nil && n >= 0 && n <= sharelink.DefaultLimits().PerMember {
			return sharelink.RevokedNotice(n), ""
		}
	case "links-confirm":
		return "", sharelink.ErrNotConfirmed.Error()
	}
	return "", ""
}

// revokeAllShareLinks stops every working link the member made, for a
// member who wants a clean slate, such as after changing a password they
// think someone else knew.
// It asks for a ticked confirmation box, and whose links it revokes comes
// only from the session.
func (a *App) revokeAllShareLinks(w http.ResponseWriter, r *http.Request) {
	if err := sharelink.ParseRevokeAll(r.PostForm); err != nil {
		http.Redirect(w, r, "/shared/links?notice=links-confirm#revoke-all", http.StatusSeeOther)
		return
	}
	n, err := a.links.RevokeAllMine(r.Context(), sharelink.Actor{Member: current(r).User.ID})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/shared/links?notice=links-revoked&n="+strconv.Itoa(n), http.StatusSeeOther)
}

// ownerShareLinks fills the admin page's share link section: the switch and
// every member's working links.
func (a *App) ownerShareLinks(r *http.Request, p *page) error {
	enabled, err := a.links.Enabled(r.Context())
	if err != nil {
		return err
	}
	links, err := a.links.List(r.Context(), sharelink.Actor{Member: current(r).User.ID, Owner: true},
		sharelink.Filter{WorkingAt: time.Now(), Limit: maxListedShareLinks})
	if err != nil {
		return err
	}
	rows, err := a.shareLinkRows(r, links, true, "admin")
	if err != nil {
		return err
	}
	places, err := a.Store.LinkPlacesEnabled(r.Context())
	if err != nil {
		return err
	}
	p.ShareLinks = &shareLinkView{
		Enabled: enabled,
		Form: sharelink.Switch{Action: "/admin/share-links", CSRFField: "csrf", CSRF: current(r).CSRF, Enabled: enabled}.HTML() +
			sharelink.Switch{Action: "/admin/share-links/joining", CSRFField: "csrf", CSRF: current(r).CSRF, Enabled: places, Joining: true}.HTML(),
		List: a.shareLinkList(r, rows, "No working share links."),
	}
	return nil
}

// saveOutsideSharing stores the owner's switch for share links.
func (a *App) saveOutsideSharing(w http.ResponseWriter, r *http.Request) {
	a.saveShareSwitch(w, r, "Choose whether members may share stories by link", "outside-sharing", a.Store.SetOutsideSharing)
}

// saveLinkPlaces stores the owner's switch for links that let people join
// straight away.
func (a *App) saveLinkPlaces(w http.ResponseWriter, r *http.Request) {
	a.saveShareSwitch(w, r, "Choose whether share links may admit people without approval", "link-places", a.Store.SetLinkPlaces)
}

func (a *App) saveShareSwitch(w http.ResponseWriter, r *http.Request, unclear, notice string, set func(context.Context, int64, bool) error) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	values := r.PostForm[sharelink.FieldEnabled]
	if len(values) > 1 || len(values) == 1 && values[0] != "1" {
		a.bad(w, r, unclear)
		return
	}
	err := set(r.Context(), current(r).User.ID, sharelink.ParseSwitch(r.PostForm))
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin?notice="+notice+"#share-links", http.StatusSeeOther)
}

// revokeShareLink stops a link working: a member's own, or any for the
// owner. Another member's link answers 404, the same as an unknown one.
func (a *App) revokeShareLink(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	u := current(r).User
	var entry int64
	err = a.Store.DB.QueryRowContext(r.Context(), "SELECT entry_id FROM share_links WHERE id=?", id).Scan(&entry)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		a.fail(w, r, err)
		return
	}
	err = a.links.Revoke(r.Context(), sharelink.Actor{Member: u.ID, Owner: u.Owner}, id)
	if errors.Is(err, sharelink.ErrNotFound) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	target := "/shared/links?notice=link-revoked"
	switch r.URL.Query().Get("return") {
	case "story":
		target = fmt.Sprintf("/story/%d?notice=link-revoked#share-by-link", entry)
	case "admin":
		if u.Owner {
			target = "/admin?notice=link-revoked#share-links"
		}
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func newShareLimit() *ratelimit.Limiter { return ratelimit.New(shareVisitsPerHour, shareVisitBurst) }
