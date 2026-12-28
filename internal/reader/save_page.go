// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	savePath = "/save"
	// savedPagesURL is the address of the one internal source that holds
	// every member's saved pages. It is not a web address, so nobody can
	// follow it and nothing fetches it.
	savedPagesURL   = "tidings:saved-pages"
	savedPagesTitle = "Saved pages"
	maxSavedPages   = 5000
	// droppedPageKept is how long a page taken off the Saved shelf can still
	// be put back before Tidings deletes it.
	droppedPageKept = 24 * time.Hour
	savedPageTitle  = 300
	// maxSharedText is the most of a shared message searched for an address.
	maxSharedText = 8 << 10
	// savedPageWait stays under the 15 seconds a shutdown waits.
	savedPageWait = 14 * time.Second
)

// storySource is the name a story's source is shown under: a saved page's
// site, or its feed's title.
const storySource = `coalesce(nullif(e.site,''),f.title)`

// ownPage is a page the reader saved, which stays open to them after they
// take it off their Saved shelf, until it is deleted.
const ownPage = `(e.site<>'' AND e.import_owner=st.user_id)`

var errSavedPages = fmt.Errorf("you have %d saved pages, the most Tidings keeps; remove some you no longer need", maxSavedPages)

// pageAddress is the cleaned public address of a page typed or shared as raw.
func pageAddress(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") && !strings.ContainsFunc(raw, unicode.IsSpace) {
		if host, _, _ := strings.Cut(raw, "/"); strings.Contains(host, ".") && !strings.ContainsAny(host, ":@") {
			raw = "https://" + raw
		}
	}
	return WebURL(CleanArticleURL(raw))
}

// sharedAddress finds the address in what an app shared. Android has no field
// for it, so it usually arrives inside the text or the title. The first
// public address wins; failing that, the first address of any kind, so the
// member sees what is wrong with it.
func sharedAddress(fields ...string) string {
	first := ""
	for _, field := range fields {
		if len(field) > maxSharedText {
			field = strings.ToValidUTF8(field[:maxSharedText], "")
		}
		for _, found := range webAddresses(field) {
			if address, err := pageAddress(found); err == nil {
				return address
			}
			first = cmp.Or(first, found)
		}
	}
	return first
}

// webAddresses lists the http and https addresses in a line of text, without
// the punctuation around them.
func webAddresses(text string) []string {
	var out []string
	for {
		start := addressStart(text)
		if start < 0 {
			return out
		}
		text = text[start:]
		end := strings.IndexFunc(text, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("<>\"“”«»「」", r)
		})
		if end < 0 {
			end = len(text)
		}
		out = append(out, trimAddress(text[:end]))
		text = text[end:]
	}
}

// addressStart is where the first http:// or https:// begins, or -1.
func addressStart(text string) int {
	for i := range len(text) {
		for _, scheme := range []string{"http://", "https://"} {
			if len(text)-i >= len(scheme) && strings.EqualFold(text[i:i+len(scheme)], scheme) {
				return i
			}
		}
	}
	return -1
}

// trimAddress drops the punctuation that ends a sentence, and a closing
// bracket the address did not open.
func trimAddress(address string) string {
	for address != "" {
		last, size := utf8.DecodeLastRuneInString(address)
		switch {
		case strings.ContainsRune(".,;:!?'’…。、，", last):
		case last == ')' && strings.Count(address, ")") > strings.Count(address, "("):
		case last == ']' && strings.Count(address, "]") > strings.Count(address, "["):
		default:
			return address
		}
		address = address[:len(address)-size]
	}
	return address
}

// siteName is the host an address belongs to, as shown for its source.
func siteName(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// readablePage finds a story the member can already read at address: a page
// they saved, one from a source on their shelves, or one sent to them. It
// never looks at what only other members have.
func (s *Store) readablePage(ctx context.Context, uid int64, address string) (int64, error) {
	base, _, _ := strings.Cut(address, "?")
	rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.url FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE substr(e.url,1,length(?))=? AND `+readableStory+`
 ORDER BY coalesce(st.saved,0) DESC,e.import_owner IS NOT NULL,e.id`, uid, base, base, uid, uid, uid)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var link string
		if err := rows.Scan(&id, &link); err != nil {
			return 0, err
		}
		// A feed's link may still carry tracking fields.
		if clean, err := pageAddress(link); err == nil && clean == address {
			return id, nil
		}
	}
	return 0, rows.Err()
}

// addPage stores a page for one member, already saved. If another request
// stored it first, it saves and returns that one.
func (s *Store) addPage(ctx context.Context, uid int64, address, title string, page fetchedArticle, now time.Time) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	id, err := insertPage(ctx, tx, uid, address, address, Entry{
		Title: cmp.Or(cleanTitle(page.Title, savedPageTitle), cleanTitle(title, savedPageTitle), addressTitle(address)),
		Body:  page.Text, BodyHTML: page.HTML, ImageURL: page.ImageURL, Published: now.Unix(),
		Source: siteName(cmp.Or(page.Address, address)), Saved: true, FullStory: page.Text != "",
		PartialStory: page.Partial, DeclaredWords: page.DeclaredWords, PageDate: page.Date,
	}, now)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE states SET saved=1,skipped=0 WHERE user_id=? AND entry_id=?`, uid, id); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE entries SET dropped=0 WHERE id=?`, id); err != nil {
		return 0, err
	}
	if err := recordReading(ctx, tx, uid, id, readingSaved, true, now); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// addressTitle names a page nothing else names.
func addressTitle(address string) string {
	_, rest, _ := strings.Cut(address, "://")
	return cleanTitle(strings.TrimSuffix(rest, "/"), savedPageTitle)
}

// insertPage stores a saved page, its text and its owner's markers, or finds
// the one the member has and leaves it alone. key names the page in the member's exports.
func insertPage(ctx context.Context, tx *sql.Tx, uid int64, address, key string, e Entry, now time.Time) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM entries WHERE import_owner=? AND url=? AND site<>''`, uid, address).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM entries WHERE import_owner=? AND site<>''`, uid).Scan(&count); err != nil {
		return 0, err
	}
	if count >= maxSavedPages {
		return 0, errSavedPages
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO feeds(url,title) VALUES(?,?) ON CONFLICT(url) DO NOTHING`, savedPagesURL, savedPagesTitle); err != nil {
		return 0, err
	}
	dropped := now.Unix()
	if e.Saved {
		dropped = 0
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO entries(feed_id,key,original_key,import_owner,title,url,body,body_html,image_url,published,site,dropped,page_date)
 SELECT f.id,?,?,u.id,?,?,?,?,?,?,?,?,? FROM feeds f JOIN users u ON u.id=? AND u.suspended=0 AND u.join_nonce IS NULL WHERE f.url=? RETURNING id`,
		"page:"+rand.Text(), key, e.Title, address, e.Body, e.BodyHTML, e.ImageURL, e.Published, cmp.Or(e.Source, siteName(address)), dropped, e.PageDate, uid, savedPagesURL).Scan(&id); err != nil {
		return 0, err
	}
	// The text is kept twice, as for a restored story: on the page, for
	// people it is sent to, and as the member's own full copy.
	if e.FullStory {
		declared := 0
		if e.PartialStory {
			declared = e.DeclaredWords
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched,partial,declared_words) VALUES(?,?,?,?,?,?,?)`,
			uid, id, e.Body, e.BodyHTML, now.Unix(), e.PartialStory, declared); err != nil {
			return 0, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO states(user_id,entry_id,read,saved,skipped) VALUES(?,?,?,?,?)`, uid, id, e.Read, e.Saved, e.Skipped && !e.Saved)
	return id, err
}

// restorePage merges a saved page from a personal export.
func restorePage(ctx context.Context, tx *sql.Tx, uid int64, e Entry, now time.Time) error {
	address, err := pageAddress(e.URL)
	if err != nil {
		return err
	}
	e.Title = cmp.Or(cleanTitle(e.Title, savedPageTitle), addressTitle(address))
	e.BodyHTML = articleHTML(e.BodyHTML, address, func(link string) string { return link })
	if e.ImageURL, err = WebURL(e.ImageURL); err != nil {
		e.ImageURL = ""
	}
	// A short link is shown under the site it led to; anything that is not a
	// host name is replaced.
	if site, err := WebURL("https://" + e.Source); err != nil || siteName(site) != e.Source {
		e.Source = ""
	}
	if e.DeclaredWords < 0 || e.DeclaredWords > 500000 {
		e.DeclaredWords = 0
	}
	e.PageDate = pageDay(e.PageDate, now)
	_, err = insertPage(ctx, tx, uid, address, e.Key, e, now)
	return err
}

// updatePage gives a member's own saved page the text just fetched for it,
// a title if it only had its link, and the page's date if it gives one.
func updatePage(ctx context.Context, tx *sql.Tx, uid, id int64, a fetchedArticle) error {
	_, err := tx.ExecContext(ctx, `UPDATE entries SET title=CASE WHEN body='' AND ?1<>'' THEN ?1 ELSE title END,
 image_url=CASE WHEN image_url='' THEN ?2 ELSE image_url END,body=?3,body_html=?4,
 page_date=CASE WHEN ?7<>'' THEN ?7 ELSE page_date END WHERE id=?5 AND import_owner=?6 AND site<>''`,
		cleanTitle(a.Title, savedPageTitle), a.ImageURL, a.Text, a.HTML, id, uid, a.Date)
	return err
}

// deleteDroppedPages deletes pages their owners took off the Saved shelf a
// day ago or more, unless something still uses one: a highlight, a followed
// story, a working share link, or someone it was sent to.
func (s *Store) deleteDroppedPages(ctx context.Context, now time.Time) (int64, error) {
	result, err := s.DB.ExecContext(ctx, `DELETE FROM entries WHERE dropped>0 AND dropped<=? AND site<>''
 AND NOT EXISTS(SELECT 1 FROM states st WHERE st.entry_id=entries.id AND st.saved=1)
 AND NOT EXISTS(SELECT 1 FROM highlights h WHERE h.entry_id=entries.id)
 AND NOT EXISTS(SELECT 1 FROM followed_stories f WHERE f.seed_id=entries.id)
 AND NOT EXISTS(SELECT 1 FROM share_links l WHERE l.entry_id=entries.id AND l.revoked_at IS NULL AND l.expires_at>?)
 AND NOT EXISTS(SELECT 1 FROM shared_stories ss WHERE ss.entry_id=entries.id AND ss.dismissed=0)`,
		now.Add(-droppedPageKept).Unix(), now.Unix())
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (a *App) deleteDroppedPages(ctx context.Context, now time.Time) {
	if _, err := a.Store.deleteDroppedPages(ctx, now); err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "delete removed pages", "error", err)
	}
}

// handOverPages runs before a member is removed. A page they sent that
// someone else saved passes to that person, so it stays on their shelf as a
// story from a source would.
func handOverPages(ctx context.Context, tx *sql.Tx, leaving int64) error {
	const keeper = `SELECT min(st.user_id) FROM states st WHERE st.entry_id=entries.id AND st.saved=1 AND st.user_id<>?1
 AND NOT EXISTS(SELECT 1 FROM entries own WHERE own.import_owner=st.user_id AND own.url=entries.url AND own.site<>'')`
	_, err := tx.ExecContext(ctx, `UPDATE entries SET dropped=0,import_owner=(`+keeper+`)
 WHERE import_owner=?1 AND site<>'' AND (`+keeper+`) IS NOT NULL`, leaving)
	return err
}

// savePageView is the page that saves an address.
type savePageView struct {
	Address string
	// Title came with the address from the app that shared it. It names the
	// page only if the page does not name itself.
	Title string
}

// savePageForm shows the address and a Save button. It saves and fetches
// nothing, so opening a link to it has no effect.
func (a *App) savePageForm(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	view := savePageView{Address: sharedAddress(q.Get("url"), q.Get("text"), q.Get("title"))}
	if view.Address == "" {
		if typed, err := pageAddress(q.Get("url")); err == nil {
			view.Address = typed
		}
	}
	if view.Address != "" {
		view.Title = sharedTitle(q.Get("title"))
	}
	a.render(w, r, page{Title: "Save a web page", Kind: "save", SavePage: view}, http.StatusOK)
}

// sharedTitle is a title an app shared, unless it is only the address.
func sharedTitle(raw string) string {
	if addressStart(raw) >= 0 {
		return ""
	}
	return cleanTitle(raw, savedPageTitle)
}

func (a *App) savePage(w http.ResponseWriter, r *http.Request) {
	for _, field := range []string{"url", "title", "title_for"} {
		if len(r.PostForm[field]) > 1 {
			a.bad(w, r, "Save one page at a time")
			return
		}
	}
	uid, typed := current(r).User.ID, r.PostFormValue("url")
	address, err := pageAddress(typed)
	if err != nil {
		message := err.Error()
		a.render(w, r, page{Title: "Save a web page", Kind: "save", SavePage: savePageView{Address: typed},
			Error: strings.ToUpper(message[:1]) + message[1:] + "."}, http.StatusBadRequest)
		return
	}
	if a.openReadablePage(w, r, uid, address) {
		return
	}
	// Leaving while the page loads, as a phone does after sharing, still
	// saves it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), savedPageWait)
	defer cancel()
	article, problem := a.fetchPage(ctx, address)
	ctx = context.WithoutCancel(r.Context())
	if article.Address != "" && article.Address != address && a.openReadablePage(w, r.WithContext(ctx), uid, article.Address) {
		return
	}
	title := ""
	if r.PostFormValue("title_for") == address {
		title = sharedTitle(r.PostFormValue("title"))
	}
	id, err := a.Store.addPage(ctx, uid, address, title, article, time.Now())
	if errors.Is(err, errSavedPages) {
		message := err.Error()
		a.render(w, r, page{Title: "Save a web page", Kind: "save", SavePage: savePageView{Address: address},
			Error: strings.ToUpper(message[:1]) + message[1:] + "."}, http.StatusConflict)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirectToExcerpt(w, r, storyLocation(id, "", "/?view=saved"), cmp.Or(problem, "page-saved"))
}

// openReadablePage saves and opens the story the member can already read at
// address, if there is one, and reports whether it answered the request.
func (a *App) openReadablePage(w http.ResponseWriter, r *http.Request, uid int64, address string) bool {
	id, err := a.Store.readablePage(r.Context(), uid, address)
	if err == nil && id != 0 {
		err = a.Store.SetState(r.Context(), uid, id, "saved", true)
		if errors.Is(err, sql.ErrNoRows) {
			// It left their shelves a moment ago.
			return false
		}
	}
	if err != nil {
		a.fail(w, r, err)
		return true
	}
	if id == 0 {
		return false
	}
	redirectToExcerpt(w, r, storyLocation(id, "", "/?view=saved"), "page-known")
	return true
}

// fetchPage reads a page to save. problem names why only its link can be
// kept; the page may still have given its title and date. Neither the log nor the
// record of sites that refuse full stories, which other members' pages
// reflect, learns which site it was.
func (a *App) fetchPage(ctx context.Context, address string) (article fetchedArticle, problem string) {
	if a.config.Demo {
		return fetchedArticle{}, "page-demo"
	}
	select {
	case a.articleSlots <- struct{}{}:
		defer func() { <-a.articleSlots }()
	case <-ctx.Done():
		return fetchedArticle{}, "page-slow"
	}
	article, err := a.Fetcher.fetchArticle(ctx, address)
	if err == nil {
		return article, ""
	}
	_, reason, status := articleFailure(err)
	slog.Warn("saved page could not be read", "reason", reason, "upstream_status", status)
	return fetchedArticle{Title: article.Title, Date: article.Date}, pageProblem(reason, status)
}

// pageProblem is the notice for a page Tidings could not read.
func pageProblem(reason string, status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "page-sign-in"
	case status == http.StatusNotFound || status == http.StatusGone:
		return "page-missing"
	case status == http.StatusForbidden || status == http.StatusTooManyRequests || reason == "publisher-blocked":
		return "page-refused"
	case reason == "content-type":
		return "page-file"
	case reason == "size-limit" || reason == "element-limit":
		return "page-large"
	case reason == "extraction":
		return "page-empty"
	case reason == "timeout":
		return "page-slow"
	}
	return "page-unreachable"
}

// pageNotices say what happened to a page just saved.
var pageNotices = map[string]string{
	"page-saved":       "Saved. It is on your Saved shelf.",
	"page-known":       "You already had this story, so there is no second copy. It is on your Saved shelf.",
	"page-sign-in":     "Only the link was saved. The site asks readers to sign in.",
	"page-missing":     "Only the link was saved. The site says there is no page at this address.",
	"page-refused":     "Only the link was saved. The site refused to send Tidings the page.",
	"page-file":        "Only the link was saved. The address leads to a file, not a web page.",
	"page-large":       "Only the link was saved. The page is too large for Tidings to read.",
	"page-empty":       "Only the link was saved. Tidings found no story text on the page.",
	"page-slow":        "Only the link was saved. The site took too long to answer.",
	"page-unreachable": "Only the link was saved. Tidings could not reach the site.",
	"page-demo":        "Only the link was saved. This demo does not fetch pages.",
}

// saveCookieName holds a page on its way to being saved while its member
// signs in.
func (a *App) saveCookieName() string { return a.cookieName() + "-save" }

// keepForSignIn remembers a signed-out visit to the save page, so signing in
// can lead back to it. The page only shows the address again.
func (a *App) keepForSignIn(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kept := url.Values{}
	if address := sharedAddress(q.Get("url"), q.Get("text"), q.Get("title")); address != "" {
		kept.Set("url", address)
		if title := sharedTitle(q.Get("title")); title != "" {
			kept.Set("title", title)
		}
	}
	value := url.QueryEscape(kept.Encode())
	if len(value) > 3500 { // a browser drops a cookie over 4 KiB
		kept.Del("title")
		value = url.QueryEscape(kept.Encode())
	}
	if len(value) <= 3500 {
		a.cookie(w, a.saveCookieName(), value, 600)
	}
}

// afterSignIn is where a sign-in leads when nothing else was waiting: back to
// the save page, once, or home.
func (a *App) afterSignIn(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(a.saveCookieName())
	if err != nil {
		return "/"
	}
	a.cookie(w, a.saveCookieName(), "", -1)
	raw, err := url.QueryUnescape(c.Value)
	if err != nil {
		return "/"
	}
	kept, err := url.ParseQuery(raw)
	if err != nil {
		return "/"
	}
	q := url.Values{}
	for _, field := range []string{"url", "title"} {
		if kept.Get(field) != "" {
			q.Set(field, kept.Get(field))
		}
	}
	return (&url.URL{Path: savePath, RawQuery: q.Encode()}).String()
}
