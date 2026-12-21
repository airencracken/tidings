package reader

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const maxArticleHTML = 512 << 10

// Bounds for the few numeric attributes the sanitizer keeps.
const (
	maxListStart = 100000
	maxCellSpan  = 100
	maxFragment  = 64
)

// articleTags are rebuilt as themselves; every other element is unwrapped,
// renamed, replaced, or dropped by the sanitizer below.
const articleTags = "|p|br|hr|h1|h2|h3|h4|h5|h6|ul|ol|li|blockquote|pre|code|strong|b|em|i|s|del|sub|sup|a|figure|figcaption|table|thead|tbody|tfoot|tr|th|td|dl|dt|dd|div|section|article|caption|mark|abbr|time|details|summary|cite|small|"

// droppedTags are removed with everything inside them.
const droppedTags = "|script|style|svg|form|input|button|textarea|select|template|head|nav|title|canvas|dialog|noembed|noframes|source|track|map|"

// blockTags become a plain div so their content keeps its own block.
const blockTags = "|aside|header|main|center|"

// Render only this allowlist, rebuilding every attribute. The same boundary is
// used for publisher HTML, downloaded articles, and stored/restored content.
func articleHTML(raw, base string, imageURL func(string) string) string {
	if len(raw) > maxArticleHTML {
		return ""
	}
	context := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(raw), context)
	if err != nil {
		return ""
	}
	s := &sanitizer{base: base, imageURL: imageURL, paid: map[*html.Node]bool{}, share: map[*html.Node]bool{}}
	s.baseURL, _ = url.Parse(base)
	// ParseFragment returns detached nodes; join them so each can see its
	// neighbors.
	input := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	for _, n := range nodes {
		input.AppendChild(n)
	}
	root := &html.Node{Type: html.ElementNode, Data: "div"}
	s.children(input, root, -1)
	s.settle(root)
	var b bytes.Buffer
	for n := root.FirstChild; n != nil; n = n.NextSibling {
		if html.Render(&b, n) != nil {
			return ""
		}
	}
	if b.Len() > maxArticleHTML {
		return ""
	}
	return b.String()
}

type sanitizer struct {
	base     string
	baseURL  *url.URL
	imageURL func(string) string
	count    int
	// paid marks rebuilt links that were sponsored and paid-tracked.
	paid map[*html.Node]bool
	// share marks rebuilt links to share forms; shared counts the share
	// buttons and badges left out.
	share  map[*html.Node]bool
	shared int
}

func attrMap(n *html.Node) map[string]string {
	attrs := map[string]string{}
	for _, a := range n.Attr {
		if a.Namespace == "" {
			attrs[a.Key] = a.Val
		}
	}
	return attrs
}

func hasTag(list, tag string) bool { return strings.Contains(list, "|"+tag+"|") }

func (s *sanitizer) walk(n, parent *html.Node, depth int) {
	s.count++
	if s.count > 12000 || depth > 64 {
		return
	}
	if n.Type == html.TextNode {
		parent.AppendChild(&html.Node{Type: html.TextNode, Data: n.Data})
		return
	}
	if n.Type != html.ElementNode {
		return
	}
	tag := n.Data
	if tag == "math" {
		if text := mathText(n); text != "" {
			parent.AppendChild(&html.Node{Type: html.TextNode, Data: text})
		}
		return
	}
	if n.Namespace != "" || hasTag(droppedTags, tag) {
		return
	}
	attrs := attrMap(n)
	switch tag {
	case "iframe", "embed", "object":
		s.embed(tag, attrs, parent)
		return
	case "video", "audio":
		s.media(n, tag, attrs, parent)
		return
	case "noscript":
		s.noscript(n, parent, depth)
		return
	case "img":
		if s.isLinkedBadge(n, attrs) {
			return
		}
		s.image(attrs, parent)
		return
	case "span":
		if code, ok := attrs["data-cfemail"]; ok {
			if address := cloudflareEmail(code); address != "" {
				s.mailLink(parent, address)
				return
			}
		}
	case "footer":
		// Only a quotation's or figure's footer is an attribution; a page
		// footer is site furniture.
		if !hasAncestor(parent, "blockquote", "figure") {
			return
		}
		out := &html.Node{Type: html.ElementNode, Data: "div", Attr: []html.Attribute{{Key: "class", Val: "attribution"}}}
		parent.AppendChild(out)
		s.children(n, out, depth)
		return
	}
	if hasTag(blockTags, tag) {
		out := &html.Node{Type: html.ElementNode, Data: "div"}
		parent.AppendChild(out)
		s.children(n, out, depth)
		return
	}
	if !hasTag(articleTags, tag) {
		s.children(n, parent, depth)
		return
	}
	out := &html.Node{Type: html.ElementNode, Data: tag}
	email := ""
	switch tag {
	case "a":
		if s.skipLink(n, attrs) {
			return
		}
		if s.isSocialButton(n, attrs["href"]) {
			s.shared++
			return
		}
		s.share[out] = isShareLink(attrs["href"])
		email = s.linkAttrs(out, attrs)
	case "ol":
		if start, ok := boundedInt(attrs["start"], 0, maxListStart); ok && start != 1 {
			out.Attr = append(out.Attr, html.Attribute{Key: "start", Val: strconv.Itoa(start)})
		}
	case "td", "th":
		for _, key := range []string{"colspan", "rowspan"} {
			if span, ok := boundedInt(attrs[key], 2, maxCellSpan); ok {
				out.Attr = append(out.Attr, html.Attribute{Key: key, Val: strconv.Itoa(span)})
			}
		}
	case "abbr":
		if title := attrText(attrs["title"], 300); title != "" {
			out.Attr = append(out.Attr, html.Attribute{Key: "title", Val: title})
		}
	case "time":
		if stamp := strings.TrimSpace(attrs["datetime"]); stamp != "" && len(stamp) <= 40 && datetimeValue.MatchString(stamp) {
			out.Attr = append(out.Attr, html.Attribute{Key: "datetime", Val: stamp})
		}
	case "div":
		if attrs["class"] == "attribution" {
			out.Attr = append(out.Attr, html.Attribute{Key: "class", Val: "attribution"})
		}
	case "small":
		if attrs["class"] == "image-caption" {
			out.Attr = append(out.Attr, html.Attribute{Key: "class", Val: "image-caption"})
		}
	}
	id := attrs["id"]
	if id == "" && tag == "a" {
		id = attrs["name"]
	}
	// Ids are namespaced here; settle keeps only those a link points at.
	if id = fragmentID(id); id != "" {
		out.Attr = append(out.Attr, html.Attribute{Key: "id", Val: id})
	}
	parent.AppendChild(out)
	s.children(n, out, depth)
	if email != "" {
		// A Cloudflare-protected address reads "[email protected]" until
		// its script runs; show the decoded address instead.
		if text := strings.Join(strings.Fields(nodeText(out)), " "); text == "" || strings.Contains(strings.ToLower(text), "email protected") {
			for c := out.FirstChild; c != nil; c = out.FirstChild {
				out.RemoveChild(c)
			}
			out.AppendChild(&html.Node{Type: html.TextNode, Data: email})
		}
	}
}

func (s *sanitizer) children(n, out *html.Node, depth int) {
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		s.walk(child, out, depth+1)
	}
}

var skipContent = regexp.MustCompile(`(?i)^skip\s+(?:to|navigation)\b`)

// skipLink drops "Skip to content" style links; they point at page furniture
// that is not part of the story.
func (s *sanitizer) skipLink(n *html.Node, attrs map[string]string) bool {
	if !strings.HasPrefix(strings.TrimSpace(attrs["href"]), "#") {
		return false
	}
	return skipContent.MatchString(strings.TrimSpace(nodeText(n)))
}

// linkAttrs rebuilds a link's attributes and returns the decoded address of a
// Cloudflare-protected email link.
func (s *sanitizer) linkAttrs(out *html.Node, attrs map[string]string) string {
	raw := strings.TrimSpace(attrs["href"])
	if i := strings.Index(raw, "/cdn-cgi/l/email-protection#"); i >= 0 {
		if address := cloudflareEmail(raw[i+len("/cdn-cgi/l/email-protection#"):]); address != "" {
			out.Attr = []html.Attribute{{Key: "href", Val: "mailto:" + address}}
			return address
		}
		return ""
	}
	if id, ok := s.fragment(raw); ok {
		if id != "" {
			out.Attr = []html.Attribute{{Key: "href", Val: "#" + id}}
		}
		return ""
	}
	if address := mailtoAddress(raw); address != "" {
		out.Attr = []html.Attribute{{Key: "href", Val: "mailto:" + address}}
		return ""
	}
	link := articleLink(raw, s.base)
	if link == "" {
		return ""
	}
	out.Attr = []html.Attribute{{Key: "href", Val: link}, {Key: "rel", Val: "noopener noreferrer"}, {Key: "referrerpolicy", Val: "no-referrer"}}
	if attrs["class"] == "media-link" {
		out.Attr = append(out.Attr, html.Attribute{Key: "class", Val: "media-link"})
	}
	if paidLink(raw, attrs["rel"]) {
		s.paid[out] = true
	}
	return ""
}

// paidLink reports a sponsored link carrying paid campaign tracking.
func paidLink(raw, rel string) bool {
	rels := " " + strings.ToLower(strings.Join(strings.Fields(rel), " ")) + " "
	if !strings.Contains(rels, " sponsored ") && !strings.Contains(rels, " nofollow ") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	for key, values := range u.Query() {
		if strings.EqualFold(key, "utm_medium") {
			for _, v := range values {
				if strings.HasPrefix(strings.ToLower(v), "paid") {
					return true
				}
			}
		}
	}
	return false
}

// fragment reports whether raw points at this same page and returns the
// namespaced id it targets.
func (s *sanitizer) fragment(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "#") {
		frag, err := url.PathUnescape(raw[1:])
		if err != nil {
			frag = raw[1:]
		}
		return fragmentID(frag), true
	}
	if s.baseURL == nil || s.baseURL.Host == "" || raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	u = s.baseURL.ResolveReference(u)
	if u.Fragment == "" || !strings.EqualFold(u.Scheme, s.baseURL.Scheme) || !strings.EqualFold(u.Host, s.baseURL.Host) || u.EscapedPath() != s.baseURL.EscapedPath() || u.RawQuery != s.baseURL.RawQuery {
		return "", false
	}
	return fragmentID(u.Fragment), true
}

// fragmentID keeps the safe characters of a publisher id and namespaces it,
// so a story can never clobber an id the page itself uses.
func fragmentID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r < utf8.RuneSelf && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			b.WriteRune(r)
		}
		if b.Len() >= maxFragment {
			break
		}
	}
	id := b.String()
	if id == "" {
		return ""
	}
	if !strings.HasPrefix(id, "fn-") {
		id = "fn-" + id
	}
	if len(id) > maxFragment {
		id = id[:maxFragment]
	}
	return id
}

var emailAddress = regexp.MustCompile(`^[A-Za-z0-9.!#$%&'*+/=?^_{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$`)

func validEmail(address string) bool {
	return len(address) <= 254 && emailAddress.MatchString(address)
}

// mailtoAddress returns the plain address of a mailto link, or "" when the
// link is not a single well-formed address.
func mailtoAddress(raw string) string {
	if len(raw) < 7 || !strings.EqualFold(raw[:7], "mailto:") {
		return ""
	}
	address, _, _ := strings.Cut(raw[7:], "?")
	address, err := url.PathUnescape(address)
	if err != nil || !validEmail(address) {
		return ""
	}
	return address
}

// cloudflareEmail decodes Cloudflare's email obfuscation: hex bytes whose
// first byte is the XOR key for the rest.
func cloudflareEmail(code string) string {
	data, err := hex.DecodeString(strings.TrimSpace(code))
	if err != nil || len(data) < 2 || len(data) > 255 {
		return ""
	}
	out := make([]byte, len(data)-1)
	for i, c := range data[1:] {
		out[i] = c ^ data[0]
	}
	if address := string(out); validEmail(address) {
		return address
	}
	return ""
}

func (s *sanitizer) mailLink(parent *html.Node, address string) {
	if hasAncestor(parent, "a") {
		parent.AppendChild(&html.Node{Type: html.TextNode, Data: address})
		return
	}
	link := &html.Node{Type: html.ElementNode, Data: "a", Attr: []html.Attribute{{Key: "href", Val: "mailto:" + address}}}
	link.AppendChild(&html.Node{Type: html.TextNode, Data: address})
	parent.AppendChild(link)
}

var datetimeValue = regexp.MustCompile(`^[0-9][0-9:+\-TZ. W]*$`)

func boundedInt(raw string, low, high int) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < low || n > high {
		return 0, false
	}
	return n, true
}

func hasAncestor(n *html.Node, tags ...string) bool {
	for ; n != nil; n = n.Parent {
		for _, tag := range tags {
			if n.Type == html.ElementNode && n.Data == tag {
				return true
			}
		}
	}
	return false
}

// mathText keeps a formula readable as text: its alttext, its TeX
// annotation, or else the text of its presentation markup.
func mathText(n *html.Node) string {
	if alt := attrText(attrMap(n)["alttext"], 500); alt != "" {
		return alt
	}
	tex := ""
	var b strings.Builder
	var walk func(*html.Node, int)
	walk = func(n *html.Node, depth int) {
		if depth > 64 {
			return
		}
		if n.Type == html.ElementNode && (n.Data == "annotation" || n.Data == "annotation-xml") {
			if tex == "" && strings.Contains(strings.ToLower(attrMap(n)["encoding"]), "tex") {
				tex = nodeText(n)
			}
			return
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, depth+1)
		}
	}
	walk(n, 0)
	if text := attrText(tex, 500); text != "" {
		return text
	}
	return attrText(b.String(), 500)
}

// mediaLink adds a visible link standing in for media the page cannot play.
func (s *sanitizer) mediaLink(parent *html.Node, href, label string) {
	if hasAncestor(parent, "a") {
		parent.AppendChild(&html.Node{Type: html.TextNode, Data: label})
		return
	}
	link := &html.Node{Type: html.ElementNode, Data: "a", Attr: []html.Attribute{{Key: "href", Val: href}, {Key: "rel", Val: "noopener noreferrer"}, {Key: "referrerpolicy", Val: "no-referrer"}, {Key: "class", Val: "media-link"}}}
	link.AppendChild(&html.Node{Type: html.TextNode, Data: label})
	parent.AppendChild(link)
}

func displayHost(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func withTitle(label, title string) string {
	if title = attrText(title, 300); title != "" {
		return label + ": " + title
	}
	return label
}

var embedID = regexp.MustCompile(`^[A-Za-z0-9_-]{6,32}$`)

// embedPage names the page behind an embedded player and what it plays.
func (s *sanitizer) embedPage(raw string) (string, string) {
	address := mediaAddress(raw, s.base)
	if address == "" {
		return "", ""
	}
	u, err := url.Parse(address)
	if err != nil {
		return "", ""
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch {
	case (host == "youtube.com" || host == "m.youtube.com" || host == "youtube-nocookie.com") && len(parts) == 2 && parts[0] == "embed" && embedID.MatchString(parts[1]):
		return "https://www.youtube.com/watch?v=" + parts[1], "Video"
	case host == "player.vimeo.com" && len(parts) >= 2 && parts[0] == "video" && isDigits(parts[1]):
		return "https://vimeo.com/" + parts[1], "Video"
	}
	link := articleLink(address, s.base)
	for _, audio := range []string{"soundcloud.com", "open.spotify.com", "podcasts.apple.com", "bandcamp.com", "anchor.fm", "megaphone.fm", "simplecast.com", "buzzsprout.com", "omny.fm", "art19.com"} {
		if host == audio || strings.HasSuffix(host, "."+audio) {
			return link, "Audio"
		}
	}
	for _, video := range []string{"youtube.com", "youtu.be", "vimeo.com", "dailymotion.com", "twitch.tv", "tiktok.com", "ted.com"} {
		if host == video || strings.HasSuffix(host, "."+video) {
			return link, "Video"
		}
	}
	return link, "Embed"
}

func isDigits(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// embed replaces a player the page will not run with a link to its page.
func (s *sanitizer) embed(tag string, attrs map[string]string, parent *html.Node) {
	raw := attrs["src"]
	if tag == "object" {
		raw = attrs["data"]
	}
	if strings.TrimSpace(raw) == "" {
		raw = attrs["data-src"]
	}
	page, kind := s.embedPage(raw)
	if page == "" {
		return
	}
	s.mediaLink(parent, page, withTitle(kind+" on "+displayHost(page), attrs["title"]))
}

// media replaces a video or audio element, whose fallback text only says the
// browser cannot play it, with a link to the file and the video's poster.
func (s *sanitizer) media(n *html.Node, tag string, attrs map[string]string, parent *html.Node) {
	address := mediaAddress(attrs["src"], s.base)
	for c := n.FirstChild; c != nil && address == ""; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == "source" {
			address = mediaAddress(attrMap(c)["src"], s.base)
		}
	}
	if tag == "video" && s.imageURL != nil && attrs["poster"] != "" {
		s.image(map[string]string{"src": attrs["poster"], "alt": attrs["title"]}, parent)
	}
	if address == "" {
		return
	}
	kind := "Video"
	if tag == "audio" {
		kind = "Audio"
	}
	s.mediaLink(parent, address, withTitle(kind+" on "+displayHost(address), attrs["title"]))
}

// noscript reads the image a lazy-loading page keeps for script-less
// readers, unless the image just before it already worked.
func (s *sanitizer) noscript(n, parent *html.Node, depth int) {
	prev := n.PrevSibling
	for prev != nil && prev.Type == html.TextNode && strings.TrimSpace(prev.Data) == "" {
		prev = prev.PrevSibling
	}
	if prev != nil && prev.Type == html.ElementNode && s.usableImage(prev) {
		return
	}
	var found []*html.Node
	var find func(*html.Node, int)
	find = func(n *html.Node, depth int) {
		if depth > 64 || len(found) >= 8 {
			return
		}
		if n.Type == html.ElementNode && n.Namespace == "" && (n.Data == "img" || n.Data == "picture") {
			found = append(found, n)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c, depth+1)
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			if len(c.Data) > 64<<10 {
				continue
			}
			nodes, err := html.ParseFragment(strings.NewReader(c.Data), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
			if err != nil {
				continue
			}
			for _, node := range nodes {
				find(node, 0)
			}
			continue
		}
		find(c, 0)
	}
	for _, image := range found {
		s.walk(image, parent, depth+1)
	}
}

func (s *sanitizer) usableImage(n *html.Node) bool {
	if n.Data == "img" {
		return s.imageAddress(attrMap(n)) != ""
	}
	if n.Data == "picture" {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && c.Data == "img" && s.imageAddress(attrMap(c)) != "" {
				return true
			}
		}
	}
	return false
}

// imageAddress finds an image's real address, looking past the placeholder
// a lazy-loading page puts in src.
func (s *sanitizer) imageAddress(attrs map[string]string) string {
	src := strings.TrimSpace(attrs["src"])
	if len(src) >= 5 && strings.EqualFold(src[:5], "data:") {
		src = ""
	}
	for _, raw := range []string{src, attrs["data-src"], attrs["data-lazy-src"], attrs["data-original"], largestSource(attrs["srcset"]), largestSource(attrs["data-srcset"])} {
		if address := mediaAddress(raw, s.base); address != "" {
			return address
		}
	}
	return ""
}

// largestSource picks the widest candidate of a srcset.
func largestSource(srcset string) string {
	best, bestScore := "", -1.0
	fields := strings.Fields(srcset)
	for i := 0; i < len(fields) && i < 200; i++ {
		address := fields[i]
		score := 1.0
		if strings.HasSuffix(address, ",") {
			address = strings.TrimSuffix(address, ",")
		} else if i+1 < len(fields) {
			descriptor := strings.TrimSuffix(fields[i+1], ",")
			if n, err := strconv.ParseFloat(strings.TrimRight(descriptor, "wx"), 64); err == nil && (strings.HasSuffix(descriptor, "w") || strings.HasSuffix(descriptor, "x")) {
				score = n
				i++
			}
		}
		if address != "" && score > bestScore {
			best, bestScore = address, score
		}
	}
	return best
}

func dimension(raw string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(raw), "px"))
	return n, err == nil
}

func isEmojiImage(attrs map[string]string, address string) bool {
	for _, class := range strings.Fields(strings.ToLower(attrs["class"])) {
		if class == "emoji" || class == "wp-smiley" {
			return true
		}
	}
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "s.w.org") && strings.Contains(u.Path, "/images/core/emoji/") || strings.Contains(u.Path, "/twemoji/")
}

// image keeps an image when images are on, or leaves a link to it when they
// are off, so readers know something was there.
func (s *sanitizer) image(attrs map[string]string, parent *html.Node) {
	width, hasWidth := dimension(attrs["width"])
	height, hasHeight := dimension(attrs["height"])
	if hasWidth && width <= 2 || hasHeight && height <= 2 {
		return
	}
	address := s.imageAddress(attrs)
	if address == "" {
		return
	}
	alt := attrText(attrs["alt"], 300)
	if isEmojiImage(attrs, address) {
		local := ""
		if s.imageURL != nil {
			local = s.imageURL(address)
		}
		if local == "" {
			if alt != "" {
				parent.AppendChild(&html.Node{Type: html.TextNode, Data: alt})
			}
			return
		}
		parent.AppendChild(&html.Node{Type: html.ElementNode, Data: "img", Attr: []html.Attribute{{Key: "src", Val: local}, {Key: "alt", Val: alt}, {Key: "class", Val: "emoji"}, {Key: "loading", Val: "lazy"}, {Key: "decoding", Val: "async"}, {Key: "data-feed-image", Val: ""}}})
		return
	}
	local := ""
	if s.imageURL != nil {
		local = s.imageURL(address)
	}
	if local == "" {
		// A picture the page will not show, with images off or not yet
		// cached for a share page, leaves a link to it, which loads
		// nothing until followed; decorative ones leave nothing.
		_, hasAlt := attrs["alt"]
		role := strings.ToLower(strings.TrimSpace(attrs["role"]))
		decorative := role == "presentation" || role == "none" || strings.EqualFold(attrs["aria-hidden"], "true") || hasWidth && hasHeight && width <= 48 && height <= 48
		if hasAlt && alt == "" && decorative {
			return
		}
		s.mediaLink(parent, address, withTitle("Image", alt))
	} else {
		picture := &html.Node{Type: html.ElementNode, Data: "img", Attr: []html.Attribute{{Key: "src", Val: local}, {Key: "alt", Val: alt}, {Key: "loading", Val: "lazy"}, {Key: "decoding", Val: "async"}, {Key: "data-feed-image", Val: ""}}}
		// An icon keeps its size, or it would show as large as its file.
		if isSmall(attrs) {
			width, height := statedSize(attrs)
			if width == 0 {
				width = height
			}
			picture.Attr = append(picture.Attr, html.Attribute{Key: "width", Val: strconv.Itoa(width)})
		}
		parent.AppendChild(picture)
	}
	// A title often carries the point of the picture (a comic's punchline);
	// show it as a caption rather than a hover tooltip.
	if title := attrText(attrs["title"], 600); title != "" && !strings.EqualFold(title, alt) {
		caption := &html.Node{Type: html.ElementNode, Data: "small", Attr: []html.Attribute{{Key: "class", Val: "image-caption"}}}
		if parent.Type == html.ElementNode && parent.Data == "figure" {
			caption = &html.Node{Type: html.ElementNode, Data: "figcaption"}
		}
		caption.AppendChild(&html.Node{Type: html.TextNode, Data: title})
		parent.AppendChild(caption)
	}
}

// prunable elements are removed when sanitizing leaves them with no text and
// no image.
const prunable = "|p|li|figure|figcaption|a|ul|ol|dl|dt|dd|div|section|article|blockquote|h1|h2|h3|h4|h5|h6|details|summary|"

// sponsorBlocks are removed when every link in them is a paid placement.
const sponsorBlocks = "|p|li|div|section|figure|ul|ol|dl|blockquote|"

var dateOnly = regexp.MustCompile(`(?i)^(?:(?:mon|tue|wed|thu|fri|sat|sun)[a-z]*\.?,?\s+)?(?:\d{1,2}(?:st|nd|rd|th)?\s+(?:jan|feb|mar|apr|may|jun|jul|aug|sep|sept|oct|nov|dec)[a-z]*\.?,?\s+\d{4}|(?:jan|feb|mar|apr|may|jun|jul|aug|sep|sept|oct|nov|dec)[a-z]*\.?\s+\d{1,2}(?:st|nd|rd|th)?,?\s+\d{4}|\d{4}-\d{2}-\d{2}|\d{1,2}[/.]\d{1,2}[/.]\d{2,4})$`)

// settle drops ids no remaining link points at and prunes junk, repeating
// while pruning removes links, so a second pass finds nothing to change.
func (s *sanitizer) settle(root *html.Node) {
	for range 4 {
		refs := map[string]bool{}
		eachElement(root, func(n *html.Node) {
			for _, a := range n.Attr {
				if a.Key == "href" && strings.HasPrefix(a.Val, "#") {
					refs[a.Val[1:]] = true
				}
			}
		})
		eachElement(root, func(n *html.Node) {
			kept := n.Attr[:0]
			for _, a := range n.Attr {
				if a.Key != "id" || refs[a.Val] {
					kept = append(kept, a)
				}
			}
			n.Attr = kept
		})
		if !s.prune(root) {
			return
		}
	}
}

func eachElement(n *html.Node, visit func(*html.Node)) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			visit(c)
		}
		eachElement(c, visit)
	}
}

// prune removes what sanitizing left behind: empty wrappers, list items
// holding only a date, and blocks made only of paid links. It reports whether
// it removed anything.
func (s *sanitizer) prune(n *html.Node) bool {
	removed := false
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if s.prune(c) {
			removed = true
		}
		if c.Type == html.ElementNode && s.junk(c) {
			n.RemoveChild(c)
			removed = true
		}
		c = next
	}
	return removed
}

func (s *sanitizer) junk(n *html.Node) bool {
	text := strings.TrimSpace(nodeText(n))
	image := hasImage(n)
	for _, a := range n.Attr {
		if a.Key == "id" {
			return false
		}
	}
	if hasTag(prunable, n.Data) && text == "" && !image {
		return true
	}
	if n.Data == "li" && !image && dateOnly.MatchString(strings.Join(strings.Fields(text), " ")) {
		return true
	}
	if s.shared > 0 && !image && hasTag(prunable, n.Data) && shareLabel.MatchString(squash(text)) {
		return true
	}
	if hasTag(sponsorBlocks, n.Data) {
		links, paid, share, linkText := 0, 0, 0, 0
		var walk func(*html.Node)
		walk = func(c *html.Node) {
			if c.Type == html.ElementNode && c.Data == "a" {
				links++
				if s.paid[c] {
					paid++
				}
				if s.share[c] {
					share++
				}
				linkText += utf8.RuneCountInString(strings.TrimSpace(nodeText(c)))
				return
			}
			for k := c.FirstChild; k != nil; k = k.NextSibling {
				walk(k)
			}
		}
		walk(n)
		if links > 0 && share == links && !image && utf8.RuneCountInString(text)-linkText <= 40 && linkText <= 40*links {
			s.shared++
			return true
		}
		if links > 0 && paid == links && utf8.RuneCountInString(text)-linkText <= 40 {
			return true
		}
	}
	return false
}

func hasImage(n *html.Node) bool {
	if n.Type == html.ElementNode && n.Data == "img" {
		return true
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if hasImage(c) {
			return true
		}
	}
	return false
}

func mediaAddress(raw, base string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ""
	}
	u, err := b.Parse(strings.TrimSpace(raw))
	if err != nil || raw == "" {
		return ""
	}
	address, err := WebURL(u.String())
	if err != nil {
		return ""
	}
	return address
}
func imageKey(address string) string {
	sum := sha256.Sum256([]byte(address))
	return hex.EncodeToString(sum[:])
}
func inlineImages(raw, base string) map[string]string {
	out := map[string]string{}
	articleHTML(raw, base, func(address string) string {
		key := imageKey(address)
		if len(out) < 64 {
			out[key] = address
		}
		return "/image/" + key
	})
	return out
}

var imageSizeSuffix = regexp.MustCompile(`-(?:\d{2,5}x\d{2,5}|scaled)(\.[A-Za-z0-9]{2,5})$`)

// imageIdentity reduces an image address to what names the picture, so the
// same photo in different sizes or with different query strings matches.
func imageIdentity(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	return host + imageSizeSuffix.ReplaceAllString(u.EscapedPath(), "$1")
}

// storyHeroInBody reports whether the story's lead image already appears in
// its body, where a separate hero would only repeat it.
func storyHeroInBody(e Entry) bool {
	if e.ImageURL == "" || e.BodyHTML == "" {
		return false
	}
	want := imageIdentity(e.ImageURL)
	found := false
	articleHTML(e.BodyHTML, e.URL, func(address string) string {
		if imageIdentity(address) == want {
			found = true
		}
		return "/image/" + imageKey(address)
	})
	return found
}

// tooLongNotice is the shortest story that, arriving without its formatting,
// must have lost it to the size limit rather than never having had any.
const tooLongNotice = 1000

func renderArticle(e Entry, images bool) template.HTML {
	return renderStory(e, images)
}

// renderSharedArticle renders a story for a public share page without
// images: each picture is a link to it, which the page never loads.
func renderSharedArticle(e Entry) template.HTML { return renderStory(e, false) }

func renderStory(e Entry, images bool) template.HTML {
	if e.BodyHTML == "" {
		plain := "<p class=\"plain-article\">" + template.HTMLEscapeString(e.Body) + "</p>"
		if utf8.RuneCountInString(e.Body) < tooLongNotice {
			return template.HTML(plain)
		}
		notice := "This story was too long to show formatted, so here is its plain text"
		if utf8.RuneCountInString(e.Body) >= maxStoryText {
			notice += ", cut short"
		}
		notice += "."
		if link := articleLink(e.URL, e.URL); link != "" {
			notice += ` <a href="` + template.HTMLEscapeString(link) + `" target="_blank" rel="noopener noreferrer">Read it on ` + template.HTMLEscapeString(displayHost(link)) + ` <span class="sr-only">in a new tab</span></a>`
		}
		return template.HTML(`<p class="story-notice" role="note">` + notice + `</p>` + plain)
	}
	var local func(string) string
	if images {
		allowed := inlineImages(e.BodyHTML, e.URL)
		local = func(address string) string {
			key := imageKey(address)
			if allowed[key] == "" {
				return ""
			}
			return fmt.Sprintf("/story/%d/image/%s", e.ID, key)
		}
	}
	return template.HTML(articleHTML(e.BodyHTML, e.URL, local))
}

// attrText is an attribute value as plain text, cut to limit runes without
// a dangling space, so sanitizing it again changes nothing.
func attrText(raw string, limit int) string {
	return strings.TrimSpace(plainText(raw, limit))
}
