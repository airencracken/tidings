package reader

import (
	"bytes"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Some publishers split one story into several blocks that share a class,
// with ads or sidebars between them, and the blocks are not siblings. A
// readability parser keeps only the best-scoring block, so the story stops
// after the first part and nothing says it is partial. joinSplitBody finds
// the block holding the kept story's first paragraph, moves the children of
// every other block with the same tag and class into it, in page order, and
// returns the page with the blocks joined. It returns false when there is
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
	var before, after []*html.Node
	seen := false
	walkNodes(doc, func(n *html.Node) bool {
		if n == block {
			seen = true
			return false
		}
		if n.Type == html.ElementNode && n.Data == tag && classOf(n) == class && !contains(n, block) {
			if paragraphs(n) > 0 {
				if seen {
					after = append(after, n)
				} else {
					before = append(before, n)
				}
			}
			return false
		}
		return true
	})
	if len(before)+len(after) == 0 {
		return nil, false
	}
	// Earlier parts go in front of the kept block, later parts after it,
	// so the story keeps its order whichever part scored best.
	first := block.FirstChild
	for _, part := range before {
		for part.FirstChild != nil {
			child := part.FirstChild
			part.RemoveChild(child)
			block.InsertBefore(child, first)
		}
		part.Parent.RemoveChild(part)
	}
	for _, part := range after {
		for part.FirstChild != nil {
			child := part.FirstChild
			part.RemoveChild(child)
			block.AppendChild(child)
		}
		part.Parent.RemoveChild(part)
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
				if text := squash(nodeText(n)); len(strings.Fields(text)) >= 8 {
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
