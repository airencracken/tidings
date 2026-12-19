package reader

import (
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// minStoryImage is the smallest width or height, in pixels, a publisher
// may declare for an image Tidings shows as a story's picture. Smaller ones
// are icons, emoji, smileys and tracking pixels.
const minStoryImage = 48

// entryImage picks a story's picture: media thumbnails and images, image
// enclosures, the first real image in the body and then in the
// description, and last the episode artwork of itunes:image.
func entryImage(entry xmlEntry, body, base string) string {
	candidates := []string{}
	for _, image := range append(entry.Thumbnails, entry.MediaGroup.Thumbnails...) {
		big := largeBloggerImage(image.URL)
		if big == image.URL && tinyImage(image.Width, image.Height) {
			continue
		}
		candidates = append(candidates, big)
	}
	for _, image := range append(append(entry.Enclosures, entry.Contents...), entry.MediaGroup.Contents...) {
		if mediaImage(image) && !tinyImage(image.Width, image.Height) {
			candidates = append(candidates, largeBloggerImage(image.URL))
		}
	}
	for _, link := range entry.Links {
		if strings.EqualFold(strings.TrimSpace(link.Rel), "enclosure") && strings.HasPrefix(strings.ToLower(link.Type), "image/") {
			candidates = append(candidates, link.Href)
		}
	}
	candidates = append(candidates, bodyImages(body)...)
	for _, description := range entry.Descriptions {
		if coreElement(description.XMLName) && description.Text != body {
			candidates = append(candidates, bodyImages(description.Text)...)
		}
	}
	for _, image := range entry.Images {
		if image.XMLName.Space == itunesNS {
			candidates = append(candidates, image.Href)
		}
	}
	b, err := url.Parse(base)
	if err != nil {
		return ""
	}
	for _, raw := range candidates {
		if raw = strings.TrimSpace(raw); raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if address, err := WebURL(b.ResolveReference(u).String()); err == nil {
			return address
		}
	}
	return ""
}

// imageExtensions are the file types a media:content without a type or
// medium is taken to be an image for.
var imageExtensions = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".avif": true}

// mediaImage reports whether a media:content or enclosure is an image: its
// type or medium says so, or it says nothing and its address names an
// image file.
func mediaImage(m xmlText) bool {
	kind := strings.ToLower(strings.TrimSpace(m.Type))
	medium := strings.ToLower(strings.TrimSpace(m.Medium))
	if strings.HasPrefix(kind, "image/") || medium == "image" {
		return true
	}
	if kind != "" || medium != "" || m.URL == "" {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(m.URL))
	return err == nil && imageExtensions[strings.ToLower(path.Ext(u.Path))]
}

// tinyImage reports whether a declared width or height is below
// minStoryImage. Sizes that are missing or not plain numbers do not count.
func tinyImage(width, height string) bool {
	for _, size := range []string{width, height} {
		size = strings.TrimSuffix(strings.TrimSpace(size), "px")
		if n, err := strconv.Atoi(size); err == nil && n >= 0 && n < minStoryImage {
			return true
		}
	}
	return false
}

// bodyImages lists the sources of the images in an HTML body that could be
// a story's picture: not tracking pixels, emoji, smileys or other icons.
func bodyImages(body string) []string {
	var out []string
	z := html.NewTokenizer(strings.NewReader(body))
	for z.Next() != html.ErrorToken {
		t := z.Token()
		if t.Type != html.StartTagToken && t.Type != html.SelfClosingTagToken || t.Data != "img" {
			continue
		}
		src, width, height, skip := "", "", "", false
		for _, attr := range t.Attr {
			switch attr.Key {
			case "src":
				src = attr.Val
			case "width":
				width = attr.Val
			case "height":
				height = attr.Val
			case "class":
				class := strings.ToLower(attr.Val)
				skip = skip || strings.Contains(class, "wp-smiley") || strings.Contains(class, "emoji")
			}
		}
		if skip || tinyImage(width, height) || strings.Contains(src, "s.w.org/images/core/emoji") {
			continue
		}
		out = append(out, largeBloggerImage(src))
		if len(out) > 32 {
			break
		}
	}
	return out
}

// bloggerSize matches the size Blogger writes in its image addresses,
// either as a path segment such as /s72-c/ or a suffix such as =s72-c.
var bloggerSize = regexp.MustCompile(`^s\d{1,4}(?:-[a-z]{1,2})*$`)
var bloggerSuffix = regexp.MustCompile(`=s\d{1,4}(?:-[a-z]{1,2})*$`)

// largeBloggerImage asks Blogger for a large copy of an image, since its
// feeds name 72-pixel cropped thumbnails. Other addresses are unchanged.
func largeBloggerImage(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	host := strings.ToLower(u.Hostname())
	if host != "blogger.googleusercontent.com" && !strings.HasSuffix(host, ".bp.blogspot.com") {
		return raw
	}
	segments := strings.Split(u.EscapedPath(), "/")
	changed := false
	for i, segment := range segments {
		if i < len(segments)-1 && bloggerSize.MatchString(segment) && segment != "s1600" {
			segments[i] = "s1600"
			changed = true
		}
	}
	last := segments[len(segments)-1]
	if loc := bloggerSuffix.FindStringIndex(last); loc != nil && last[loc[0]:] != "=s1600" {
		segments[len(segments)-1] = last[:loc[0]] + "=s1600"
		changed = true
	}
	if !changed {
		return raw
	}
	escaped := strings.Join(segments, "/")
	unescaped, err := url.PathUnescape(escaped)
	if err != nil {
		return raw
	}
	u.Path, u.RawPath = unescaped, escaped
	return u.String()
}
