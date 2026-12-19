// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"strings"
)

// Trimmed fixtures shaped like real pages from the December 2026 audit of
// full-story fetches: the structured data and markup that decide the
// outcome are kept, the story text is placeholder prose.

// fixtureParagraphs is n paragraphs of placeholder story text, each
// numbered so tests can find them and check their order.
func fixtureParagraphs(topic string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "<p>Paragraph %d of the %s story: officials met on Thursday to go over the figures again, and the people who live nearby said they had heard the same promises before.</p>", i+1, topic)
	}
	return b.String()
}

// fixtureText is the same paragraphs as plain text, for articleBody.
func fixtureText(topic string, n int) string {
	var parts []string
	for i := range n {
		parts = append(parts, fmt.Sprintf("Paragraph %d of the %s story: officials met on Thursday to go over the figures again, and the people who live nearby said they had heard the same promises before.", i+1, topic))
	}
	return strings.Join(parts, "\\n\\n")
}

// meteredPage is shaped like The Verge: a metered paywall marks every
// story not free, gives no word count, puts the whole story in
// articleBody, and still serves the whole story.
func meteredPage(paragraphs int, withBody bool) string {
	body := ""
	if withBody {
		body = `,"articleBody":"` + fixtureText("laptop", paragraphs) + `"`
	}
	return `<!DOCTYPE html><html><head><title>Linux app support fixes a laptop problem</title>
<script type="application/ld+json">{"@context":"https://schema.org","@type":"NewsArticle","headline":"Linux app support fixes a laptop problem","url":"https://www.example.com/gadgets/1/laptop-linux","mainEntityOfPage":"https://www.example.com/gadgets/1/laptop-linux","isAccessibleForFree":false` + body + `}</script>
<script type="application/ld+json">{"@context":"https://schema.org","@graph":[{"@type":"NewsArticle","url":"https://www.example.com/gadgets/2/another-story","wordCount":9000}]}</script>
</head><body><nav><a href="/">Home</a></nav><main><article><h1>Linux app support fixes a laptop problem</h1><div class="duet--article--article-body-component">` +
		fixtureParagraphs("laptop", paragraphs) + `</div></article></main><footer>About us</footer></body></html>`
}

// partPage is shaped like Folha and Le Monde: the story is marked not free
// and its paid part named by a CSS selector. Folha sends that part, with
// "Publicidade" labels where its ads go; Le Monde leaves it out and sends
// an opening and a note.
func partPage(selector string, sendsPart bool, paragraphs int) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html><head><title>Flights cancelled after the storm</title><script type="application/ld+json">{"@context":"https://schema.org","@type":["CreativeWork","ReportageNewsArticle"],"url":"https://www.example.net/2026/12/flights.shtml","mainEntityOfPage":{"@type":"WebPage","@id":"https://www.example.net/2026/12/flights.shtml"},"headline":"Flights cancelled after the storm","isAccessibleForFree":false,"hasPart":{"@type":"WebPageElement","isAccessibleForFree":false,"cssSelector":"`)
	b.WriteString(selector)
	b.WriteString(`"}}</script></head><body><nav><a href="/">Home</a></nav><main><article><h1>Flights cancelled after the storm</h1>`)
	if sendsPart {
		b.WriteString(`<div class="c-article-body" itemprop="articleBody">`)
		for i := range paragraphs {
			fmt.Fprintf(&b, "<p>Paragraph %d of the airport story: officials met on Thursday to go over the figures again, and the people who live nearby said they had heard the same promises before.</p>", i+1)
			if i%3 == 2 {
				b.WriteString(`<div class="c-advertising"><p>Publicidade</p></div>`)
			}
		}
		b.WriteString(`</div>`)
	} else {
		b.WriteString(`<section class="article__content">` + fixtureParagraphs("airport", paragraphs) +
			`<p class="article__status">You have 76.77% of this article left to read. The rest is for subscribers only.</p></section>`)
	}
	b.WriteString(`</article></main><footer>About us</footer></body></html>`)
	return b.String()
}

// japaneseSentence is 39 characters of Japanese and two punctuation
// marks, counted as 39 words.
const japaneseSentence = "名古屋市西区の神社には年末から多くの参拝者が訪れ、境内は朝から長い列ができていた。"

// japanesePage is shaped like Asahi: Japanese text without spaces and a
// wordCount in characters.
func japanesePage(wordCount, paragraphs int) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<!DOCTYPE html><html lang="ja"><head><title>羊神社に参拝者</title><script type="application/ld+json">{"@context":"https://schema.org","@type":"NewsArticle","headline":"羊神社に参拝者","wordCount":%d}</script></head><body><main><article><h1>羊神社に参拝者</h1><div class="nfyQp">`, wordCount)
	for range paragraphs {
		b.WriteString("<p>" + japaneseSentence + japaneseSentence + japaneseSentence + "</p>")
	}
	b.WriteString(`</div><div><p>有料会員になると会員限定の有料記事もお読みいただけます。</p><p>※無料期間中に解約した場合、料金はかかりません</p></div></article></main></body></html>`)
	return b.String()
}

// splitImagePage is shaped like the BBC: the story's text blocks share a
// class, and between them sit an image block with its caption and a
// related-links block with a thumbnail, each in its own wrapper.
func splitImagePage() string {
	text := func(from, to int) string {
		var b strings.Builder
		b.WriteString(`<div data-block="text" class="ssrcss-vxwoax-ComponentWrapper"><div data-testid="rich-text"><div class="ssrcss-nqezkk-RichTextContainer e5tfeyi1">`)
		for i := from; i <= to; i++ {
			b.WriteString("<p>" + storyParagraph(0, i) + "</p>")
		}
		b.WriteString(`</div></div></div>`)
		return b.String()
	}
	return `<!DOCTYPE html><html><head><title>Court hears the case</title></head><body><header><nav><a href="/">Home</a></nav></header><main><article><div class="ssrcss-15twdc6-Stack">` +
		`<h1>Court hears the case</h1>` + text(0, 4) +
		`<div data-block="image" class="ssrcss-l7emlr-ComponentWrapper"><div data-testid="image" class="ssrcss-1uy5kw5-FullWidthWrapper"><figure class="ssrcss-hc6arm-StyledFigure"><div class="ssrcss-ab5fd8-StyledFigureContainer"><picture><source srcset="https://images.example.com/court-640.webp 640w" type="image/webp"><img alt="Court sketch of the hearing" src="https://images.example.com/court.jpg" width="999" height="561"></picture></div><figcaption>A sketch of the hearing on Friday</figcaption></figure></div></div>` +
		text(5, 8) +
		`<div data-block="links" class="ssrcss-vxwoax-ComponentWrapper"><div class="ssrcss-1ulytiq-LinkIconContainer"><img alt="" src="https://images.example.com/related-thumb.jpg" width="120" height="80"></div><a href="/news/other">Related: an earlier hearing</a></div>` +
		`<div data-component="ad-slot" class="ssrcss-adslot"><img src="https://ads.example.com/banner.jpg" alt="" width="300" height="250"></div>` +
		text(9, 12) +
		`</div></article></main><div data-component="mostRead" class="ssrcss-w3fj6k-OnwardJourneysContainerWrapper"><img src="https://images.example.com/most-read.jpg" alt=""><p>Most read story teaser text that should not be in the article.</p></div></body></html>`
}
