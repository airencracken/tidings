// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"strings"
	"testing"
	"testing/quick"
)

func shownImage(address string) string { return "/image/" + imageKey(address) }

func socialHTML(raw string) string {
	return articleHTML(raw, "https://news.example.com/story", shownImage)
}

// Shapes found in real stories on 2026-12-21: Hackaday, Taipei Times, Kyoto
// Shimbun, Spoon & Tamago, Hanselman and the Laotian Times.
func TestShareButtonsAndBadgesLeaveNothing(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"icon list": `<ul><li><a href="https://www.facebook.com/sharer/sharer.php?u=x"><img src="/i/share_face.png"></a></li>
<li><a href="https://twitter.com/intent/tweet?text=x"><img src="/i/bird.png"></a></li><li><a href="https://www.linkedin.com/shareArticle?url=x"><img src="/i/in.png"></a></li></ul>`,
		"line":       `<li><a href="https://lineit.line.me/share/ui?url=x"><img src="/i/line.png"></a></li>`,
		"kyoto":      `<p><a href="http://www.facebook.com/share.php?u=x"> <img src="/i/fb-btn.png" alt="Facebook"> </a></p>`,
		"pin button": `<p><a href="https://www.pinterest.com/pin/create/button/?url=x"><img src="https://assets.example.com/pinit_fg_en_rect_gray_20.png"></a></p>`,
		"text row":   `<h3>Share this:</h3><p>Share: <a href="https://bsky.app/intent/compose?text=x">Bluesky</a> | <a href="mailto:?subject=x">Email</a> | <a href="https://wa.me/?text=x">WhatsApp</a></p>`,
		"badges":     `<p><a href="https://facebook.com/someone"><img src="/i/icon-fb.png" alt="facebook"></a><a href="https://bsky.app/profile/someone.example"><img src="/i/icon-bluesky.png" alt="bluesky"></a></p>`,
		"numbered":   `<p><a href="https://www.linkedin.com/company/someone/"><img src="/i/iconmonstr-linkedin-1-2-18.png"></a></p>`,
		"small":      `<p><a href="https://x.com/someone"><img src="/i/a8f3.png" width="24" height="24"></a></p>`,
		"styled":     `<p><a href="https://x.com/someone"><img src="/i/a8f3.png" style="border:0; width: 32px"></a></p>`,
	} {
		if got := strings.TrimSpace(socialHTML(raw)); got != "" {
			t.Errorf("%s left %s", name, got)
		}
	}
}

func TestSocialLinksInTheStoryStay(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ raw, want string }{
		"sentence":        {`<p>You can follow our work on <a href="https://x.com/someone">X</a> and <a href="https://www.facebook.com/someone">Facebook</a>.</p>`, "https://www.facebook.com/someone"},
		"share sentence":  {`<p>If this helped you, please <a href="https://twitter.com/intent/tweet?text=x">tell a friend about it</a> before the vote on Thursday morning.</p>`, "tell a friend"},
		"post screenshot": {`<figure><a href="https://www.instagram.com/reel/abc/"><img src="/i/image-15-1.png" alt=""></a></figure>`, "/image/"},
		"named picture":   {`<p><a href="https://www.facebook.com/someone"><img src="/i/facebook.png" alt="A crowd outside the Facebook office"></a></p>`, "A crowd outside"},
		"wide badge":      {`<p><a href="https://www.facebook.com/someone"><img src="/i/facebook.png" width="640" height="400"></a></p>`, "/image/"},
		"pinned picture":  {`<p><a href="https://www.pinterest.com/pin/create/button/?url=x"><img src="/i/cake.jpg" width="800" height="600"></a></p>`, "/image/"},
		"logo as subject": {`<p><img src="/i/twitter-logo.png" alt="Twitter logo"></p>`, "Twitter logo"},
		"shared post":     {`<p>His wife <a href="https://www.facebook.com/share/p/1HeygjoPV3/">wrote on Facebook</a> on Monday.</p>`, "wrote on Facebook"},
		"addressed email": {`<p><a href="mailto:tips@example.com?subject=x">Send a tip</a></p>`, "tips@example.com"},
		"share heading":   {`<h2>Share</h2><p>Each partner held a third.</p>`, "<h2>Share</h2>"},
	} {
		if got := socialHTML(c.raw); !strings.Contains(got, c.want) {
			t.Errorf("%s lost %q: %s", name, c.want, got)
		}
	}
}

func TestAnIconBesideALinksWordsGoes(t *testing.T) {
	t.Parallel()
	got := socialHTML(`<p>Find us at <a href="https://www.linkedin.com/company/someone/"><img src="/i/iconmonstr-linkedin-1-2-18.png">linkedin.com/company/someone</a></p>`)
	if strings.Contains(got, "<img") || !strings.Contains(got, "linkedin.com/company/someone</a>") {
		t.Error("the words should stay and the icon go:", got)
	}
	got = socialHTML(`<p><a href="https://www.linkedin.com/company/someone/"><img src="/i/team-photo.jpg">Our team</a></p>`)
	if !strings.Contains(got, "<img") {
		t.Error("a photo beside a link's words went:", got)
	}
}

func TestIconsKeepTheirSize(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		`<img src="/i/coffee.png" width="20" height="20">`:   `width="20"`,
		`<img src="/i/coffee.png" height="32">`:              `width="32"`,
		`<img src="/i/coffee.png" style="width:96px">`:       `width="96"`,
		`<img src="/i/photo.jpg" width="97" height="50">`:    "",
		`<img src="/i/photo.jpg" width="1200" height="800">`: "",
		`<img src="/i/photo.jpg" width="50%">`:               "",
		`<img src="/i/photo.jpg">`:                           "",
	} {
		got := socialHTML("<p>Buy " + raw + "</p>")
		if want == "" && strings.Contains(got, "width=") || !strings.Contains(got, want) || !strings.Contains(got, "/image/") {
			t.Errorf("%s became %s", raw, got)
		}
		if again := articleHTML(strings.ReplaceAll(got, "/image/", "https://news.example.com/again/"), "https://news.example.com/story", shownImage); want != "" && !strings.Contains(again, want) {
			t.Errorf("%s lost its size when read again: %s", raw, again)
		}
	}
}

func TestShareLinkAddresses(t *testing.T) {
	t.Parallel()
	for address, want := range map[string]bool{
		"https://www.facebook.com/sharer.php?u=x": true, "https://m.facebook.com/sharer/sharer.php?u=x": true, "https://X.com/intent/post?text=x": true,
		"https://twitter.com/home?status=x": true, "https://api.whatsapp.com/send?text=x": true, "https://t.me/share/url?url=x": true, "mailto:?body=x": true,
		"https://twitter.com/home": false, "https://twitter.com/shared": false, "https://twitter.com/intentional": false, "https://api.whatsapp.com/send?phone=1&text=x": false,
		"https://wa.me/15551234?text=x": false, "https://notfacebook.com/sharer.php": false, "https://facebook.com.evil.example/sharer.php": false, "mailto:": false, "": false, "://": false,
	} {
		if got := isShareLink(address); got != want {
			t.Errorf("%q: %v", address, got)
		}
	}
	_ = quick.Check(func(s string) bool { isShareLink(s); return true }, nil) // never panics
}

// Whatever surrounds them, share buttons never take the story's words.
func TestShareButtonsNeverTakeProse(t *testing.T) {
	t.Parallel()
	keeps := func(n uint8) bool {
		prose := strings.Repeat("the council met again ", int(n%20)+2)
		got := socialHTML(`<div><p>` + prose + `</p><p><a href="https://x.com/intent/post?text=x"><img src="/i/x.png"></a></p></div>`)
		return strings.Contains(got, prose) && !strings.Contains(got, "<img")
	}
	if err := quick.Check(keeps, nil); err != nil {
		t.Error(err)
	}
}

// The story page keeps everyday actions in view and the rest under More.
func TestStoryActionsKeepTheRareOnesUnderMore(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	path := fmt.Sprintf("/story/%d", f.story)
	parts := func() (row, more string) {
		body := f.h.request(2, "GET", path, nil).Body.String()
		_, row, _ = strings.Cut(body, `<div class="story-actions">`)
		row, more, _ = strings.Cut(row, `<details class="story-more">`)
		more, _, _ = strings.Cut(more, "</details>")
		return row, more
	}
	row, more := parts()
	if !strings.Contains(row, "Get full story") || !strings.Contains(row, "Save for later") || !strings.Contains(more, "Follow updates") || strings.Contains(more, "full story") {
		t.Errorf("before the full story: row %q, more %q", row, more)
	}
	f.cacheArticle(t)
	row, more = parts()
	if strings.Contains(row, "full story") || !strings.Contains(more, "Fetch full story again") || !strings.Contains(more, path+"/fetch") {
		t.Errorf("with the full story: row %q, more %q", row, more)
	}
}
