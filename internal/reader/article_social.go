// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// Publishers put rows of share buttons and "follow us" badges inside the
// story's own markup. Their stylesheet makes the pictures small; without it
// each one takes a line of its own, as large as its file. The buttons are
// not story, so they go. Links to social sites in a sentence, and pictures
// of posts, are story and stay.

// smallImage is the largest size, in pixels, a publisher gives an icon.
const smallImage = 96

// shareAddresses are where share buttons lead: host, then the start of the
// path. Both match whole names, so a post or profile never matches.
var shareAddresses = map[string][]string{
	"facebook.com": {"/sharer", "/sharer.php", "/share.php", "/dialog/share", "/dialog/feed"}, "twitter.com": {"/intent", "/share", "/home"}, "x.com": {"/intent", "/share"},
	"linkedin.com": {"/sharearticle", "/sharing", "/cws/share"}, "reddit.com": {"/submit"}, "pinterest.com": {"/pin/create"},
	"bsky.app": {"/intent"}, "threads.net": {"/intent"}, "threads.com": {"/intent"}, "t.me": {"/share"}, "telegram.me": {"/share"},
	"lineit.line.me": {"/share"}, "social-plugins.line.me": {"/lineit"}, "line.me": {"/r/msg"}, "b.hatena.ne.jp": {"/add", "/entry"},
	"tumblr.com": {"/share", "/widgets/share"}, "getpocket.com": {"/save", "/edit"}, "news.ycombinator.com": {"/submitlink"},
	"share.flipboard.com": {"/bookmarklet"}, "addtoany.com": {"/share", "/add_to"}, "service.weibo.com": {"/share"}, "vk.com": {"/share.php"},
	"mix.com": {"/add"}, "xing.com": {"/spi"}, "api.whatsapp.com": {"/send"},
}

// socialHosts are the sites "follow us" badges lead to.
var socialHosts = map[string]bool{
	"facebook.com": true, "twitter.com": true, "x.com": true, "linkedin.com": true, "instagram.com": true, "bsky.app": true, "threads.net": true,
	"threads.com": true, "pinterest.com": true, "youtube.com": true, "tiktok.com": true, "whatsapp.com": true, "wa.me": true, "t.me": true,
	"reddit.com": true, "tumblr.com": true, "flipboard.com": true, "line.me": true, "mastodon.social": true, "github.com": true,
}

// socialHost is an address's host without a www, mobile or country prefix.
func socialHost(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	for _, prefix := range []string{"www.", "m.", "mobile."} {
		host = strings.TrimPrefix(host, prefix)
	}
	return host
}

// isShareLink reports whether an address opens a site's "post this" form,
// or an email with no one to send it to.
func isShareLink(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	if u.Scheme == "mailto" {
		return u.Opaque == "" && u.RawQuery != ""
	}
	host, where := socialHost(u), strings.TrimSuffix(strings.ToLower(u.Path), "/")
	query := u.Query()
	switch host {
	case "wa.me":
		return strings.Trim(where, "/") == "" && query.Has("text")
	case "api.whatsapp.com":
		return where == "/send" && query.Has("text") && !query.Has("phone")
	case "twitter.com":
		if where == "/home" {
			return query.Has("status")
		}
	}
	for _, start := range shareAddresses[host] {
		if where == start || strings.HasPrefix(where, start+"/") {
			return true
		}
	}
	return false
}

// badgeWords are what the names of social icons are made of.
var badgeWords = regexp.MustCompile(`^(?:icons?|iconmonstr|ico|btn|buttons?|badge|logo|raw|social|share|sharing|follow|us|on|our|me|fb|facebook|face|twitter|tw|x|linkedin|in|instagram|insta|ig|bluesky|bsky|threads|pinterest|pin|pinit|whatsapp|wa|telegram|tg|youtube|yt|tiktok|reddit|tumblr|flipboard|mastodon|line|github|rss|email|mail|black|white|gray|grey|red|blue|color|colour|round|circle|square|small|dark|light|fg|en|rect|svg|png|[0-9]+(?:x[0-9]+|px)?)$`)

// badgeName reports whether every word of a name is one an icon would use.
func badgeName(name string) bool {
	words := nameWords(name)
	for _, word := range words {
		if !badgeWords.MatchString(word) {
			return false
		}
	}
	return len(words) > 0
}

// styleWidth finds a pixel size in a style attribute.
var styleWidth = regexp.MustCompile(`(?i)(?:^|;)\s*(width|height)\s*:\s*([0-9]{1,4})(?:\.[0-9]+)?px`)

// statedSize is the size a publisher gives an image, in pixels; 0 where it
// gives none.
func statedSize(attrs map[string]string) (width, height int) {
	width, _ = dimension(attrs["width"])
	height, _ = dimension(attrs["height"])
	for _, m := range styleWidth.FindAllStringSubmatch(attrs["style"], 2) {
		n, _ := strconv.Atoi(m[2])
		if strings.EqualFold(m[1], "width") {
			width = n
		} else {
			height = n
		}
	}
	return max(width, 0), max(height, 0)
}

// isSmall reports whether an image is stated to be icon sized.
func isSmall(attrs map[string]string) bool {
	width, height := statedSize(attrs)
	return max(width, height) > 0 && max(width, height) <= smallImage
}

// isSocialButton reports whether a link is a share button or a social badge:
// a picture that goes to a share form, or an icon that goes to a social site.
func (s *sanitizer) isSocialButton(n *html.Node, href string) bool {
	if squash(nodeText(n)) != "" {
		return false
	}
	var pictures []map[string]string
	eachElement(n, func(c *html.Node) {
		if c.Data == "img" {
			pictures = append(pictures, attrMap(c))
		}
	})
	if isShareLink(href) {
		// Some sites wrap the story's own pictures in a share link.
		for _, attrs := range pictures {
			if width, height := statedSize(attrs); min(width, height) > smallImage {
				return false
			}
		}
		return true
	}
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil || !socialHosts[socialHost(u)] || len(pictures) != 1 {
		return false
	}
	attrs := pictures[0]
	if width, height := statedSize(attrs); max(width, height) > smallImage {
		return false
	}
	if isSmall(attrs) {
		return true
	}
	return s.isBadge(attrs)
}

// isBadge reports whether an image's file name and description name only
// a social icon.
func (s *sanitizer) isBadge(attrs map[string]string) bool {
	file, err := url.Parse(s.imageAddress(attrs))
	if err != nil {
		return false
	}
	name := path.Base(file.Path)
	return badgeName(strings.TrimSuffix(name, path.Ext(name))) && (squash(attrs["alt"]) == "" || badgeName(attrs["alt"]))
}

// isLinkedBadge reports whether an image is the icon beside the words of a
// link to a social site. The words say enough without it.
func (s *sanitizer) isLinkedBadge(n *html.Node, attrs map[string]string) bool {
	for a := n.Parent; a != nil; a = a.Parent {
		if a.Type == html.ElementNode && a.Data == "a" {
			u, err := url.Parse(strings.TrimSpace(nodeAttr(a, "href")))
			if err != nil || !socialHosts[socialHost(u)] && !isShareLink(u.String()) || squash(nodeText(a)) == "" {
				return false
			}
			return s.isBadge(attrs)
		}
	}
	return false
}

// shareLabel matches the heading above a row of share buttons.
var shareLabel = regexp.MustCompile(`(?i)^(?:share|follow us|share (?:this|it|on|via|with)(?: (?:this|post|article|story|page|on|via|social media))*)\s*:?$`)
