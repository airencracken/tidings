// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/publicsuffix"
)

// Many publishers send readers who are not signed in only a story's opening
// and a subscription pitch. Tidings never works around that; it says so,
// so nobody mistakes the opening for the whole story, and leaves the pitch
// out of the text.

// fetchedArticle is a fetched story as Tidings keeps it. Partial marks a
// story the publisher sent only part of; Words and DeclaredWords say how
// much arrived and how long the publisher says the story is, when it does.
type fetchedArticle struct {
	Text, HTML string
	// Title, ImageURL and Address, where the page was after redirects, are
	// for a page saved by its address. Title is set even when no story was
	// found on the page.
	Title, ImageURL, Address string
	// Date is the day the page says it was published; see pageDate.
	Date                 string
	Partial              bool
	Words, DeclaredWords int
}

// partialShare is how much of the publisher's own word count must arrive
// for a story to count as whole. Word counts include captions and
// headings, and extraction drops a little, so whole stories land well
// above it and openings far below.
const partialShare = 0.6

// declaredLength is what a page's structured data says about its story:
// the main article's word count, how many words its articleBody holds,
// and whether the story is marked as not free to read. Parts are the CSS
// selectors of the parts marked not free; measureParts fills PartWords
// with how many words the page holds in them, and PartsMeasured with
// whether Tidings could read the selectors at all.
type declaredLength struct {
	Words         int
	BodyWords     int
	Paywalled     bool
	Parts         []string
	PartWords     int
	PartsMeasured bool
	scripts, objs int
	articles      []ldArticle
	// Published is the main article's datePublished as written. With several
	// articles and none at the page's address, whose date it is is unknown.
	Published string
}

// ldArticle is one article object found in a page's structured data.
type ldArticle struct {
	words, bodyWords int
	addresses        []string
	published        string
}

// maxLengthScripts and maxLengthScriptBytes bound the structured data read
// from one page, and maxLengthDepth how deep into it Tidings looks.
const (
	maxLengthScripts     = 16
	maxLengthScriptBytes = 256 << 10
	maxLengthDepth       = 8
	maxLengthObjects     = 2000
	maxLengthArticles    = 64
	maxPartSelectors     = 8
	maxPartSelectorBytes = 200
)

// readDeclaredLength reads JSON-LD blocks for an article's wordCount,
// articleBody and isAccessibleForFree, including paywall parts marked in
// hasPart. The counts come from the page's main article: the one whose
// address is the page's, or else the first, so related stories listed in
// the same graph cannot inflate them.
func readDeclaredLength(page []byte, address string) declaredLength {
	var d declaredLength
	z := html.NewTokenizer(bytes.NewReader(page))
	inLD := false
	for d.scripts < maxLengthScripts {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		switch tt {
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
	if main := d.mainArticle(address); main != nil {
		d.Words, d.BodyWords = main.words, main.bodyWords
		if len(d.articles) == 1 || main.at(address) {
			d.Published = main.published
		}
	}
	d.articles = nil
	return d
}

// mainArticle is the article whose address matches the page's, or the
// first article when none does.
func (d *declaredLength) mainArticle(address string) *ldArticle {
	if len(d.articles) == 0 {
		return nil
	}
	if addressKey(address) != "" {
		for i := range d.articles {
			if d.articles[i].at(address) {
				return &d.articles[i]
			}
		}
	}
	return &d.articles[0]
}

// at reports whether the article gives address as its own.
func (a *ldArticle) at(address string) bool {
	page := addressKey(address)
	return page != "" && slices.ContainsFunc(a.addresses, func(own string) bool { return addressKey(own) == page })
}

// addressKey reduces an address to its host, without www., and path,
// without a trailing slash, so the same page compares equal however a
// publisher writes it.
func addressKey(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") + strings.TrimRight(u.EscapedPath(), "/")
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
			if len(d.articles) < maxLengthArticles {
				d.articles = append(d.articles, ldArticle{words: jsonCount(v["wordCount"]), bodyWords: bodyWords(v["articleBody"]), addresses: ldAddresses(v), published: ldDate(v["datePublished"])})
			}
			if jsonFalse(v["isAccessibleForFree"]) {
				d.Paywalled = true
			}
			if parts, ok := v["hasPart"]; ok {
				for _, part := range asList(parts) {
					if m, ok := part.(map[string]any); ok && jsonFalse(m["isAccessibleForFree"]) {
						d.Paywalled = true
						for _, s := range asList(m["cssSelector"]) {
							if s, ok := s.(string); ok && strings.TrimSpace(s) != "" && len(s) <= maxPartSelectorBytes && len(d.Parts) < maxPartSelectors {
								d.Parts = append(d.Parts, strings.TrimSpace(s))
							}
						}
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

// ldAddresses is every address an article object gives for itself.
func ldAddresses(v map[string]any) []string {
	var out []string
	for _, key := range []string{"url", "@id", "mainEntityOfPage"} {
		for _, item := range asList(v[key]) {
			switch item := item.(type) {
			case string:
				out = append(out, item)
			case map[string]any:
				for _, inner := range []string{"@id", "url"} {
					if s, ok := item[inner].(string); ok {
						out = append(out, s)
					}
				}
			}
		}
	}
	return out
}

// bodyWords counts the words of an articleBody given as text, or as
// markup, which some publishers send.
func bodyWords(v any) int {
	body, ok := v.(string)
	if !ok {
		return 0
	}
	if strings.Contains(body, "</") {
		body = readerText(body, maxStoryText)
	}
	return storyWords(body)
}

func asList(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	if v == nil {
		return nil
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

// shortOpening is the most words an extraction may hold and still read as
// an opening when a story is marked not free and nothing else says how
// long it is. Metered publishers mark whole stories the same way, so a
// longer extraction is taken as the whole story.
const shortOpening = 250

// minPartWords is the fewest words the page must hold in the parts it
// marks not free for those parts to count as sent: a publisher that keeps
// the rest back leaves them out or sends an empty box.
const minPartWords = 80

// isPartial decides whether the words that arrived are only part of the
// story the page describes. A word count settles it when the page gives
// one, and the articleBody's length stands in for it. Being marked not
// free is not enough on its own, since metered publishers mark whole
// stories that way too: it needs evidence that the rest was kept back,
// such as the marked part missing from the page, or a short extraction
// when the page gives nothing else to go on.
func isPartial(words int, d declaredLength) bool {
	if d.Words > 0 {
		return float64(words) < partialShare*float64(d.Words)
	}
	if d.BodyWords > 0 && float64(words) < partialShare*float64(d.BodyWords) {
		return true
	}
	if !d.Paywalled {
		return false
	}
	if d.PartsMeasured {
		return d.PartWords < minPartWords
	}
	return d.BodyWords == 0 && words < shortOpening
}

// measureParts counts the words the page holds in the parts its
// structured data marks not free. Selectors Tidings cannot read are
// skipped; with none readable, the parts stay unmeasured.
func (d *declaredLength) measureParts(page []byte) {
	if !d.Paywalled || len(d.Parts) == 0 {
		return
	}
	var selectors []simpleSelector
	for _, list := range d.Parts {
		for _, one := range strings.Split(list, ",") {
			if s, ok := parseSelector(one); ok {
				selectors = append(selectors, s)
			}
		}
	}
	if len(selectors) == 0 {
		return
	}
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return
	}
	d.PartsMeasured = true
	walkNodes(doc, func(n *html.Node) bool {
		if n.Type != html.ElementNode {
			return true
		}
		for _, s := range selectors {
			if s.matches(n) {
				d.PartWords += storyWords(visibleText(n))
				return false
			}
		}
		return true
	})
}

// simpleSelector is the part of CSS Tidings reads in hasPart: a tag, an
// id, classes and attributes, such as div.paywall or [itemprop=articleBody].
// With combinators, only the last compound is kept, which can only find
// more of the page, never less.
type simpleSelector struct {
	tag, id string
	classes []string
	attrs   [][2]string
}

func parseSelector(raw string) (simpleSelector, bool) {
	var s simpleSelector
	fields := strings.Fields(strings.NewReplacer(">", " ", "+", " ", "~", " ").Replace(raw))
	if len(fields) == 0 {
		return s, false
	}
	rest := fields[len(fields)-1]
	name := func() string {
		i := 0
		for i < len(rest) && (rest[i] == '-' || rest[i] == '_' || rest[i] >= '0' && rest[i] <= '9' || rest[i] >= 'a' && rest[i] <= 'z' || rest[i] >= 'A' && rest[i] <= 'Z') {
			i++
		}
		out := rest[:i]
		rest = rest[i:]
		return out
	}
	if t := name(); t != "" {
		s.tag = strings.ToLower(t)
	} else if strings.HasPrefix(rest, "*") {
		rest = rest[1:]
	}
	for rest != "" {
		switch rest[0] {
		case '.':
			rest = rest[1:]
			c := name()
			if c == "" {
				return s, false
			}
			s.classes = append(s.classes, c)
		case '#':
			rest = rest[1:]
			if s.id = name(); s.id == "" {
				return s, false
			}
		case '[':
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return s, false
			}
			key, value, hasValue := strings.Cut(rest[1:end], "=")
			key = strings.ToLower(strings.TrimSpace(key))
			if key == "" || strings.ContainsAny(key, "~|^$*") {
				return s, false
			}
			value = strings.Trim(strings.TrimSpace(value), `"'`)
			if !hasValue {
				value = "\x00"
			}
			s.attrs = append(s.attrs, [2]string{key, value})
			rest = rest[end+1:]
		default:
			return s, false
		}
	}
	return s, s.tag != "" || s.id != "" || len(s.classes) > 0 || len(s.attrs) > 0
}

func (s simpleSelector) matches(n *html.Node) bool {
	if s.tag != "" && n.Data != s.tag {
		return false
	}
	if s.id != "" && nodeAttr(n, "id") != s.id {
		return false
	}
	classes := strings.Fields(nodeAttr(n, "class"))
	for _, want := range s.classes {
		if !slices.Contains(classes, want) {
			return false
		}
	}
	for _, a := range s.attrs {
		value, ok := attrValue(n, a[0])
		if !ok || a[1] != "\x00" && value != a[1] {
			return false
		}
	}
	return true
}

func nodeAttr(n *html.Node, key string) string {
	value, _ := attrValue(n, key)
	return value
}

func attrValue(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

// visibleText is the text under n a reader would see: without scripts,
// styles or templates.
func visibleText(n *html.Node) string {
	var b strings.Builder
	walkNodes(n, func(c *html.Node) bool {
		if c.Type == html.ElementNode && (c.DataAtom == atom.Script || c.DataAtom == atom.Style || c.DataAtom == atom.Template || c.DataAtom == atom.Noscript) {
			return false
		}
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
			b.WriteByte(' ')
		}
		return true
	})
	return b.String()
}

// storyWords counts a story's words the way publishers count them: words
// between spaces in most languages, and each character in Chinese and
// Japanese, which are written without spaces and counted by character.
// Punctuation alone is not a word.
func storyWords(text string) int {
	n := 0
	inWord := false
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana):
			n++
			inWord = false
		case unicode.IsSpace(r):
			inWord = false
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if !inWord {
				n++
				inWord = true
			}
		}
	}
	return n
}

// pitchLinkText and pitchPaths recognize a subscription call to action: a
// link that is the whole of its paragraph and says "Subscribe now", or
// leads to a subscription page on the publisher's own site.
var pitchLinkText = map[string]bool{
	"subscribe": true, "subscribe now": true, "subscribe today": true, "subscribe here": true,
	"sign up": true, "sign up now": true, "sign up today": true, "become a member": true, "become a subscriber": true,
	"become a paid subscriber": true, "sponsor & subscribe": true, "sponsor and subscribe": true,
	"join now": true, "join today": true, "support us": true, "donate": true, "donate now": true,
	"start your free trial": true, "start free trial": true, "start your trial": true, "get unlimited access": true,
	"log in": true, "sign in": true, "log in to continue": true, "sign in to continue": true,
	"assine": true, "assine já": true, "assine agora": true, "seja assinante": true,
	"jetzt abonnieren": true, "abonnieren": true, "abo abschließen": true,
	"suscríbete": true, "suscríbase": true, "suscríbete ahora": true,
	"abonnez-vous": true, "s'abonner": true, "je m'abonne": true,
	"会員登録": true, "有料会員になる": true, "ログイン": true,
}

var pitchPaths = []string{"sub", "subs", "subscribe", "subscription", "subscriptions", "membership", "join", "signup",
	"sign-up", "donate", "support-us", "register", "login", "sign-in", "abonnement", "assinatura", "assine"}

// pitchPhrases mark a paragraph as a pitch wherever they appear in it,
// whole words only; pitchPhrasesCJK are matched anywhere in the text.
var pitchPhrases = []string{
	"please subscribe", "subscribe now", "subscribe today", "consider subscribing", "become a paid subscriber",
	"become a subscriber", "become a member", "paid subscriber", "free subscriber", "already a subscriber",
	"already a member", "support our journalism", "support independent journalism", "support our work",
	"sign up for our", "subscribe to our", "subscribe to the newsletter", "subscribe to continue", "sponsor me",
	"sponsor & subscribe", "log in to hide ads", "start your free trial",
	"if you liked the article", "if you liked this article", "if you liked this post", "if you enjoyed the article",
	"if you enjoyed this article", "if you enjoyed this post", "i also make videos", "check them out on youtube",
	"here's another article just for you", "javascript is required to see this", "support me on patreon",
	"jetzt abonnieren", "abonnieren sie", "abo abschließen", "bereits abonnent", "unterstützen sie unseren journalismus",
	"assine", "seja assinante", "já é assinante", "apoie o jornalismo",
	"suscríbete", "suscríbase", "hazte suscriptor", "ya eres suscriptor", "apoya el periodismo",
	"abonnez-vous", "déjà abonné", "je m'abonne", "soutenez notre journalisme",
}

var pitchPhrasesCJK = []string{"会員登録", "有料会員", "会員限定", "购买会员", "订阅会员", "購読者なら", "購読のお申し込み"}

// authorBoxLabels head the author box some publishers print after a story;
// the box is chrome, so the label goes, with the name line right after it.
var authorBoxLabels = map[string]bool{
	"about the author": true, "about the authors": true, "この記事を書いた人": true, "über den autor": true,
	"über die autorin": true, "sobre o autor": true, "sobre a autora": true, "sobre el autor": true, "à propos de l'auteur": true,
}

// maxAuthorName bounds the name line removed with an author box label.
const maxAuthorName = 60

// adLabels are the words publishers print where an ad was; alone in a
// block they are chrome.
var adLabels = map[string]bool{
	"advertisement": true, "advertisements": true, "publicidade": true, "publicidad": true, "anzeige": true,
	"werbung": true, "publicité": true, "pubblicità": true, "広告": true, "广告": true,
	"story continues below advertisement": true, "article continues below advertisement": true,
	"scroll to continue with content": true,
}

// maxPitchText and maxPitchParagraphs bound a pitch block; anything longer
// is article, not chrome. maxPitchSentence bounds a paragraph that is a
// pitch by its words rather than by a link.
const (
	maxPitchText       = 420
	maxPitchParagraphs = 3
	maxPitchSentence   = 500
)

// dropSubscriptionPitch removes publisher pitches from sanitized story
// markup: the block around a call-to-action link, paragraphs in the second
// half of the story that ask readers to subscribe, and lone ad labels. A
// pitch takes with it the largest ancestor that is still short and holds
// nothing else that links elsewhere, but never a list item's siblings. It
// reports whether it removed any.
func dropSubscriptionPitch(markup, address string) (string, bool) {
	context := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(markup), context)
	if err != nil {
		return markup, false
	}
	page, _ := url.Parse(address)
	root := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	for _, n := range nodes {
		root.AppendChild(n)
	}
	var pitches []*html.Node
	walkNodes(root, func(n *html.Node) bool {
		if n.Type == html.ElementNode && n.DataAtom == atom.A && isPitchLink(n, page) {
			pitches = append(pitches, n)
			return false
		}
		return true
	})
	// The story's first line marks the story itself: a pitch block never
	// reaches the container that holds it.
	first := firstText(root)
	removed := false
	remove := func(block *html.Node) {
		for canAbsorb(block, block.Parent, root, first, page) {
			block = block.Parent
		}
		if block.Parent != nil && block != root {
			block.Parent.RemoveChild(block)
			removed = true
		}
	}
	for _, link := range pitches {
		block := link.Parent
		if block == nil || block == root || squash(nodeText(block)) != squash(nodeText(link)) {
			continue
		}
		remove(block)
	}
	var labels []*html.Node
	walkNodes(root, func(n *html.Node) bool {
		if n != root && n.Type == html.ElementNode && isAdLabel(nodeText(n)) && !hasMedia(n) {
			labels = append(labels, n)
			return false
		}
		return true
	})
	for _, n := range labels {
		if n.Parent != nil {
			n.Parent.RemoveChild(n)
			removed = true
		}
	}
	blocks := storyBlocks(root)
	for i, block := range blocks {
		if i < len(blocks)/2 || contains(block, first) || block.Parent == nil {
			continue
		}
		text := squash(nodeText(block))
		if authorBoxLabels[strings.ToLower(strings.ReplaceAll(strings.TrimRight(text, ":："), "’", "'"))] {
			remove(block)
			if i+1 < len(blocks) && blocks[i+1].Parent != nil && !hasMedia(blocks[i+1]) &&
				utf8.RuneCountInString(squash(nodeText(blocks[i+1]))) <= maxAuthorName {
				remove(blocks[i+1])
			}
			continue
		}
		if utf8.RuneCountInString(text) <= maxPitchSentence && hasPitchPhrase(text) ||
			utf8.RuneCountInString(text) <= maxOfferText && subscriptionOffer.MatchString(text) {
			remove(block)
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

// canAbsorb reports whether a pitch block's parent goes with it: short,
// not the story's own container, not a list, quote or table whose other
// items are story, and linking nowhere but to pitches.
func canAbsorb(block, parent, root, first *html.Node, page *url.URL) bool {
	if parent == nil || parent == root || contains(parent, first) {
		return false
	}
	switch block.DataAtom {
	case atom.Li, atom.Dt, atom.Dd, atom.Td, atom.Th, atom.Tr, atom.Blockquote, atom.Figure:
		return false
	}
	switch parent.DataAtom {
	case atom.Ul, atom.Ol, atom.Dl, atom.Table, atom.Tbody, atom.Thead, atom.Tfoot, atom.Blockquote, atom.Figure, atom.Pre:
		return false
	}
	if utf8.RuneCountInString(strings.TrimSpace(nodeText(parent))) > maxPitchText || storyParagraphs(parent, page) > maxPitchParagraphs {
		return false
	}
	others := false
	walkNodes(parent, func(n *html.Node) bool {
		if n.Type == html.ElementNode && n.DataAtom == atom.A {
			if strings.TrimSpace(nodeText(n)) != "" && !isPitchLink(n, page) {
				others = true
			}
			return false
		}
		return !others
	})
	return !others
}

// storyParagraphs counts the paragraphs under n that are not themselves
// pitches, offers or ad labels, so a block that is mostly pitch can go
// whole however its pitch is broken up.
func storyParagraphs(n *html.Node, page *url.URL) int {
	count := 0
	walkNodes(n, func(c *html.Node) bool {
		if c.Type != html.ElementNode || c.DataAtom != atom.P {
			return true
		}
		if !isPitchParagraph(c, page) {
			count++
		}
		return false
	})
	return count
}

// isPitchParagraph reports whether a paragraph is a pitch by its words, an
// offer such as "$110/year" or "45% off", an ad label, or nothing but a
// call-to-action link.
func isPitchParagraph(p *html.Node, page *url.URL) bool {
	text := squash(nodeText(p))
	if text == "" || hasPitchPhrase(text) || isAdLabel(text) || utf8.RuneCountInString(text) <= maxOfferText && subscriptionOffer.MatchString(text) {
		return true
	}
	var links []string
	allPitch := true
	walkNodes(p, func(c *html.Node) bool {
		if c.Type == html.ElementNode && c.DataAtom == atom.A {
			links = append(links, nodeText(c))
			allPitch = allPitch && isPitchLink(c, page)
			return false
		}
		return true
	})
	return len(links) > 0 && allPitch && squash(strings.Join(links, " ")) == text
}

// subscriptionOffer matches a price per period or a discount, which alone
// in a short paragraph is a subscription offer. maxOfferText bounds that
// paragraph, so a story that mentions a price keeps it.
var subscriptionOffer = regexp.MustCompile(`(?i)([$€£¥]\s?\d[\d.,]*\s?(/|per |a )\s?(year|yr|month|mo|week|wk)\b)|(\d[\d.,]*\s?[$€£¥]?\s?/\s?(year|month|mois|an|jahr|monat|ano|mês|año|mes)\b)|(\b\d{1,2}\s?% off\b)`)

const maxOfferText = 60

// storyBlocks are the story's paragraphs and headings, and links standing
// alone outside one, in page order.
func storyBlocks(root *html.Node) []*html.Node {
	var out []*html.Node
	walkNodes(root, func(n *html.Node) bool {
		if n.Type != html.ElementNode {
			return true
		}
		switch n.DataAtom {
		case atom.P, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
			out = append(out, n)
			return false
		case atom.A:
			out = append(out, n)
			return false
		}
		return true
	})
	return out
}

func isPitchLink(a *html.Node, page *url.URL) bool {
	text := strings.ToLower(squash(strings.ReplaceAll(nodeText(a), "’", "'")))
	text = strings.TrimRight(text, ".!→›» ")
	if pitchLinkText[text] {
		return true
	}
	href, ok := attrValue(a, "href")
	if !ok || page == nil {
		return false
	}
	u, err := page.Parse(strings.TrimSpace(href))
	if err != nil || !samePublisher(u, page) {
		return false
	}
	first, _, _ := strings.Cut(strings.Trim(strings.ToLower(u.Path), "/"), "/")
	return slices.Contains(pitchPaths, first) && utf8.RuneCountInString(text) <= 40
}

// samePublisher reports whether two addresses share a registrable domain,
// such as www.example.co.uk and members.example.co.uk.
func samePublisher(a, b *url.URL) bool {
	hostA, hostB := strings.TrimSuffix(strings.ToLower(a.Hostname()), "."), strings.TrimSuffix(strings.ToLower(b.Hostname()), ".")
	if hostA == "" || hostB == "" {
		return false
	}
	if hostA == hostB {
		return true
	}
	domainA, errA := publicsuffix.EffectiveTLDPlusOne(hostA)
	domainB, errB := publicsuffix.EffectiveTLDPlusOne(hostB)
	return errA == nil && errB == nil && domainA == domainB
}

// hasPitchPhrase reports whether text asks the reader to subscribe or
// support the publisher.
func hasPitchPhrase(text string) bool {
	lower := strings.ToLower(strings.ReplaceAll(text, "’", "'"))
	words := " " + strings.Join(strings.FieldsFunc(lower, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '\'' && r != '&' && r != '-'
	}), " ") + " "
	for _, phrase := range pitchPhrases {
		if strings.Contains(words, " "+phrase+" ") {
			return true
		}
	}
	for _, phrase := range pitchPhrasesCJK {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// hasMedia reports whether n holds an image or video.
func hasMedia(n *html.Node) bool {
	found := false
	walkNodes(n, func(c *html.Node) bool {
		if c.Type == html.ElementNode && (c.DataAtom == atom.Img || c.DataAtom == atom.Picture || c.DataAtom == atom.Video || c.DataAtom == atom.Figure) {
			found = true
		}
		return !found
	})
	return found
}

// isAdLabel reports whether text is only an ad label such as
// "Advertisement".
func isAdLabel(text string) bool {
	text = strings.ToLower(squash(text))
	text = strings.TrimFunc(text, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) })
	return adLabels[text]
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
		if siteRefused(err) {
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
	_, err := s.DB.ExecContext(ctx, `UPDATE feeds SET article_results=substr(article_results||?,-?),article_tried=? WHERE id=? AND url<>?`, outcome, recentOutcomes, now.Unix(), feedID, savedPagesURL)
	return err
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
// full copy: the reader has not read the whole story. Being short is not
// enough, since link posts and comics are short and complete; the copy
// must also look cut off, ending in an ellipsis or a "Continue reading"
// link, or come from a source that refuses fetches, where the note says
// the feed copy is all Tidings has.
func excerptOnly(e Entry) bool {
	if e.FullStory || e.SavedPage || storyWords(e.Body) >= excerptWords {
		return false
	}
	return e.SourceFetch == sourceRefusesFetch || looksCutOff(e.Body)
}

// wholeStory reports whether a share page may show e as the article: a copy
// Tidings fetched, or a feed that sent the whole text itself.
func wholeStory(e Entry) bool {
	return e.FullStory || e.SavedPage && e.BodyHTML != "" || e.BodyHTML != "" && !e.PartialStory && storyWords(e.Body) >= excerptWords && !looksCutOff(e.Body)
}

// readMoreEndings are how feeds end a summary that links to the rest.
var readMoreEndings = []string{
	"continue reading", "read more", "read the full story", "read the full article", "read the rest", "keep reading",
	"leia mais", "continue lendo", "weiterlesen", "mehr lesen", "lire la suite", "leer más", "seguir leyendo",
	"続きを読む", "阅读全文", "[…]", "[...]", "(…)", "(...)", "…", "...",
}

// looksCutOff reports whether a feed's text ends the way a summary does:
// in an ellipsis or a link to the rest, before any "The post appeared
// first on" line.
func looksCutOff(body string) bool {
	text := strings.ToLower(squash(body))
	if i := strings.LastIndex(text, "the post "); i >= 0 && strings.Contains(text[i:], " appeared first on ") {
		text = strings.TrimSpace(text[:i])
	}
	text = strings.TrimRight(text, " →›»:!")
	for _, ending := range readMoreEndings {
		if strings.HasSuffix(text, ending) || strings.HasSuffix(strings.TrimSuffix(text, "."), ending) {
			return true
		}
	}
	return false
}

// partialStoryNote says how much of a partial story arrived.
func partialStoryNote(e Entry) string {
	publisher := "The publisher"
	if u, err := url.Parse(e.URL); err == nil && u.Hostname() != "" {
		publisher = strings.TrimPrefix(u.Hostname(), "www.")
	}
	words := storyWords(e.Body)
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
