package reader

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	readability "codeberg.org/readeck/go-readability/v2"
	"golang.org/x/net/html/charset"
)

const maxArticleBytes = 2 << 20

func (f *Fetcher) Article(ctx context.Context, raw string) (string, string, error) {
	address, err := WebURL(CleanArticleURL(raw))
	if err != nil {
		return "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "Tidings (+https://github.com/airencracken/tidings)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	res, err := f.Client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", "", &publisherError{Status: res.StatusCode}
	}
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if kind != "text/html" && kind != "application/xhtml+xml" {
		return "", "", errArticleType
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxArticleBytes+1))
	if err != nil {
		return "", "", err
	}
	if len(data) > maxArticleBytes {
		return "", "", errArticleTooLarge
	}
	if isArticleDenial(readerText(string(data), 1024)) {
		return "", "", errArticleBlocked
	}
	reader, err := charset.NewReader(bytes.NewReader(data), res.Header.Get("Content-Type"))
	if err != nil {
		return "", "", err
	}
	parser := readability.NewParser()
	parser.MaxElemsToParse = 12000
	article, err := parser.Parse(reader, res.Request.URL)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", errArticleParse, err)
	}
	var rich bytes.Buffer
	if err = article.RenderHTML(&rich); err != nil {
		return "", "", err
	}
	if rich.Len() > maxArticleHTML {
		return "", "", errArticleTooLarge
	}
	markup := articleHTML(rich.String(), res.Request.URL.String(), func(address string) string { return address })
	text := readerText(markup, 64000)
	if strings.TrimSpace(text) == "" {
		return "", "", errArticleEmpty
	}
	return text, markup, nil
}

func (s *Store) saveArticle(ctx context.Context, uid, id int64, body, rich string) error {
	result, err := s.DB.ExecContext(ctx, `INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched)
 SELECT ?,e.id,?,?,? FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=? WHERE e.id=? AND `+readableStory+`
 ON CONFLICT(user_id,entry_id) DO UPDATE SET body=excluded.body,body_html=excluded.body_html,fetched=excluded.fetched`, uid, body, rich, time.Now().Unix(), uid, id, uid, uid, uid)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}

func (a *App) fetchArticle(w http.ResponseWriter, r *http.Request) {
	a.loadArticle(w, r, false)
}

func (a *App) readArticle(w http.ResponseWriter, r *http.Request) {
	a.loadArticle(w, r, true)
}

func (a *App) loadArticle(w http.ResponseWriter, r *http.Request, auto bool) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	entry, err := a.Store.Entry(r.Context(), current(r).User.ID, id)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	location := storyLocation(id, "", storyReturn(r.URL.Query()))
	if auto && (!current(r).User.AutoFetch || entry.FullStory || a.config.Demo) {
		http.Redirect(w, r, location, http.StatusSeeOther)
		return
	}
	if a.config.Demo {
		a.render(w, r, page{Title: entry.Title, Kind: "story", Story: entry, Error: "Full-story fetching is available in your own instance."}, http.StatusOK)
		return
	}
	wait := 30 * time.Second
	if auto {
		wait = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	select {
	case a.articleSlots <- struct{}{}:
		defer func() { <-a.articleSlots }()
	case <-ctx.Done():
		if auto {
			redirectToExcerpt(w, r, location, "article-feed")
			return
		}
		a.render(w, r, page{Title: entry.Title, Kind: "story", Story: entry, Error: "Could not fetch the full story. Try again later."}, http.StatusServiceUnavailable)
		return
	}
	body, rich, err := a.Fetcher.Article(ctx, entry.URL)
	if err != nil {
		message, reason, upstreamStatus := articleFailure(err)
		publisher, _ := url.Parse(entry.URL)
		slog.Warn("full-story fetch failed", "story_id", id, "publisher", publisher.Hostname(), "reason", reason, "upstream_status", upstreamStatus)
		if auto {
			notice := "article-feed"
			if reason == "publisher-blocked" || upstreamStatus == http.StatusForbidden {
				notice = "article-blocked"
			}
			redirectToExcerpt(w, r, location, notice)
			return
		}
		a.render(w, r, page{Title: entry.Title, Kind: "story", Story: entry, Error: message}, http.StatusBadGateway)
		return
	}
	if err = a.Store.saveArticle(ctx, current(r).User.ID, id, body, rich); errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	} else if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func redirectToExcerpt(w http.ResponseWriter, r *http.Request, location, notice string) {
	target, _ := url.Parse(location)
	q := target.Query()
	q.Set("notice", notice)
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

func (a *App) saveKeyboard(w http.ResponseWriter, r *http.Request) {
	values := r.PostForm["enabled"]
	if len(values) > 1 || len(values) == 1 && values[0] != "true" {
		a.bad(w, r, "Choose whether to use keyboard shortcuts")
		return
	}
	_, err := a.Store.DB.ExecContext(r.Context(), "UPDATE users SET keyboard_shortcuts=? WHERE id=? AND suspended=0 AND join_nonce IS NULL", len(values) == 1, current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/account?notice=keyboard#reading-preferences", http.StatusSeeOther)
}

// storyAutoReadSeconds is how long a story page must be on screen before
// reaching its end marks the story read.
const storyAutoReadSeconds = 8

// saveAutoRead stores whether reaching the end of a story marks it read.
func (a *App) saveAutoRead(w http.ResponseWriter, r *http.Request) {
	values := r.PostForm["enabled"]
	if len(values) > 1 || len(values) == 1 && values[0] != "true" {
		a.bad(w, r, "Choose whether to mark stories read when you finish them")
		return
	}
	_, err := a.Store.DB.ExecContext(r.Context(), `INSERT INTO reading_options(user_id,auto_fetch,auto_read)
SELECT id,0,? FROM users WHERE id=? AND suspended=0 AND join_nonce IS NULL
ON CONFLICT(user_id) DO UPDATE SET auto_read=excluded.auto_read`, len(values) == 1, current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/account?notice=keyboard#reading-preferences", http.StatusSeeOther)
}

func (a *App) saveAutoFetch(w http.ResponseWriter, r *http.Request) {
	values := r.PostForm["enabled"]
	if len(values) > 1 || len(values) == 1 && values[0] != "true" {
		a.bad(w, r, "Choose whether to fetch full stories automatically")
		return
	}
	_, err := a.Store.DB.ExecContext(r.Context(), `INSERT INTO reading_options(user_id,auto_fetch)
SELECT id,? FROM users WHERE id=? AND suspended=0 AND join_nonce IS NULL
ON CONFLICT(user_id) DO UPDATE SET auto_fetch=excluded.auto_fetch`, len(values) == 1, current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/account?notice=keyboard#reading-preferences", http.StatusSeeOther)
}
