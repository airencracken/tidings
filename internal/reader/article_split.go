package reader

import (
	"bytes"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Some publishers split one story into several blocks that share a class,
// with ads or sidebars between them, and the blocks are not siblings. A
// readability parser keeps only the best-scoring block, so the story stops
// after the first part and nothing says it is partial. joinSplitBody finds
// the block holding the kept story's first paragraph, moves the children of
// every other block with the same tag and class into it, in page order, and
// returns the page with the blocks joined. Figures and pictures lying
// between two parts move with them, in place, unless they sit in an ad,
// navigation or related-stories block. It returns false when there is
// nothing to join.
func joinSplitBody(page []byte, kept string) ([]byte, bool) {
	lead := leadParagraph(kept)
	if lead == "" {
		return nil, false
	}
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return nil, false
	}
	var found *html.Node
	walkNodes(doc, func(n *html.Node) bool {
		if found == nil && n.Type == html.ElementNode && n.DataAtom == atom.P && strings.HasPrefix(squash(nodeText(n)), lead) {
			found = n
		}
		return found == nil
	})
	if found == nil {
		return nil, false
	}
	block := found.Parent
	for block != nil && !(isBodyBlock(block) && classOf(block) != "") {
		block = block.Parent
	}
	if block == nil {
		return nil, false
	}
	tag, class := block.Data, classOf(block)
	// Every part in page order, the kept block among them, and the images
	// lying between one part and the next.
	var parts []*html.Node
	between := map[*html.Node][]*html.Node{}
	walkNodes(doc, func(n *html.Node) bool {
		if n == block || n.Type == html.ElementNode && n.Data == tag && classOf(n) == class && !contains(n, block) && paragraphs(n) > 0 {
			parts = append(parts, n)
			return false
		}
		if len(parts) > 0 && isStoryImage(n, parts[len(parts)-1]) {
			last := parts[len(parts)-1]
			between[last] = append(between[last], n)
			return false
		}
		return true
	})
	if len(parts) < 2 {
		return nil, false
	}
	// Move everything into the kept block in page order, so the story keeps
	// its order whichever part scored best. Images after the last part are
	// not between parts and stay where they are.
	var sequence []*html.Node
	for i, part := range parts {
		for c := part.FirstChild; c != nil; c = c.NextSibling {
			sequence = append(sequence, c)
		}
		if i < len(parts)-1 {
			sequence = append(sequence, between[part]...)
		}
	}
	for _, n := range sequence {
		n.Parent.RemoveChild(n)
		block.AppendChild(n)
	}
	for _, part := range parts {
		if part != block && part.Parent != nil {
			part.Parent.RemoveChild(part)
		}
	}
	var out bytes.Buffer
	if html.Render(&out, doc) != nil {
		return nil, false
	}
	return out.Bytes(), true
}

// leadParagraph is the start of the first paragraph with enough words to
// find again in the page, squashed; "" when there is none.
func leadParagraph(markup string) string {
	nodes, err := html.ParseFragment(strings.NewReader(markup), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		return ""
	}
	lead := ""
	for _, root := range nodes {
		walkNodes(root, func(n *html.Node) bool {
			if lead == "" && n.Type == html.ElementNode && n.DataAtom == atom.P {
				if text := squash(nodeText(n)); storyWords(text) >= 8 {
					lead = text
					if r := []rune(text); len(r) > 80 {
						lead = string(r[:80])
					}
				}
			}
			return lead == ""
		})
	}
	return lead
}

// walkNodes walks n in document order; f returns false to skip a node's children.
func walkNodes(n *html.Node, f func(*html.Node) bool) {
	if !f(n) {
		return
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkNodes(c, f)
	}
}

func isBodyBlock(n *html.Node) bool {
	return n.Type == html.ElementNode && (n.DataAtom == atom.Div || n.DataAtom == atom.Section || n.DataAtom == atom.Article)
}

func classOf(n *html.Node) string {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == "class" {
			return strings.Join(strings.Fields(a.Val), " ")
		}
	}
	return ""
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// isStoryImage reports whether n is a figure, picture or image that
// belongs to the story: not a tracking pixel, not a linked thumbnail, and
// not inside an ad, navigation or related-stories block below the
// container it shares with the part before it.
func isStoryImage(n, part *html.Node) bool {
	if n.Type != html.ElementNode || n.DataAtom != atom.Figure && n.DataAtom != atom.Picture && n.DataAtom != atom.Img {
		return false
	}
	if n.DataAtom == atom.Img && (nodeAttr(n, "width") == "1" || nodeAttr(n, "height") == "1" || nodeAttr(n, "src") == "" && nodeAttr(n, "srcset") == "") {
		return false
	}
	if n.DataAtom != atom.Img {
		img := false
		walkNodes(n, func(c *html.Node) bool {
			img = img || c.Type == html.ElementNode && (c.DataAtom == atom.Img || c.DataAtom == atom.Source)
			return !img
		})
		if !img {
			return false
		}
	}
	for a := n; a != nil && !contains(a, part); a = a.Parent {
		if a.Type == html.ElementNode && (a.DataAtom == atom.A || a.DataAtom == atom.Nav || a.DataAtom == atom.Aside || a.DataAtom == atom.Footer || a.DataAtom == atom.Header || isChromeBlock(a)) {
			return false
		}
	}
	return true
}

// chromeWords name the blocks around a story that are not story: ads,
// navigation, sharing and links to other stories.
var chromeWords = map[string]bool{
	"ad": true, "ads": true, "advert": true, "adverts": true, "advertisement": true, "advertising": true, "sponsor": true,
	"sponsored": true, "promo": true, "promos": true, "promotion": true, "related": true, "nav": true, "navigation": true,
	"menu": true, "links": true, "share": true, "sharing": true, "social": true, "newsletter": true, "recommended": true,
	"recommendations": true, "onward": true, "outbrain": true, "taboola": true, "teaser": true, "most": true, "popular": true,
	"trending": true, "banner": true, "sidebar": true, "comments": true, "subscribe": true, "paywall": true,
}

// isChromeBlock reports whether an element's class, id, role or data
// attributes name it as an ad, navigation or related-links block. Names
// are split at dashes, underscores and camel case: "PromoImageContainer"
// and "onward-journeys" both count.
func isChromeBlock(n *html.Node) bool {
	for _, a := range n.Attr {
		if a.Namespace != "" || a.Key != "class" && a.Key != "id" && a.Key != "role" && !strings.HasPrefix(a.Key, "data-") {
			continue
		}
		for _, word := range nameWords(a.Val) {
			if chromeWords[word] {
				return true
			}
		}
	}
	return false
}

// nameWords splits an attribute value into lowercase words.
func nameWords(value string) []string {
	var words []string
	var word []rune
	flush := func() {
		if len(word) > 0 {
			words = append(words, strings.ToLower(string(word)))
			word = word[:0]
		}
	}
	runes := []rune(value)
	for i, r := range runes {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && i > 0 && (unicode.IsLower(runes[i-1]) || i+1 < len(runes) && unicode.IsLower(runes[i+1]) && unicode.IsUpper(runes[i-1])):
			flush()
			word = append(word, r)
		default:
			word = append(word, r)
		}
	}
	flush()
	return words
}
