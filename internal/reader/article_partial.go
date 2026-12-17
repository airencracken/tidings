// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Many publishers send readers who are not signed in only a story's opening
// and a subscription pitch. Tidings never works around that; it says so,
// so nobody mistakes the opening for the whole story, and leaves the pitch
// out of the text.

// fetchedArticle is a fetched story as Tidings keeps it. Partial marks a
// story the publisher sent only part of; Words and DeclaredWords say how
// much arrived and how long the publisher says the story is, when it does.
type fetchedArticle struct {
	Text, HTML           string
	Partial              bool
	Words, DeclaredWords int
}

// partialShare is how much of the publisher's own word count must arrive
// for a story to count as whole. Word counts include captions and
// headings, and extraction drops a little, so whole stories land well
// above it and openings far below.
const partialShare = 0.6

// declaredLength is what a page's structured data says about its story:
// the word count, and whether the story is free to read.
type declaredLength struct {
	Words         int
	Paywalled     bool
	scripts, objs int
}

// maxLengthScripts and maxLengthScriptBytes bound the structured data read
// from one page, and maxLengthDepth how deep into it Tidings looks.
const (
	maxLengthScripts     = 16
	maxLengthScriptBytes = 256 << 10
	maxLengthDepth       = 8
	maxLengthObjects     = 2000
)

// readDeclaredLength reads JSON-LD blocks for an article's wordCount and
// isAccessibleForFree, including paywall parts marked in hasPart.
func readDeclaredLength(page []byte) declaredLength {
	var d declaredLength
	z := html.NewTokenizer(bytes.NewReader(page))
	inLD := false
	for d.scripts < maxLengthScripts {
		switch z.Next() {
		case html.ErrorToken:
			return d
		case html.StartTagToken:
			name, hasAttr := z.TagName()
			inLD = false
			if atom.Lookup(name) != atom.Script || !hasAttr {
				continue
			}
			for {
				key, value, more := z.TagAttr()
				if string(key) == "type" && strings.EqualFold(strings.TrimSpace(string(value)), "application/ld+json") {
					inLD = true
				}
				if !more {
					break
				}
			}
		case html.TextToken:
			if !inLD {
				continue
			}
			inLD = false
			d.scripts++
			text := z.Text()
			if len(text) > maxLengthScriptBytes {
				continue
			}
			var data any
			if json.Unmarshal(text, &data) == nil {
				d.visit(data, 0)
			}
		case html.EndTagToken:
			inLD = false
		}
	}
	return d
}

func (d *declaredLength) visit(v any, depth int) {
	if depth > maxLengthDepth || d.objs > maxLengthObjects {
		return
	}
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			d.visit(item, depth+1)
		}
	case map[string]any:
		d.objs++
		if isArticleType(v["@type"]) {
			if n := jsonCount(v["wordCount"]); n > d.Words {
				d.Words = n
			}
			if jsonFalse(v["isAccessibleForFree"]) {
				d.Paywalled = true
			}
			if parts, ok := v["hasPart"]; ok {
				for _, part := range asList(parts) {
					if m, ok := part.(map[string]any); ok && jsonFalse(m["isAccessibleForFree"]) {
						d.Paywalled = true
					}
				}
			}
		}
		for _, key := range []string{"@graph", "mainEntity", "mainEntityOfPage"} {
			if child, ok := v[key]; ok {
				d.visit(child, depth+1)
			}
		}
	}
}

func asList(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	return []any{v}
}

// isArticleType accepts schema.org's article types: Article, NewsArticle,
// ReportageNewsArticle, BlogPosting and the rest end in Article or Posting.
func isArticleType(v any) bool {
	for _, t := range asList(v) {
		name, ok := t.(string)
		name = strings.TrimPrefix(strings.TrimPrefix(name, "https://schema.org/"), "http://schema.org/")
		if ok && (strings.HasSuffix(name, "Article") || strings.HasSuffix(name, "Posting")) {
			return true
		}
	}
	return false
}

// jsonCount reads a word count given as a number or a string of digits,
// refusing anything a story could not plausibly be.
func jsonCount(v any) int {
	var n float64
	switch v := v.(type) {
	case float64:
		n = v
	case string:
		parsed, err := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(v), ",", ""))
		if err != nil {
			return 0
		}
		n = float64(parsed)
	}
	if n < 1 || n > 500000 {
		return 0
	}
	return int(n)
}

func jsonFalse(v any) bool {
	switch v := v.(type) {
	case bool:
		return !v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "false")
	}
	return false
}

// isPartial decides whether the words that arrived are only part of the
// story the page describes. A word count settles it when the page gives
// one; otherwise a story marked as not free to read is taken as partial.
func isPartial(words int, d declaredLength) bool {
	if d.Words > 0 {
		return float64(words) < partialShare*float64(d.Words)
	}
	return d.Paywalled
}

// pitchLinkText and pitchPaths recognize a subscription call to action: a
// link that is the whole of its paragraph and says "Subscribe now" or
// leads to a subscription page.
var pitchLinkText = map[string]bool{
	"subscribe": true, "subscribe now": true, "subscribe today": true, "subscribe here": true,
	"sign up": true, "sign up now": true, "sign up today": true, "become a member": true, "become a subscriber": true,
	"join now": true, "join today": true, "support us": true, "donate": true, "donate now": true,
	"start your free trial": true, "start free trial": true, "start your trial": true, "get unlimited access": true,
	"log in": true, "sign in": true, "log in to continue": true, "sign in to continue": true,
}

var pitchPaths = []string{"sub", "subs", "subscribe", "subscription", "subscriptions", "membership", "join", "signup",
	"sign-up", "donate", "support-us", "register", "login", "sign-in"}

// maxPitchText and maxPitchParagraphs bound a pitch block; anything longer
// is article, not chrome.
const (
	maxPitchText       = 420
	maxPitchParagraphs = 3
)

// dropSubscriptionPitch removes publisher pitches from sanitized story
// markup: the block around a call-to-action link, up to the largest
// ancestor that is still short. It reports whether it removed any.
func dropSubscriptionPitch(markup string) (string, bool) {
	context := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(markup), context)
	if err != nil {
		return markup, false
	}
	root := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	for _, n := range nodes {
		root.AppendChild(n)
	}
	var pitches []*html.Node
	var find func(*html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode && n.DataAtom == atom.A && isPitchLink(n) {
			pitches = append(pitches, n)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(root)
	// The story's first line marks the story itself: a pitch block never
	// reaches the container that holds it.
	first := firstText(root)
	removed := false
	for _, link := range pitches {
		block := link.Parent
		if block == nil || block == root || strings.TrimSpace(nodeText(block)) != strings.TrimSpace(nodeText(link)) {
			continue
		}
		for block.Parent != nil && block.Parent != root && utf8.RuneCountInString(strings.TrimSpace(nodeText(block.Parent))) <= maxPitchText &&
			paragraphs(block.Parent) <= maxPitchParagraphs && !contains(block.Parent, first) {
			block = block.Parent
		}
		if block.Parent != nil {
			block.Parent.RemoveChild(block)
			removed = true
		}
	}
	if !removed || strings.TrimSpace(nodeText(root)) == "" {
		return markup, false
	}
	var b bytes.Buffer
	for n := root.FirstChild; n != nil; n = n.NextSibling {
		if html.Render(&b, n) != nil {
			return markup, false
		}
	}
	return b.String(), true
}

func isPitchLink(a *html.Node) bool {
	text := strings.ToLower(strings.Join(strings.Fields(nodeText(a)), " "))
	text = strings.TrimRight(text, ".!→›» ")
	if pitchLinkText[text] {
		return true
	}
	for _, attr := range a.Attr {
		if attr.Key != "href" {
			continue
		}
		u, err := url.Parse(attr.Val)
		if err != nil {
			return false
		}
		first, _, _ := strings.Cut(strings.Trim(strings.ToLower(u.Path), "/"), "/")
		for _, path := range pitchPaths {
			if first == path && len(text) <= 40 {
				return true
			}
		}
	}
	return false
}

// firstText is the first text node with words in it.
func firstText(n *html.Node) *html.Node {
	if n.Type == html.TextNode && strings.TrimSpace(n.Data) != "" {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := firstText(c); found != nil {
			return found
		}
	}
	return nil
}

func contains(ancestor, n *html.Node) bool {
	for ; n != nil; n = n.Parent {
		if n == ancestor {
			return true
		}
	}
	return false
}

func paragraphs(n *html.Node) int {
	count := 0
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.DataAtom == atom.P {
			count++
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return count
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// A source remembers how its last few full-story fetches went, whoever
// fetched them, so its stories can say before anyone opens them that the
// publisher sends only openings or refuses fetches. Each outcome is one
// letter: whole, partial or failed.
const (
	outcomeWhole    = "w"
	outcomePartial  = "p"
	outcomeFailed   = "x"
	recentOutcomes  = 5
	outcomesToLabel = 2
)

// Source labels, for templates.
const (
	sourceSendsOpenings = "openings"
	sourceRefusesFetch  = "refuses"
)

// fetchOutcome is the outcome a fetch says about its publisher, or "" when
// it says nothing: a timeout or a dropped connection is more likely this
// server's network, a 404 is one missing story, and a 429 or 5xx passes.
func fetchOutcome(article fetchedArticle, err error) string {
	if err == nil {
		if article.Partial {
			return outcomePartial
		}
		return outcomeWhole
	}
	var publisher *publisherError
	if errors.As(err, &publisher) {
		switch publisher.Status {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusUnavailableForLegalReasons:
			return outcomeFailed
		}
		return ""
	}
	if errors.Is(err, errArticleBlocked) || errors.Is(err, errArticleType) || errors.Is(err, errArticleEmpty) || errors.Is(err, errArticleParse) {
		return outcomeFailed
	}
	return ""
}

// recordArticleOutcome keeps a source's last few fetch outcomes and when
// the last one happened.
func (s *Store) recordArticleOutcome(ctx context.Context, feedID int64, outcome string, now time.Time) error {
	if outcome == "" {
		return nil
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE feeds SET article_results=substr(article_results||?,-?),article_tried=? WHERE id=?`, outcome, recentOutcomes, now.Unix(), feedID)
	return err
}

// refusedRetry is how long Read here goes without trying a source that
// refuses fetches. After that one reader's Read here tries again, so a
// publisher that only refused for a while, such as during an outage, gets
// its label cleared by the next whole story without anyone noticing.
const refusedRetry = 24 * time.Hour

// autoFetchSkipped reports whether Read here should show a story's feed
// copy without trying: its source refuses fetches and was tried within
// refusedRetry.
func (s *Store) autoFetchSkipped(ctx context.Context, feedID int64, now time.Time) (bool, error) {
	var results string
	var tried int64
	if err := s.DB.QueryRowContext(ctx, `SELECT article_results,article_tried FROM feeds WHERE id=?`, feedID).Scan(&results, &tried); err != nil {
		return false, err
	}
	return sourceFetchLabel(results) == sourceRefusesFetch && now.Sub(time.Unix(tried, 0)) < refusedRetry, nil
}

// sourceFetchLabel reads a source's recent outcomes: with a few fetches
// since its last whole story, it sends only openings, or refuses fetches
// outright. A whole story clears the label until it is earned again.
func sourceFetchLabel(results string) string {
	if i := strings.LastIndex(results, outcomeWhole); i >= 0 {
		results = results[i+1:]
	}
	if len(results) < outcomesToLabel {
		return ""
	}
	if strings.Contains(results, outcomePartial) {
		return sourceSendsOpenings
	}
	return sourceRefusesFetch
}

// attachSourceFetchLabels labels each story whose source sends only
// openings or refuses fetches, in one query for the whole page.
func (s *Store) attachSourceFetchLabels(ctx context.Context, entries []Entry) error {
	ids := map[int64]bool{}
	var args []any
	for _, e := range entries {
		if !ids[e.FeedID] {
			ids[e.FeedID] = true
			args = append(args, e.FeedID)
		}
	}
	if len(args) == 0 {
		return nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,article_results FROM feeds WHERE article_results<>'' AND id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")+`)`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	labels := map[int64]string{}
	for rows.Next() {
		var id int64
		var results string
		if err := rows.Scan(&id, &results); err != nil {
			return err
		}
		labels[id] = sourceFetchLabel(results)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range entries {
		entries[i].SourceFetch = labels[entries[i].FeedID]
	}
	return nil
}

// excerptWords is the most a feed's copy of a story may hold and still read
// as a summary: full-text feeds send far more.
const excerptWords = 150

// excerptOnly reports a story shown from the feed's short summary, with no
// full copy: the reader has not read the whole story.
func excerptOnly(e Entry) bool {
	return !e.FullStory && len(strings.Fields(readerText(e.Body, 8000))) < excerptWords
}

// partialStoryNote says how much of a partial story arrived.
func partialStoryNote(e Entry) string {
	publisher := "The publisher"
	if u, err := url.Parse(e.URL); err == nil && u.Hostname() != "" {
		publisher = strings.TrimPrefix(u.Hostname(), "www.")
	}
	words := len(strings.Fields(e.Body))
	if e.DeclaredWords > words {
		return fmt.Sprintf("%s sent Tidings about %s of the story’s %s words, likely because the rest is for subscribers.", publisher, countWords(words), countWords(e.DeclaredWords))
	}
	return publisher + " marks this story for subscribers and sent Tidings only part of it."
}

func countWords(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func sourceFetchBadge(label string) string {
	if label == sourceSendsOpenings {
		return "Opening only"
	}
	return "Summary only"
}

func sourceFetchHint(label string) string {
	if label == sourceSendsOpenings {
		return "This publisher sends only the opening of full stories. The rest is on its site."
	}
	return "This publisher refuses full-story fetches. The whole story is on its site."
}
