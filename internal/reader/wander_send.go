// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"
)

// sharePage keeps a page for its sender and sends it, or does neither. The
// page does not go on the sender's Saved shelf, so Tidings deletes it once
// nobody it was sent to has it anymore.
func (s *Store) sharePage(ctx context.Context, sender int64, address, title string, page fetchedArticle, recipients []int64, note string, now time.Time) error {
	note, err := checkShare(sender, recipients, note)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	id, err := insertPage(ctx, tx, sender, address, address, Entry{
		Title: cmp.Or(cleanTitle(title, savedPageTitle), cleanTitle(page.Title, savedPageTitle), addressTitle(address)),
		Body:  page.Text, BodyHTML: page.HTML, ImageURL: page.ImageURL, Published: now.Unix(),
		Source: siteName(cmp.Or(page.Address, address)), FullStory: page.Text != "",
		PartialStory: page.Partial, DeclaredWords: page.DeclaredWords, PageDate: page.Date,
	}, now)
	if err != nil {
		return err
	}
	if err := insertShares(ctx, tx, sender, id, recipients, note, now); err != nil {
		return err
	}
	return tx.Commit()
}

// sendFromWander serves POST /wander/send: it sends the page a small site
// showed to other members. Only a page Wander has can be sent, so this never
// fetches an address of someone's choosing.
func (a *App) sendFromWander(w http.ResponseWriter, r *http.Request) {
	uid := current(r).User.ID
	web, err := a.memberWeb(r.Context(), uid, time.Now())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	site := web.bySite[r.PostForm.Get("site")]
	if len(r.PostForm["site"]) != 1 || len(r.PostForm["url"]) != 1 || site == nil {
		a.bad(w, r, "Choose a page from Wander")
		return
	}
	at := slices.IndexFunc(site.Stories, func(story webStory) bool { return story.URL == r.PostForm.Get("url") })
	if at < 0 {
		a.bad(w, r, "That site has newer pages now. Go back to Wander and choose again")
		return
	}
	story := site.Stories[at]
	address, err := pageAddress(story.URL)
	if err != nil {
		a.bad(w, r, "Choose a page from Wander")
		return
	}
	recipients, note, err := readShare(r)
	if err == nil {
		// Before asking the site for anything.
		_, err = checkShare(uid, recipients, note)
	}
	if a.shareFailed(w, r, err) {
		return
	}
	did := "wander-sent"
	id, err := a.Store.readablePage(r.Context(), uid, address)
	if err == nil && id != 0 {
		err = a.Store.shareStory(r.Context(), uid, id, recipients, note, time.Now())
	} else if err == nil {
		// Leaving while the page loads still sends it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), savedPageWait)
		defer cancel()
		article, problem := a.fetchPage(ctx, address)
		if problem != "" {
			did = "wander-sent-link"
		}
		err = a.Store.sharePage(context.WithoutCancel(r.Context()), uid, address, story.Title, article, recipients, note, time.Now())
	}
	if errors.Is(err, errSavedPages) {
		a.bad(w, r, err.Error())
		return
	}
	if a.shareFailed(w, r, err) {
		return
	}
	if discoveryPage(r) == "" {
		http.Redirect(w, r, wanderPath+"?notice="+did, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, afterFollowing(r, did), http.StatusSeeOther)
}
