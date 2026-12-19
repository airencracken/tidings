package reader

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/quick"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const presentBase = "https://example.org/posts/story"

// Pictographs are spelled as escapes so the source stays plain text.
const (
	chartUp  = "\U0001F4C8"
	party    = "\U0001F389"
	backLink = "↩"
)

func keep(address string) string { return address }

func mustContain(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func mustLack(t *testing.T, got string, bads ...string) {
	t.Helper()
	for _, bad := range bads {
		if strings.Contains(got, bad) {
			t.Errorf("unexpected %q in %s", bad, got)
		}
	}
}

func TestEmbeddedMediaBecomeLinks(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, raw, want string }{
		{"youtube", `<p>Watch:</p><iframe src="https://www.youtube.com/embed/dQw4w9WgXcQ?rel=0" title="The launch"></iframe>`, `<a href="https://www.youtube.com/watch?v=dQw4w9WgXcQ" rel="noopener noreferrer" referrerpolicy="no-referrer" class="media-link">Video on youtube.com: The launch</a>`},
		{"youtube nocookie lazy", `<iframe data-src="https://www.youtube-nocookie.com/embed/abcdefGHIJ_"></iframe>`, `href="https://www.youtube.com/watch?v=abcdefGHIJ_"`},
		{"vimeo", `<iframe src="//player.vimeo.com/video/123456?h=x" title="Clip"></iframe>`, `<a href="https://vimeo.com/123456" rel="noopener noreferrer" referrerpolicy="no-referrer" class="media-link">Video on vimeo.com: Clip</a>`},
		{"spotify", `<iframe src="https://open.spotify.com/embed/episode/xyz"></iframe>`, `>Audio on open.spotify.com</a>`},
		{"generic", `<iframe src="https://maps.example.net/embed?q=1"></iframe>`, `<a href="https://maps.example.net/embed?q=1" rel="noopener noreferrer" referrerpolicy="no-referrer" class="media-link">Embed on maps.example.net</a>`},
		{"object", `<object data="https://www.youtube.com/embed/dQw4w9WgXcQ"><param name="x"></object>`, `watch?v=dQw4w9WgXcQ`},
		{"embed", `<embed src="https://media.example.net/thing.swf">`, `Embed on media.example.net`},
		{"video sources", `<video poster="/poster.jpg" title="Drone flight"><source src="/clip.webm" type="video/webm">Your browser does not support the video tag.</video>`, `<a href="https://example.org/clip.webm" rel="noopener noreferrer" referrerpolicy="no-referrer" class="media-link">Video on example.org: Drone flight</a>`},
		{"audio src", `<audio controls src="https://cdn.example.net/ep.mp3">Audio playback is not supported on your browser.</audio>`, `>Audio on cdn.example.net</a>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := articleHTML(tc.raw, presentBase, nil)
			mustContain(t, got, tc.want)
			mustLack(t, got, "<iframe", "<object", "<embed", "<video", "<audio", "not supported", "does not support")
		})
	}
	// Poster images show only when images are on.
	raw := `<video poster="/poster.jpg" src="/clip.mp4" title="Drone"></video>`
	mustLack(t, articleHTML(raw, presentBase, nil), "poster.jpg")
	mustContain(t, articleHTML(raw, presentBase, keep), `<img src="https://example.org/poster.jpg" alt="Drone"`, `href="https://example.org/clip.mp4"`)
	// An embed inside a link only leaves its label; links never nest.
	nested := articleHTML(`<a href="/watch"><iframe src="https://www.youtube.com/embed/dQw4w9WgXcQ"></iframe></a>`, presentBase, nil)
	if strings.Count(nested, "<a ") != 1 || !strings.Contains(nested, "Video on youtube.com") {
		t.Fatalf("nested embed link: %s", nested)
	}
}

func TestImagesOffLeaveALinkAndTitlesBecomeCaptions(t *testing.T) {
	t.Parallel()
	off := articleHTML(`<p>Before</p><img src="/bridge.jpg" alt="The new bridge"><img src="/second.jpg"><img src="/spacer.gif" alt="" role="presentation"><img src="/icon.png" alt="" width="40" height="40"><img src="/wide.jpg" alt="" width="800" height="400"><img src="/pixel.gif" width="1" height="1">`, presentBase, nil)
	mustContain(t, off,
		`<a href="https://example.org/bridge.jpg" rel="noopener noreferrer" referrerpolicy="no-referrer" class="media-link">Image: The new bridge</a>`,
		`<a href="https://example.org/second.jpg" rel="noopener noreferrer" referrerpolicy="no-referrer" class="media-link">Image</a>`,
		`href="https://example.org/wide.jpg"`)
	mustLack(t, off, "<img", "spacer.gif", "icon.png", "pixel.gif")
	comic := `<img src="https://imgs.example.net/comic.png" alt="Standards" title="Fortunately, the charging one has been solved now that we have all standardized on mini-USB.">`
	for name, imageURL := range map[string]func(string) string{"off": nil, "on": keep} {
		got := articleHTML(comic, presentBase, imageURL)
		mustContain(t, got, `<small class="image-caption">Fortunately, the charging one has been solved now that we have all standardized on mini-USB.</small>`)
		if name == "on" {
			mustContain(t, got, `<img src="https://imgs.example.net/comic.png" alt="Standards"`)
		}
	}
	inFigure := articleHTML(`<figure><img src="/a.jpg" alt="A" title="Taken at dawn"></figure>`, presentBase, keep)
	mustContain(t, inFigure, `<figcaption>Taken at dawn</figcaption>`)
	mustLack(t, articleHTML(`<img src="/a.jpg" alt="Same words" title="same words">`, presentBase, keep), "image-caption", "figcaption")
	// An image inside a link leaves its label inside that link.
	linked := articleHTML(`<a href="/full.jpg"><img src="/thumb.jpg" alt="Thumb"></a>`, presentBase, nil)
	if strings.Count(linked, "<a ") != 1 || !strings.Contains(linked, ">Image: Thumb</a>") {
		t.Fatalf("image link inside link: %s", linked)
	}
	// A picture that is not cached, as on a share page, leaves the same link.
	uncached := articleHTML(`<img src="https://images.example.net/a.jpg" alt="A">`, presentBase, func(string) string { return "" })
	if !strings.Contains(uncached, `href="https://images.example.net/a.jpg"`) || !strings.Contains(uncached, ">Image: A</a>") || strings.Contains(uncached, "<img") {
		t.Fatalf("uncached image link %s", uncached)
	}
}

func TestLazyImagesFindTheirRealAddress(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, raw, want string }{
		{"data-src", `<img src="data:image/gif;base64,R0lGOD" data-src="/real.jpg" alt="Real">`, "https://example.org/real.jpg"},
		{"missing src", `<img data-lazy-src="/lazy.jpg" alt="L">`, "https://example.org/lazy.jpg"},
		{"data-original", `<img data-original="/orig.jpg">`, "https://example.org/orig.jpg"},
		{"srcset largest", `<img srcset="/s.jpg 320w, /l.jpg 1280w, /m.jpg 640w">`, "https://example.org/l.jpg"},
		{"data-srcset density", `<img src="data:," data-srcset="/one.jpg 1x, /two.jpg 2x">`, "https://example.org/two.jpg"},
		{"picture", `<picture><source srcset="/p.webp" type="image/webp"><img src="/p.jpg" alt="P"></picture>`, "https://example.org/p.jpg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := articleHTML(tc.raw, presentBase, keep)
			mustContain(t, got, `<img src="`+tc.want+`"`)
			mustLack(t, got, "data:", "<source", "<picture")
		})
	}
	fallback := articleHTML(`<img class="lazy" src="data:image/svg+xml,%3Csvg%3E"><noscript><img src="/fallback.jpg" alt="Fallback"></noscript>`, presentBase, keep)
	if strings.Count(fallback, "<img") != 1 || !strings.Contains(fallback, `src="https://example.org/fallback.jpg"`) {
		t.Fatalf("noscript fallback: %s", fallback)
	}
	twice := articleHTML(`<img data-src="/real.jpg"><noscript><img src="/real.jpg"></noscript>`, presentBase, keep)
	if strings.Count(twice, "<img") != 1 {
		t.Fatalf("noscript image duplicated: %s", twice)
	}
	if got := articleHTML(`<noscript><p>Enable JavaScript</p><script>x()</script></noscript><p>Body</p>`, presentBase, keep); got != "<p>Body</p>" {
		t.Fatalf("noscript text leaked: %s", got)
	}
}

func TestEmojiImagesStayInlineText(t *testing.T) {
	t.Parallel()
	raw := `<p>Up <img draggable="false" role="img" class="emoji" alt="&#x1F4C8;" src="https://s.w.org/images/core/emoji/15.0.3/72x72/1f4c8.png"> and <img class="wp-smiley" alt=":)" src="/smile.png" style="height:1em"></p>`
	on := articleHTML(raw, presentBase, keep)
	mustContain(t, on, `<img src="https://s.w.org/images/core/emoji/15.0.3/72x72/1f4c8.png" alt="`+chartUp+`" class="emoji"`, `<img src="https://example.org/smile.png" alt=":)" class="emoji"`)
	off := articleHTML(raw, presentBase, nil)
	if off != "<p>Up "+chartUp+" and :)</p>" {
		t.Fatalf("emoji with images off: %s", off)
	}
	// An emoji found only by its address is inline too.
	mustContain(t, articleHTML(`<img alt="&#x1F44D;" src="https://s.w.org/images/core/emoji/14/svg/1f44d.svg">`, presentBase, keep), `class="emoji"`)
	mustLack(t, articleHTML(`<img alt="Chart" src="/chart.png">`, presentBase, keep), "emoji")
}

func TestStructureSurvivesSanitizing(t *testing.T) {
	t.Parallel()
	raw := `<ol start="3"><li>Third</li></ol>` +
		`<table><tr><th colspan="2">Head</th></tr><tr><td rowspan="3">Tall</td><td>Cell</td></tr></table>` +
		`<blockquote><p>To be or not.</p><footer>- <cite>Hamlet</cite></footer></blockquote>` +
		`<footer>Site footer</footer>` +
		`<p>A claim<sup id="fnref1"><a href="#fn1">1</a></sup> and <a href="https://example.org/posts/story#fn2">another</a>.</p>` +
		`<ol><li id="fn1">The source. <a href="#fnref1">&#x21A9;</a></li><li id="fn2">Second.</li><li id="unused">Third.</li></ol>` +
		`<p><a href="mailto:tips@example.org?subject=Hi">Email us</a></p>` +
		`<p>Energy is <math alttext="E = mc^2"><mi>E</mi></math>, area <math><mi>&#x3C0;</mi><msup><mi>r</mi><mn>2</mn></msup></math>, tex <math><semantics><mi>x</mi><annotation encoding="application/x-tex">x^2</annotation></semantics></math>.</p>` +
		`<p><mark>marked</mark> <abbr title="World Health Organization">WHO</abbr> <time datetime="2026-12-01T10:00:00Z">Monday</time></p>` +
		`<details><summary>More</summary><p>Hidden detail</p></details>`
	got := articleHTML(raw, presentBase, nil)
	mustContain(t, got,
		`<ol start="3"><li>Third</li></ol>`,
		`<th colspan="2">Head</th>`, `<td rowspan="3">Tall</td>`,
		`<blockquote><p>To be or not.</p><div class="attribution">- <cite>Hamlet</cite></div></blockquote>`,
		`<sup id="fn-fnref1"><a href="#fn-fn1">1</a></sup>`, `<a href="#fn-fn2">another</a>`,
		`<li id="fn-fn1">The source. <a href="#fn-fnref1">`+backLink+`</a></li>`, `<li id="fn-fn2">Second.</li>`, `<li>Third.</li>`,
		`<a href="mailto:tips@example.org">Email us</a>`,
		"Energy is E = mc^2, area πr2, tex x^2.",
		`<mark>marked</mark>`, `<abbr title="World Health Organization">WHO</abbr>`, `<time datetime="2026-12-01T10:00:00Z">Monday</time>`,
		`<details><summary>More</summary><p>Hidden detail</p></details>`)
	mustLack(t, got, "Site footer", "unused", "<math", "<mi>")
	// A list starting at one, or a cell spanning one, needs no attribute.
	mustContain(t, articleHTML(`<ol start="1"><li>x</li></ol><table><tr><td colspan="1">y</td></tr></table>`, presentBase, nil), "<ol><li>", "<td>y</td>")
}

func TestJunkIsPrunedFromStories(t *testing.T) {
	t.Parallel()
	raw := `<a href="#main">Skip to content</a><a class="skip-link" href="#primary">Skip navigation</a>` +
		`<p>Story text.</p><p></p><p><a href="/share"></a></p><figure><img src="/pixel.gif" width="1" height="1"></figure>` +
		`<ul><li>Real item</li><li>March 3, 2026</li><li>2026-03-03</li><li> </li></ul>` +
		`<ul><li>12 Dec 2026</li></ul>` +
		`<p>Sponsored: <a rel="sponsored nofollow" href="https://ads.example.net/x?utm_medium=paid_social&amp;utm_source=x">Buy now</a></p>` +
		`<p>Read <a rel="nofollow" href="https://example.net/ok?utm_medium=email">this</a> too.</p>` +
		`<p>Contact <a href="/cdn-cgi/l/email-protection#563f38303916332e373b263a337835393b">[email&#160;protected]</a> or <span class="__cf_email__" data-cfemail="563f38303916332e373b263a337835393b">[email&#160;protected]</span>.</p>`
	got := articleHTML(raw, presentBase, nil)
	mustContain(t, got,
		"<p>Story text.</p>", "<ul><li>Real item</li></ul>",
		`<p>Read <a href="https://example.net/ok" rel="noopener noreferrer" referrerpolicy="no-referrer">this</a> too.</p>`,
		`<p>Contact <a href="mailto:info@example.com">info@example.com</a> or <a href="mailto:info@example.com">info@example.com</a>.</p>`)
	mustLack(t, got, "Skip to", "Skip navigation", "<p></p>", "/share", "<figure", "March 3", "2026-03-03", "12 Dec", "Sponsored", "Buy now", "email protected", "cdn-cgi", "<li> </li>")
}

func TestCloudflareEmailDecoding(t *testing.T) {
	t.Parallel()
	if got := cloudflareEmail("563f38303916332e373b263a337835393b"); got != "info@example.com" {
		t.Fatalf("decoded %q", got)
	}
	for _, bad := range []string{"", "56", "zz", "5", strings.Repeat("ab", 300), "00" + fmt.Sprintf("%x", `"><script>@x.y`)} {
		if got := cloudflareEmail(bad); got != "" {
			t.Errorf("%q decoded to %q", bad, got)
		}
	}
}

// TestSanitizerAttributesAdversarial feeds hostile values to every attribute
// the sanitizer now keeps.
func TestSanitizerAttributesAdversarial(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, raw, want string }{
		{"id quotes", `<a href="#x&quot; data-x=&quot;y">j</a><p id="x&quot; data-x=&quot;y">t</p>`, `<p id="fn-xdata-xy">t</p>`},
		{"id clobbers page", `<a href="#reading-position">j</a><p id="reading-position">t</p>`, `<p id="fn-reading-position">t</p>`},
		{"id unicode", `<a href="#%C3%A9t%C3%A9">j</a><p id="&#xE9;t&#xE9;">t</p>`, `<p id="fn-t">t</p>`},
		{"id length", `<a href="#` + strings.Repeat("a", 500) + `">j</a><p id="` + strings.Repeat("a", 500) + `">t</p>`, `<p id="fn-` + strings.Repeat("a", 61) + `">t</p>`},
		{"empty fragment", `<p><a href="#">top</a></p>`, `<p><a>top</a></p>`},
		{"fragment script", `<p><a href="#&lt;script&gt;alert(1)&lt;/script&gt;">x</a></p>`, `<a href="#fn-scriptalert1script">x</a>`},
		{"other page fragment", `<p><a href="https://example.org/elsewhere#fn1">x</a></p>`, `href="https://example.org/elsewhere#fn1"`},
		{"other host fragment", `<p><a href="https://evil.example.net/posts/story#fn1">x</a></p>`, `href="https://evil.example.net/posts/story#fn1"`},
		{"mailto script", `<p><a href="mailto:javascript:alert(1)">x</a></p>`, `<p><a>x</a></p>`},
		{"mailto header injection", `<p><a href="mailto:a@example.org%0Abcc:victim@example.net">x</a></p>`, `<p><a>x</a></p>`},
		{"mailto quote", `<p><a href="mailto:&quot;&gt;&lt;script&gt;@example.org">x</a></p>`, `<p><a>x</a></p>`},
		{"start huge", `<ol start="99999999999"><li>x</li></ol>`, `<ol><li>x</li></ol>`},
		{"start negative", `<ol start="-5"><li>x</li></ol>`, `<ol><li>x</li></ol>`},
		{"start injected", `<ol start="3&quot; onclick=&quot;x"><li>x</li></ol>`, `<ol><li>x</li></ol>`},
		{"start float", `<ol start="1e3"><li>x</li></ol>`, `<ol><li>x</li></ol>`},
		{"colspan huge", `<table><tr><td colspan="100000" rowspan="0">x</td></tr></table>`, `<td>x</td>`},
		{"colspan injected", `<table><tr><td colspan="2 onclick=x">x</td></tr></table>`, `<td>x</td>`},
		{"abbr markup", `<abbr title="&lt;img src=x onerror=bad()&gt;Real">R</abbr>`, `<abbr title="Real">R</abbr>`},
		{"datetime injected", `<time datetime="2026&quot;&gt;&lt;script&gt;">x</time>`, `<time>x</time>`},
		{"class smuggled", `<p class="media-link evil"><a class="attribution" href="/x">x</a></p><div class="attribution evil">y</div><small class="image-caption x">z</small>`, `<p><a href="https://example.org/x" rel="noopener noreferrer" referrerpolicy="no-referrer">x</a></p><div>y</div><small>z</small>`},
		{"embed javascript", `<p>x</p><iframe src="javascript:alert(1)"></iframe><iframe srcdoc="&lt;script&gt;bad()&lt;/script&gt;"></iframe><embed src="data:text/html,bad">`, `<p>x</p>`},
		{"embed private host", `<p>x</p><iframe src="http://127.0.0.1/admin"></iframe><iframe src="http://localhost/x"></iframe>`, `<p>x</p>`},
		{"youtube id junk", `<iframe src="https://www.youtube.com/embed/bad%22id%3E"></iframe>`, `href="https://www.youtube.com/embed/bad%22id%3E"`},
		{"lazy javascript", `<img src="data:," data-src="javascript:alert(1)" srcset="javascript:bad() 2x">`, ``},
		{"video javascript", `<video src="javascript:bad()"><source src="data:video/mp4,x">fallback</video>`, ``},
		{"math script", `<math><mtext><script>bad()</script>safe</mtext></math>`, `safe`},
		{"cfemail script", `<span data-cfemail="00223e3c73637269706174">x</span>`, `x`},
		{"noscript script", `<noscript><img src="/n.jpg" onerror="bad()"><script>bad()</script></noscript>`, `<a href="https://example.org/n.jpg" rel="noopener noreferrer" referrerpolicy="no-referrer" class="media-link">Image</a>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := articleHTML(tc.raw, presentBase, nil)
			if tc.want == "" {
				if got != "" {
					t.Fatalf("got %s", got)
				}
			} else {
				mustContain(t, got, tc.want)
			}
			mustLack(t, got, "onclick", "onerror", "onload", "javascript:", "<script", "srcdoc", "127.0.0.1", "localhost", "data:")
			assertSafeMarkup(t, got)
		})
	}
	// The YouTube id is validated before it reaches the watch address.
	mustLack(t, articleHTML(`<iframe src="https://www.youtube.com/embed/bad%22id%3E"></iframe>`, presentBase, nil), "watch?v=")
}

var (
	safeFragment = regexp.MustCompile(`^#fn-[A-Za-z0-9_-]{1,64}$`)
	smallNumber  = regexp.MustCompile(`^[0-9]{1,6}$`)
)

// assertSafeMarkup checks the sanitizer's whole contract on its output.
func assertSafeMarkup(t testing.TB, rich string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(rich))
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"href": true, "rel": true, "referrerpolicy": true, "start": true, "colspan": true, "rowspan": true, "title": true, "datetime": true, "id": true, "class": true, "src": true, "alt": true, "loading": true, "decoding": true, "data-feed-image": true}
	var check func(*html.Node)
	check = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "iframe", "svg", "math", "form", "input", "object", "embed", "video", "audio", "noscript", "footer", "source":
				t.Fatal("active element", n.Data, rich)
			}
			for _, a := range n.Attr {
				if !allowed[a.Key] {
					t.Fatal("unexpected attribute", a.Key, rich)
				}
				switch a.Key {
				case "href":
					u, err := url.Parse(a.Val)
					ok := err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto" && validEmail(u.Opaque)) || safeFragment.MatchString(a.Val)
					if !ok {
						t.Fatal("unsafe link", a.Val)
					}
				case "id":
					if !safeFragment.MatchString("#" + a.Val) {
						t.Fatal("unsafe id", a.Val)
					}
				case "class":
					if a.Val != "media-link" && a.Val != "attribution" && a.Val != "image-caption" && a.Val != "emoji" {
						t.Fatal("unexpected class", a.Val)
					}
				case "start", "colspan", "rowspan":
					if !smallNumber.MatchString(a.Val) {
						t.Fatal("unbounded number", a.Key, a.Val)
					}
				case "src":
					if n.Data != "img" {
						t.Fatal("src outside img", n.Data)
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			check(c)
		}
	}
	check(doc)
}

// presentPieces are article fragments modeled on saved publisher pages.
var presentPieces = []string{
	`<p>Plain paragraph with <b>bold</b> and <a href="/rel?utm_source=x">link</a>.</p>`,
	`<iframe src="https://www.youtube.com/embed/dQw4w9WgXcQ" title="Clip"></iframe>`,
	`<video poster="/p.jpg" title="V"><source src="/v.mp4">not supported</video>`,
	`<audio src="/a.mp3">Audio playback is not supported on your browser</audio>`,
	`<img src="/photo.jpg" alt="Photo" title="A caption">`,
	`<img src="data:," data-src="/lazy.jpg" alt="Lazy">`,
	`<img class="lazy"><noscript><img src="/ns.jpg" alt="NS"></noscript>`,
	`<p>Up <img class="emoji" alt="&#x1F4C8;" src="https://s.w.org/images/core/emoji/15/72x72/1f4c8.png"></p>`,
	`<figure><img src="/f.jpg" alt="F" title="T"><figcaption>Caption</figcaption></figure>`,
	`<ol start="4"><li>Four</li><li>March 3, 2026</li></ol>`,
	`<table><tr><th colspan="2">H</th></tr><tr><td rowspan="2">A</td><td>B</td></tr></table>`,
	`<blockquote><p>Quote</p><footer>- Someone</footer></blockquote>`,
	`<p>Note<sup><a href="#fn1" id="r1">1</a></sup></p><ol><li id="fn1">Footnote <a href="#r1">back</a></li></ol>`,
	`<p><a href="mailto:a@example.org">mail</a> <span data-cfemail="563f38303916332e373b263a337835393b">x</span></p>`,
	`<p><math alttext="x^2"><mi>x</mi></math> <mark>m</mark> <abbr title="T">t</abbr> <time datetime="2026-01-01">d</time></p>`,
	`<details><summary>S</summary><p>D</p></details>`,
	`<p><a href="#content">Skip to content</a></p>`,
	`<p>Ad <a rel="sponsored" href="https://ads.example.net/?utm_medium=paid">buy</a></p>`,
	`<ul><li></li><li><a href="/x"></a></li></ul><p></p>`,
	`<aside><h5>Key facts</h5><p>The bridge</p></aside>`,
	`<div><header>Head</header><main>Main</main></div>`,
	`<pre><code>  code
  more</code></pre>`,
}

func randomPresentArticle(r *rand.Rand) string {
	var b strings.Builder
	for range 1 + r.IntN(8) {
		piece := presentPieces[r.IntN(len(presentPieces))]
		if r.IntN(4) == 0 {
			piece = "<div>" + piece + "</div>"
		}
		b.WriteString(piece)
	}
	return b.String()
}

func TestSanitizerIsIdempotentProperty(t *testing.T) {
	t.Parallel()
	property := func(seed uint64) bool {
		raw := randomPresentArticle(rand.New(rand.NewPCG(seed, 11)))
		stored := articleHTML(raw, presentBase, keep)
		for _, imageURL := range []func(string) string{nil, keep} {
			once := articleHTML(raw, presentBase, imageURL)
			// Stored markup is sanitized again on every render.
			if twice := articleHTML(once, presentBase, imageURL); twice != once {
				t.Logf("raw %s\nonce %s\ntwice %s", raw, once, twice)
				return false
			}
			if rendered := articleHTML(stored, presentBase, imageURL); rendered != articleHTML(rendered, presentBase, imageURL) {
				t.Logf("stored %s\nrendered %s", stored, rendered)
				return false
			}
			assertSafeMarkup(t, once)
		}
		return true
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 400}); err != nil {
		t.Fatal(err)
	}
}

func TestTextSeparatesBlocksAndCells(t *testing.T) {
	t.Parallel()
	cases := []struct{ raw, reader, plain string }{
		{`<table><tr><td>Leeds</td><td>3</td></tr><tr><th>York</th><th>1</th></tr></table>`, "Leeds 3\n\nYork 1", "Leeds 3 York 1"},
		{`<aside><h5>Key facts</h5></aside><p>The bridge opens.</p>`, "Key facts\n\nThe bridge opens.", "Key facts The bridge opens."},
		{`<figure><figcaption>No Noise Reduction</figcaption></figure><figure><figcaption>Typical Noise Reduction</figcaption></figure>`, "No Noise Reduction\n\nTypical Noise Reduction", "No Noise Reduction Typical Noise Reduction"},
		{`<dl><dt>Price</dt><dd>$999</dd><dt>Ships</dt><dd>March</dd></dl>`, "Price\n\n$999\n\nShips\n\nMarch", "Price $999 Ships March"},
		{`<p>First para.</p><p>Second.</p>`, "First para.\n\nSecond.", "First para. Second."},
		{`<h6>Small</h6>heading<hr>rule<br>break`, "Small\n\nheading\n\nrule\nbreak", "Small heading rule break"},
		{`<ul><li>One</li><li>Two</li></ul>`, "- One\n- Two", "One Two"},
		{`<header>Top</header><main>Middle</main><footer>Bottom</footer><caption>Cap</caption>`, "Top\n\nMiddle\n\nBottom\n\nCap", "Top Middle Bottom Cap"},
		{`<p>   Padded   line   </p>`, "Padded line", "Padded line"},
		{`<noscript><img src="https://example.org/x.jpg"></noscript><title>Page</title><textarea>typed</textarea><svg><text>drawn</text></svg><math><mi>x</mi></math>Visible`, "Visible", "Visible"},
	}
	for _, tc := range cases {
		if got := readerText(tc.raw, 64000); got != tc.reader {
			t.Errorf("readerText(%q) = %q, want %q", tc.raw, got, tc.reader)
		}
		if got := plainText(tc.raw, 64000); got != tc.plain {
			t.Errorf("plainText(%q) = %q, want %q", tc.raw, got, tc.plain)
		}
	}
	// Lines are trimmed at both ends, outside preformatted text.
	for _, line := range strings.Split(readerText(`<div> <p> a</p> <td> b</td><li> c</li></div><p>d <br> e</p>`, 64000), "\n") {
		if line != strings.TrimSpace(line) {
			t.Errorf("untrimmed line %q", line)
		}
	}
	if got := readerText("<p>x</p><pre>  indented\n    more</pre>", 64000); !strings.Contains(got, "  indented\n    more") {
		t.Errorf("pre lost indentation: %q", got)
	}
}

var blockSeparators = []string{"p", "div", "td", "th", "dt", "dd", "h5", "h6", "li", "figure", "figcaption", "caption", "aside", "header", "footer", "main", "section", "blockquote", "h1", "tr"}

// TestTextNeverJoinsWordsAcrossBlocksProperty: every word placed in its own
// block survives as a whole word in both text modes.
func TestTextNeverJoinsWordsAcrossBlocksProperty(t *testing.T) {
	t.Parallel()
	property := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 5))
		var words []string
		var b strings.Builder
		for i := range 2 + r.IntN(10) {
			word := fmt.Sprintf("w%dx%d", i, r.IntN(1000))
			words = append(words, word)
			switch r.IntN(4) {
			case 0:
				b.WriteString(word + "<br>")
			case 1:
				b.WriteString(word + "<hr>")
			default:
				tag := blockSeparators[r.IntN(len(blockSeparators))]
				fmt.Fprintf(&b, "<%s>%s</%s>", tag, word, tag)
			}
		}
		for _, text := range []string{readerText(b.String(), 64000), plainText(b.String(), 64000)} {
			fields := map[string]bool{}
			for _, f := range strings.Fields(strings.ReplaceAll(text, "- ", " ")) {
				fields[f] = true
			}
			for _, word := range words {
				if !fields[word] {
					t.Logf("%q lost %q in %q", b.String(), word, text)
					return false
				}
			}
		}
		return true
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
}

func TestCardExcerpt(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("Councillors approved the riverside bridge plan after a long debate ", 8)
	got := cardExcerpt(long)
	if !strings.HasSuffix(got, "…") || utf8.RuneCountInString(got) > 241 {
		t.Fatalf("excerpt %q", got)
	}
	cut := strings.TrimSuffix(got, "…")
	if !strings.HasPrefix(long, cut) || long[len(cut)] != ' ' {
		t.Fatalf("excerpt cut mid-word: %q", got)
	}
	cases := map[string]string{
		"- First point\n- Second point":                      "First point Second point",
		"Photo: Jane Doe/Reuters\n\nThe council met today.":  "The council met today.",
		"Image: Getty\nCredit: AP\nThe council met.":         "The council met.",
		"(AP Photo/Evan Vucci)\nThe president spoke.":        "The president spoke.",
		"(AP Photo/Evan Vucci) The president spoke.":         "The president spoke.",
		"The photo: a story about images.\nPhoto: not lead.": "The photo: a story about images. Photo: not lead.",
		"Short story.": "Short story.",
		"":             "",
	}
	for in, want := range cases {
		if got := cardExcerpt(in); got != want {
			t.Errorf("cardExcerpt(%q) = %q, want %q", in, got, want)
		}
	}
	// One unbroken word longer than the limit is still cut to size.
	if got := cardExcerpt(strings.Repeat("x", 500)); utf8.RuneCountInString(got) != 241 {
		t.Fatalf("unbroken excerpt %d runes", utf8.RuneCountInString(got))
	}
}

func TestOversizedStoryExplainsItsPlainText(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("A long paragraph of the story. ", 100)
	got := string(renderArticle(Entry{URL: "https://news.example.net/big?utm_source=x", Body: long}, false))
	mustContain(t, got, `<p class="story-notice" role="note">This story was too long to show formatted, so here is its plain text.`, `<a href="https://news.example.net/big" target="_blank" rel="noopener noreferrer">Read it on news.example.net`, `<p class="plain-article">A long paragraph`)
	mustLack(t, got, "cut short")
	mustContain(t, string(renderArticle(Entry{URL: "https://news.example.net/big", Body: strings.Repeat("x", maxStoryText)}, false)), "plain text, cut short.")
	if short := string(renderArticle(Entry{URL: "https://news.example.net/big", Body: "A short summary."}, false)); strings.Contains(short, "story-notice") {
		t.Fatal("short plain story got the notice", short)
	}
	mustLack(t, string(renderArticle(Entry{URL: "javascript:alert(1)", Body: long}, false)), "javascript:", "<a ")
}

func TestStoryHeroInBody(t *testing.T) {
	t.Parallel()
	body := `<p><img src="https://cdn.example.org/wp-content/uploads/bridge-1024x768.jpg?resize=1024" alt="Bridge"></p>`
	cases := []struct {
		image string
		want  bool
	}{
		{"https://cdn.example.org/wp-content/uploads/bridge-1024x768.jpg?resize=1024", true},
		{"https://cdn.example.org/wp-content/uploads/bridge.jpg", true},
		{"https://www.cdn.example.org/wp-content/uploads/bridge-scaled.jpg", true},
		{"https://cdn.example.org/wp-content/uploads/other.jpg", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := storyHeroInBody(Entry{URL: presentBase, ImageURL: tc.image, BodyHTML: body}); got != tc.want {
			t.Errorf("%q: %v", tc.image, got)
		}
	}
	if storyHeroInBody(Entry{URL: presentBase, ImageURL: "https://cdn.example.org/a.jpg"}) {
		t.Fatal("empty body holds the hero")
	}
}

const presentFeed = `<?xml version="1.0"?><rss version="2.0"><channel><title>Present</title>
<item><title>Bridge opens</title><link>https://example.org/present/bridge</link><guid>bridge</guid><pubDate>Thu, 05 Nov 2026 13:00:00 +0000</pubDate><description><![CDATA[` +
	`<p><img src="https://example.org/img/bridge-1024x768.jpg" alt="The new bridge at dusk" title="Lit for the first time"></p>` +
	`<p>Photo: City Council</p>` +
	`<p>The bridge opened<sup><a href="#fn1" id="ref1">1</a></sup> with <img class="wp-smiley emoji" alt="&#x1F389;" src="https://s.w.org/images/core/emoji/15.0.3/72x72/1f389.png"> fanfare.</p>` +
	`<iframe src="https://www.youtube.com/embed/dQw4w9WgXcQ" title="Opening ceremony"></iframe>` +
	`<audio src="https://example.org/audio/speech.mp3">Audio playback is not supported on your browser</audio>` +
	`<table><tr><td>Leeds</td><td>3</td></tr></table>` +
	`<ol><li id="fn1">Officially, at noon. <a href="#ref1">Back</a></li></ol>` +
	`<p>` + presentFiller + `</p>]]></description></item></channel></rss>`

const presentFiller = "Residents gathered along both banks to watch the ribbon cutting, and many stayed for the evening lights that now trace the arches of the span across the river. Traders said the crossing would bring new customers to the old market streets on the far side."

func presentStory(t *testing.T) (*harness, int64) {
	t.Helper()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "present", false)
	parsed, err := ParseFeed([]byte(presentFeed), f.URL, fixtureTime)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.ApplyFetch(context.Background(), f, FetchResult{Feed: parsed, ETag: "present"}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := h.store.DB.QueryRow("SELECT id FROM entries WHERE title='Bridge opens'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return h, id
}

func TestStoryPagePresentsRichStories(t *testing.T) {
	t.Parallel()
	h, id := presentStory(t)
	page := h.request(2, "GET", fmt.Sprintf("/story/%d", id), nil)
	if page.Code != 200 {
		t.Fatal(page.Code)
	}
	body := page.Body.String()
	mustContain(t, body,
		`class="media-link">Image: The new bridge at dusk</a>`,
		`<small class="image-caption">Lit for the first time</small>`,
		`with `+party+` fanfare.`,
		`<a href="https://www.youtube.com/watch?v=dQw4w9WgXcQ" rel="noopener noreferrer" referrerpolicy="no-referrer" class="media-link">Video on youtube.com: Opening ceremony</a>`,
		`class="media-link">Audio on example.org</a>`,
		`<td>Leeds</td><td>3</td>`,
		`<a href="#fn-fn1" id="fn-ref1">1</a>`, `<li id="fn-fn1">Officially, at noon. <a href="#fn-ref1">Back</a></li>`)
	mustLack(t, body, "not supported", "<iframe", "<audio", "story-hero")

	if err := h.store.SetImagesEnabled(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	body = h.request(2, "GET", fmt.Sprintf("/story/%d", id), nil).Body.String()
	// The lead image is the first inline image, so no separate hero repeats it.
	mustLack(t, body, "story-hero", "Image: The new bridge")
	mustContain(t, body, fmt.Sprintf(`<img src="/story/%d/image/%s" alt="The new bridge at dusk"`, id, imageKey("https://example.org/img/bridge-1024x768.jpg")), `alt="`+party+`" class="emoji"`, `<small class="image-caption">Lit for the first time</small>`)

	// A hero different from every inline image still shows.
	if _, err := h.store.DB.Exec("UPDATE entries SET image_url='https://example.org/img/lead.jpg' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	mustContain(t, h.request(2, "GET", fmt.Sprintf("/story/%d", id), nil).Body.String(), `<figure class="story-hero"`)
}

func TestStoryPageNoticesOversizedStories(t *testing.T) {
	t.Parallel()
	h, id := presentStory(t)
	long := strings.Repeat("Paragraph of a very long story. ", 200)
	if _, err := h.store.DB.Exec("UPDATE entries SET body_html='', body=? WHERE id=?", long, id); err != nil {
		t.Fatal(err)
	}
	body := h.request(2, "GET", fmt.Sprintf("/story/%d", id), nil).Body.String()
	mustContain(t, body, "This story was too long to show formatted", `href="https://example.org/present/bridge" target="_blank" rel="noopener noreferrer">Read it on example.org`)
}

func TestShelfExcerptsReadCleanly(t *testing.T) {
	t.Parallel()
	h, _ := presentStory(t)
	w := h.request(2, "GET", "/?view=all", nil)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	body := w.Body.String()
	start := strings.Index(body, "Bridge opens")
	if start < 0 {
		t.Fatal("story missing from shelf")
	}
	card := body[start:]
	open := strings.Index(card, `<p class="excerpt">`)
	end := strings.Index(card[open:], "</p>")
	excerpt := card[open+len(`<p class="excerpt">`) : open+end]
	if strings.HasPrefix(excerpt, "Photo") || strings.Contains(excerpt, "&lt;img") || strings.Contains(excerpt, "- ") || strings.Contains(excerpt, "Leeds3") || strings.Contains(excerpt, "not supported") {
		t.Fatalf("excerpt %q", excerpt)
	}
	if !strings.HasPrefix(excerpt, "The bridge opened") || !strings.HasSuffix(excerpt, "…") || utf8.RuneCountInString(excerpt) > 241 {
		t.Fatalf("excerpt %q", excerpt)
	}
}

// TestReaderStylesKeepStructureReadable: tables scroll instead of breaking
// words, emoji stay at text size, and highlights carry a cue besides color.
func TestReaderStylesKeepStructureReadable(t *testing.T) {
	t.Parallel()
	rules, err := parseStylesheet(appStylesheet(t))
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{}
	for _, rule := range rules {
		if rule.block == "" {
			bodies[rule.selector] = rule.body
		}
	}
	for selector, wants := range map[string][]string{
		".reader-body th, .reader-body td": {"overflow-wrap: normal;"},
		".reader-body img.emoji":           {"display: inline;", "height: 1.1em;"},
		"mark.highlight":                   {"border-block-end: 2px solid currentColor;"},
		".reader-body mark":                {"text-decoration: underline dotted;"},
		".reader-body a.media-link":        {"display: block;", "text-decoration: underline;", "border: 1px dashed var(--line);"},
		".reader-body .story-notice":       {"border: 1px solid var(--line);"},
	} {
		body, ok := bodies[selector]
		if !ok {
			t.Errorf("stylesheet lacks %s", selector)
			continue
		}
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q: %s", selector, want, body)
			}
		}
	}
}
