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
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const maxArticleBytes = 2 << 20

func (f *Fetcher) Article(ctx context.Context, raw string) (string, string, error) {
	article, err := f.fetchArticle(ctx, raw)
	return article.Text, article.HTML, err
}

// fetchArticle fetches a story's page, extracts the story, leaves out
// subscription pitches, and notes when the publisher sent only part of it.
func (f *Fetcher) fetchArticle(ctx context.Context, raw string) (fetchedArticle, error) {
	address, err := WebURL(CleanArticleURL(raw))
	if err != nil {
		return fetchedArticle{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return fetchedArticle{}, err
	}
	req.Header.Set("User-Agent", "Tidings (+https://github.com/airencracken/tidings)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	res, err := f.Client.Do(req)
	if err != nil {
		return fetchedArticle{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fetchedArticle{}, &publisherError{Status: res.StatusCode}
	}
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if kind != "text/html" && kind != "application/xhtml+xml" {
		return fetchedArticle{}, errArticleType
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxArticleBytes+1))
	if err != nil {
		return fetchedArticle{}, err
	}
	if len(data) > maxArticleBytes {
		return fetchedArticle{}, errArticleTooLarge
	}
	if isArticleDenial(readerText(string(data), 1024)) {
		return fetchedArticle{}, errArticleBlocked
	}
	reader, err := charset.NewReader(bytes.NewReader(data), res.Header.Get("Content-Type"))
	if err != nil {
		return fetchedArticle{}, err
	}
	page, err := io.ReadAll(reader)
	if err != nil {
		return fetchedArticle{}, err
	}
	rich, err := readArticle(page, res.Request.URL)
	if err != nil {
		return fetchedArticle{}, err
	}
	// A story split into blocks around ads comes back as its first block
	// only; join the blocks and keep the longer reading.
	if joined, ok := joinSplitBody(page, rich); ok {
		if whole, err := readArticle(joined, res.Request.URL); err == nil && storyWords(readerText(whole, maxStoryText)) > storyWords(readerText(rich, maxStoryText)) {
			rich = whole
		}
	}
	if len(rich) > maxArticleHTML {
		return fetchedArticle{}, errArticleTooLarge
	}
	markup := articleHTML(rich, res.Request.URL.String(), func(address string) string { return address })
	markup, _ = dropSubscriptionPitch(markup, res.Request.URL.String())
	text := readerText(markup, maxStoryText)
	if strings.TrimSpace(text) == "" {
		return fetchedArticle{}, errArticleEmpty
	}
	declared := readDeclaredLength(data, res.Request.URL.String())
	declared.measureParts(page)
	words := storyWords(text)
	partial := isPartial(words, declared)
	if declared.Words == 0 {
		declared.Words = declared.BodyWords
	}
	return fetchedArticle{Text: text, HTML: markup, Words: words, DeclaredWords: declared.Words, Partial: partial}, nil
}

// maxStoryText is the most of a story's plain text Tidings keeps, in runes,
// whether it came from a feed or a fetched page, and the most a backup may
// carry for one story. It matches maxArticleHTML, so a story's text is never
// cut shorter than its formatted copy.
const maxStoryText = maxArticleHTML

// maxArticleElements bounds the elements Tidings parses from one page. It
// is Tidings' own limit, for memory, not something the publisher did, so a
// page past it says nothing about the source.
const maxArticleElements = 60000

// readArticle extracts the story from a decoded page as HTML.
func readArticle(page []byte, base *url.URL) (string, error) {
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return "", fmt.Errorf("%w: %w", errArticleParse, err)
	}
	if countElements(doc, maxArticleElements+1) > maxArticleElements {
		return "", errArticleComplex
	}
	parser := readability.NewParser()
	article, err := parser.ParseAndMutate(doc, base)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errArticleParse, err)
	}
	var rich bytes.Buffer
	if err = article.RenderHTML(&rich); err != nil {
		return "", err
	}
	return rich.String(), nil
}

// countElements counts the elements under n, stopping at limit.
func countElements(n *html.Node, limit int) int {
	count := 0
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil && count < limit; c = c.NextSibling {
			if c.Type == html.ElementNode {
				count++
			}
			walk(c)
		}
	}
	walk(n)
	return count
}

func (s *Store) saveArticle(ctx context.Context, uid, id int64, body, rich string) error {
	return s.saveArticleCopy(ctx, uid, id, fetchedArticle{Text: body, HTML: rich})
}

// saveArticleCopy keeps a member's fetched copy of a story, with whether
// the publisher sent only part of it and how much.
func (s *Store) saveArticleCopy(ctx context.Context, uid, id int64, a fetchedArticle) error {
	declared := 0
	if a.Partial {
		declared = a.DeclaredWords
	}
	result, err := s.DB.ExecContext(ctx, `INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched,partial,declared_words)
 SELECT ?,e.id,?,?,?,?,? FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=? WHERE e.id=? AND `+readableStory+`
 ON CONFLICT(user_id,entry_id) DO UPDATE SET body=excluded.body,body_html=excluded.body_html,fetched=excluded.fetched,partial=excluded.partial,declared_words=excluded.declared_words`,
		uid, a.Text, a.HTML, time.Now().Unix(), a.Partial, declared, uid, id, uid, uid, uid)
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
	// Reading a story from a source that refuses fetches would only wait
	// for the refusal, so Read here tries such a source once a day; Get
	// full story always tries, in case it has changed.
	if auto {
		skip, err := a.Store.autoFetchSkipped(r.Context(), entry.FeedID, time.Now())
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if skip {
			http.Redirect(w, r, location, http.StatusSeeOther)
			return
		}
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
	article, err := a.Fetcher.fetchArticle(ctx, entry.URL)
	if recordErr := a.Store.recordArticleOutcome(context.WithoutCancel(ctx), entry.FeedID, fetchOutcome(article, err), time.Now()); recordErr != nil {
		slog.Warn("could not record full-story outcome", "story_id", id, "error", recordErr)
	}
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
	if err = a.Store.saveArticleCopy(ctx, current(r).User.ID, id, article); errors.Is(err, sql.ErrNoRows) {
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
