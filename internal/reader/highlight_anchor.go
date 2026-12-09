// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// A highlight is anchored by the quoted words plus a little context on each
// side, in the style of a text quote selector. Matching ignores whitespace,
// so markup and line-wrapping changes between renders keep the anchor. If the
// words themselves change, the highlight becomes orphaned and is listed
// separately instead of being lost.
const (
	maxHighlightQuote   = 1000
	maxHighlightContext = 64
	highlightContext    = 32
)

type textAnchor struct {
	Quote, Prefix, Suffix string
}

type textSpan struct {
	Start, End int // rune offsets into the joined text, End exclusive
	Found      bool
}

// ignorable runes do not take part in matching: whitespace, soft hyphens and
// zero-width characters vary between renders without changing the words.
func ignorable(r rune) bool {
	return unicode.IsSpace(r) || r == '\u00ad' || r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\u2060' || r == '\ufeff'
}

// squeeze drops ignorable runes and remembers where each kept rune came from.
func squeeze(text []rune, fold bool) ([]rune, []int) {
	kept := make([]rune, 0, len(text))
	from := make([]int, 0, len(text))
	for i, r := range text {
		if ignorable(r) {
			continue
		}
		if fold {
			r = unicode.ToLower(r)
		}
		kept = append(kept, r)
		from = append(from, i)
	}
	return kept, from
}

func squeezeString(s string, fold bool) []rune {
	kept, _ := squeeze([]rune(s), fold)
	return kept
}

// normalizeQuote collapses whitespace for storage and display.
func normalizeQuote(s string) string {
	return strings.Join(strings.FieldsFunc(s, ignorable), " ")
}

func lastRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[len(r)-n:]
	}
	return string(r)
}

func firstRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

// locateQuote finds the best place for an anchor in text. Exact matches are
// preferred over case-insensitive ones; among several, the one whose
// surroundings agree most with the stored context wins, then the first.
func locateQuote(text []rune, anchor textAnchor) textSpan {
	for _, fold := range []bool{false, true} {
		quote := squeezeString(anchor.Quote, fold)
		if len(quote) == 0 {
			return textSpan{}
		}
		kept, from := squeeze(text, fold)
		prefix := squeezeString(anchor.Prefix, fold)
		suffix := squeezeString(anchor.Suffix, fold)
		best, bestScore := -1, -1
		for i := 0; i+len(quote) <= len(kept); i++ {
			if kept[i] != quote[0] || !runesEqual(kept[i:i+len(quote)], quote) {
				continue
			}
			score := 0
			for k := 1; k <= len(prefix) && i-k >= 0 && kept[i-k] == prefix[len(prefix)-k]; k++ {
				score++
			}
			end := i + len(quote)
			for k := 0; k < len(suffix) && end+k < len(kept) && kept[end+k] == suffix[k]; k++ {
				score++
			}
			if score > bestScore {
				best, bestScore = i, score
			}
		}
		if best >= 0 {
			return textSpan{Start: from[best], End: from[best+len(quote)-1] + 1, Found: true}
		}
	}
	return textSpan{}
}

func runesEqual(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// canonicalAnchor rebuilds the stored quote and context from the article's
// own text at a located span.
func canonicalAnchor(text []rune, span textSpan) textAnchor {
	before := normalizeQuote(string(text[max(0, span.Start-highlightContext*3):span.Start]))
	after := normalizeQuote(string(text[span.End:min(len(text), span.End+highlightContext*3)]))
	return textAnchor{
		Quote:  normalizeQuote(string(text[span.Start:span.End])),
		Prefix: lastRunes(before, highlightContext),
		Suffix: firstRunes(after, highlightContext),
	}
}

type textSegment struct {
	Text   string
	Marks  []int // indexes of the highlights covering this text
	Starts []int // highlights whose first marked text is this segment
}

// segmentPieces splits consecutive pieces of text at highlight boundaries.
// Whitespace-only stretches are never marked, so marks never land where
// markup allows no text, such as between table rows.
func segmentPieces(pieces []string, spans []textSpan) [][]textSegment {
	out := make([][]textSegment, len(pieces))
	started := make([]bool, len(spans))
	offset := 0
	for p, piece := range pieces {
		runes := []rune(piece)
		start, end := offset, offset+len(runes)
		offset = end
		cuts := []int{start, end}
		for _, span := range spans {
			if !span.Found {
				continue
			}
			for _, at := range []int{span.Start, span.End} {
				if at > start && at < end {
					cuts = append(cuts, at)
				}
			}
		}
		sort.Ints(cuts)
		for c := 0; c+1 < len(cuts); c++ {
			a, b := cuts[c], cuts[c+1]
			if a == b {
				continue
			}
			segment := textSegment{Text: string(runes[a-start : b-start])}
			if strings.TrimFunc(segment.Text, ignorable) != "" {
				for i, span := range spans {
					if span.Found && span.Start <= a && span.End >= b {
						segment.Marks = append(segment.Marks, i)
						if !started[i] {
							started[i] = true
							segment.Starts = append(segment.Starts, i)
						}
					}
				}
			}
			out[p] = append(out[p], segment)
		}
	}
	return out
}

// articleTextNodes lists the text nodes of a parsed article fragment in
// document order: the same text a browser reports for a selection.
func articleTextNodes(nodes []*html.Node) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			out = append(out, n)
			return
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return out
}

// parseArticle parses rendered article markup under one detached container,
// so even top-level text nodes have a parent to split them in.
func parseArticle(rendered string) ([]*html.Node, error) {
	nodes, err := html.ParseFragment(strings.NewReader(rendered), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		return nil, err
	}
	root := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	for _, n := range nodes {
		root.AppendChild(n)
	}
	return []*html.Node{root}, nil
}

// articleText returns the reading copy's text as a reader's selection sees it.
func articleText(rendered string) []rune {
	nodes, err := parseArticle(rendered)
	if err != nil {
		return nil
	}
	var b strings.Builder
	for _, n := range articleTextNodes(nodes) {
		b.WriteString(n.Data)
	}
	return []rune(b.String())
}

// markArticle wraps each found highlight in the rendered (already sanitized)
// article and reports which highlights were found. ids name the anchors.
func markArticle(rendered string, anchors []textAnchor, ids []int64) (string, []bool) {
	found := make([]bool, len(anchors))
	if len(anchors) == 0 {
		return rendered, found
	}
	nodes, err := parseArticle(rendered)
	if err != nil {
		return rendered, found
	}
	texts := articleTextNodes(nodes)
	pieces := make([]string, len(texts))
	var joined strings.Builder
	for i, n := range texts {
		pieces[i] = n.Data
		joined.WriteString(n.Data)
	}
	text := []rune(joined.String())
	spans := make([]textSpan, len(anchors))
	for i, anchor := range anchors {
		spans[i] = locateQuote(text, anchor)
		found[i] = spans[i].Found
	}
	segments := segmentPieces(pieces, spans)
	for i, n := range texts {
		marked := false
		for _, segment := range segments[i] {
			if len(segment.Marks) > 0 {
				marked = true
			}
		}
		if !marked {
			continue
		}
		for _, segment := range segments[i] {
			if len(segment.Marks) == 0 {
				n.Parent.InsertBefore(&html.Node{Type: html.TextNode, Data: segment.Text}, n)
				continue
			}
			for _, start := range segment.Starts {
				n.Parent.InsertBefore(&html.Node{Type: html.ElementNode, Data: "span", Attr: []html.Attribute{
					{Key: "class", Val: "highlight-anchor"}, {Key: "id", Val: highlightAnchorID(ids[start])},
				}}, n)
			}
			names := make([]string, len(segment.Marks))
			for k, mark := range segment.Marks {
				names[k] = highlightNumber(ids[mark])
			}
			mark := &html.Node{Type: html.ElementNode, Data: "mark", Attr: []html.Attribute{
				{Key: "class", Val: "highlight"}, {Key: "data-highlight", Val: strings.Join(names, " ")},
			}}
			mark.AppendChild(&html.Node{Type: html.TextNode, Data: segment.Text})
			n.Parent.InsertBefore(mark, n)
		}
		n.Parent.RemoveChild(n)
	}
	var b bytes.Buffer
	for n := nodes[0].FirstChild; n != nil; n = n.NextSibling {
		if html.Render(&b, n) != nil {
			return rendered, make([]bool, len(anchors))
		}
	}
	return b.String(), found
}

func highlightNumber(id int64) string { return strconv.FormatInt(id, 10) }

func highlightAnchorID(id int64) string { return "highlight-" + highlightNumber(id) }

// cleanContext bounds client-supplied context to the stored size.
func cleanContext(raw string, leading bool) string {
	if !utf8.ValidString(raw) {
		return ""
	}
	raw = normalizeQuote(raw)
	if leading {
		return lastRunes(raw, maxHighlightContext)
	}
	return firstRunes(raw, maxHighlightContext)
}
