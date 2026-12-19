package reader

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// textSuppressed hold text no reader should see: code, raw markup kept for
// script-less browsers, drawings, and players' "cannot play" fallbacks.
const textSuppressed = "|script|style|iframe|noscript|title|textarea|svg|math|template|video|audio|"

// textBlocks start and end on their own lines in reader text.
const textBlocks = "|p|div|section|article|blockquote|h1|h2|h3|h4|h5|h6|ul|ol|dl|dt|dd|pre|table|caption|tr|figure|figcaption|aside|header|footer|main|nav|hr|details|summary|address|"

// textCells are separated by a space so a table row does not run together.
const textCells = "|td|th|"

func readerText(s string, limit int) string { return extractText(s, limit, true) }
func extractText(s string, limit int, blocks bool) string {
	z := html.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	suppressed := 0
	pre := 0
	// space separates words without doubling spaces or starting a line.
	space := func() {
		if b.Len() == 0 {
			return
		}
		if last, _ := utf8.DecodeLastRuneInString(b.String()); last != ' ' && last != '\n' {
			b.WriteByte(' ')
		}
	}
	// boundary ends a block: paragraphs in reader text, one space in plain.
	boundary := func(breaks string) {
		if blocks {
			b.WriteString(breaks)
		} else {
			space()
		}
	}
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			break
		}
		t := z.Token()
		switch kind {
		case html.StartTagToken, html.SelfClosingTagToken:
			if hasTag(textSuppressed, t.Data) {
				if kind != html.SelfClosingTagToken {
					suppressed++
				}
				continue
			}
			if suppressed > 0 {
				continue
			}
			switch {
			case hasTag(textBlocks, t.Data):
				boundary("\n\n")
			case hasTag(textCells, t.Data):
				space()
			case t.Data == "br":
				boundary("\n")
			case t.Data == "li":
				if blocks {
					if !strings.HasSuffix(b.String(), "\n") && b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString("- ")
				} else {
					space()
				}
			}
			if blocks && t.Data == "pre" {
				pre++
			}
		case html.EndTagToken:
			if hasTag(textSuppressed, t.Data) && suppressed > 0 {
				suppressed--
				continue
			}
			if suppressed > 0 {
				continue
			}
			if blocks && t.Data == "pre" && pre > 0 {
				pre--
			}
			switch {
			case hasTag(textBlocks, t.Data):
				boundary("\n\n")
			case hasTag(textCells, t.Data):
				space()
			case t.Data == "li":
				boundary("\n")
			}
		case html.TextToken:
			if suppressed > 0 {
				continue
			}
			if blocks && pre > 0 {
				b.WriteString(t.Data)
				break
			}
			raw := t.Data
			text := strings.Join(strings.Fields(raw), " ")
			first, _ := utf8.DecodeRuneInString(raw)
			last, _ := utf8.DecodeLastRuneInString(raw)
			if len(raw) > 0 && unicode.IsSpace(first) {
				space()
			}
			b.WriteString(text)
			if len(raw) > 0 && unicode.IsSpace(last) && text != "" {
				space()
			}
		}
		if b.Len() > limit*6 {
			break
		}
	}
	out := b.String()
	if blocks {
		lines := strings.Split(out, "\n")
		clean := []string{}
		blank := false
		for _, line := range lines {
			line = strings.TrimRight(line, " \t\r")
			if strings.TrimSpace(line) == "" {
				if blank {
					continue
				}
				blank = true
				line = ""
			} else {
				blank = false
			}
			clean = append(clean, line)
		}
		out = strings.TrimSpace(strings.Join(clean, "\n"))
	} else {
		out = strings.Join(strings.Fields(out), " ")
	}
	runes := []rune(out)
	if len(runes) > limit {
		out = string(runes[:limit])
	}
	return out
}

// excerptRunes is the longest card summary.
const excerptRunes = 240

var (
	listMarker  = regexp.MustCompile(`^(?:[-*•‣◦·]|\d{1,3}[.)])\s+`)
	creditLine  = regexp.MustCompile(`(?i)^(?:photo(?:graph)?s?|image|picture|illustration|credit|source)(?:\s+(?:by|credit))?\s*[:：]`)
	creditParen = regexp.MustCompile(`(?i)^\((?:[A-Z][\w.&' -]{0,40}\s)?(?:photo|image|illustration)s?\s*/[^)]{0,120}\)\s*`)
)

// cardExcerpt is a story's summary for a card: no list markers, no leading
// photo credit, and cut between words.
func cardExcerpt(body string) string {
	var lines []string
	leading := true
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = strings.TrimSpace(listMarker.ReplaceAllString(line, ""))
		if leading {
			line = strings.TrimSpace(creditParen.ReplaceAllString(line, ""))
			if line == "" || creditLine.MatchString(line) {
				continue
			}
			leading = false
		}
		lines = append(lines, line)
	}
	text := strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
	runes := []rune(text)
	if len(runes) <= excerptRunes {
		return text
	}
	cut := excerptRunes
	for i := excerptRunes; i > excerptRunes/2; i-- {
		if unicode.IsSpace(runes[i]) {
			cut = i
			break
		}
	}
	return strings.TrimRightFunc(string(runes[:cut]), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) && r != ')' && r != '"' && r != '”' && r != '’'
	}) + "…"
}
