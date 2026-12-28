package reader

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// feedOrPage asks for a web page or a feed.
const feedOrPage = "text/html, application/rss+xml, application/atom+xml, application/feed+json"

type DiscoveredFeed struct{ URL, Title string }

// Discover uses the fetcher's public-address-only transport, including redirects.
// It never follows discovered links automatically.
func (f *Fetcher) Discover(ctx context.Context, raw string) ([]DiscoveredFeed, error) {
	feeds, _, err := f.discoverPage(ctx, raw)
	return feeds, err
}

// When a search result already is a feed, reuse that response for the
// preview. Return no article bodies from the public discovery API.
func (f *Fetcher) discoverPage(ctx context.Context, raw string) ([]DiscoveredFeed, *ParsedFeed, error) {
	b, base, err := f.readPage(ctx, raw, feedOrPage)
	if err != nil {
		return nil, nil, err
	}
	if parsed, err := ParseFeed(b, base.String(), time.Now()); err == nil {
		return []DiscoveredFeed{{URL: base.String(), Title: parsed.Title}}, &parsed, nil
	}
	feeds, err := discoverLinks(string(b), base)
	return feeds, nil, err
}

// readPage fetches one public page a member asked about, and returns it with
// the address it came from after any redirects.
func (f *Fetcher) readPage(ctx context.Context, raw, accept string) ([]byte, *url.URL, error) {
	address, err := WebURL(raw)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "Tidings/0.1 (+https://github.com/airencracken/tidings)")
	req.Header.Set("Accept", accept)
	res, err := f.Client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, nil, errors.New("website did not return a successful response")
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, MaxFeedBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(b) > MaxFeedBytes {
		return nil, nil, errors.New("website is too large")
	}
	return b, res.Request.URL, nil
}
func discoverLinks(body string, base *url.URL) ([]DiscoveredFeed, error) {
	z := html.NewTokenizer(strings.NewReader(body))
	out := []DiscoveredFeed{}
	var fallback []DiscoveredFeed
	origin := base.Host
	hasBase := false
	seen := map[string]bool{}
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			if z.Err() != io.EOF {
				return nil, z.Err()
			}
			break
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		t := z.Token()
		if t.Data != "link" && t.Data != "a" && t.Data != "base" {
			continue
		}
		var href, rel, media, title string
		for _, a := range t.Attr {
			switch a.Key {
			case "href":
				href = strings.TrimSpace(a.Val)
			case "rel":
				rel = a.Val
			case "type":
				media = a.Val
			case "title":
				title = a.Val
			}
		}
		if href == "" || strings.HasPrefix(href, "#") {
			continue
		}
		if t.Data == "base" && !hasBase {
			hasBase = true
			if ref, err := url.Parse(href); err == nil {
				if resolved, err := WebURL(base.ResolveReference(ref).String()); err == nil {
					base, _ = url.Parse(resolved)
				}
			}
			continue
		}
		// Some blogs advertise feeds only in a footer. Rank explicit metadata
		// first and only infer conventional feed paths on the same host.
		if t.Data == "a" {
			if len(fallback) < 20 {
				if address := footerFeed(base, origin, href); address != "" {
					fallback = append(fallback, DiscoveredFeed{URL: address, Title: address})
				}
			}
			continue
		}
		if t.Data != "link" {
			continue
		}
		alternate := false
		for _, rel := range strings.Fields(strings.ToLower(rel)) {
			if rel == "alternate" {
				alternate = true
			}
		}
		mime := strings.ToLower(strings.TrimSpace(strings.Split(media, ";")[0]))
		if !alternate || (mime != "application/rss+xml" && mime != "application/atom+xml" && mime != "application/feed+json") {
			continue
		}
		u, err := url.Parse(href)
		if err != nil {
			continue
		}
		address, err := WebURL(base.ResolveReference(u).String())
		if err != nil || seen[address] {
			continue
		}
		seen[address] = true
		title = plainText(title, 200)
		if title == "" {
			title = address
		}
		out = append(out, DiscoveredFeed{URL: address, Title: title})
		if len(out) == 20 {
			break
		}
	}
	for _, item := range fallback {
		if len(out) >= 20 {
			break
		}
		if !seen[item.URL] {
			out = append(out, item)
			seen[item.URL] = true
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no RSS or Atom links found; try the site's direct feed address")
	}
	return out, nil
}
func footerFeed(base *url.URL, origin, href string) string {
	ref, err := url.Parse(href)
	if err != nil || ref.RawQuery != "" || ref.Fragment != "" {
		return ""
	}
	name := strings.ToLower(strings.TrimRight(ref.Path, "/"))
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	switch name {
	case "rss", "rss.xml", "feed", "feed.xml", "atom.xml", "index.rss", "index.atom", "index.xml":
	default:
		return ""
	}
	target := base.ResolveReference(ref)
	if !strings.EqualFold(target.Host, origin) {
		return ""
	}
	address, err := WebURL(target.String())
	if err != nil || commentFeedAddress(address) {
		return ""
	}
	return address
}

// findFeed turns what a member typed under Add a source into a feed address.
// A site with one feed gives that feed. With several it shows them and returns
// "". An address that does not answer is kept as typed, so a feed whose site is
// down can still be added.
func (a *App) findFeed(w http.ResponseWriter, r *http.Request, typed, tags string, group bool) (string, error) {
	address, err := WebURL(typed)
	if err != nil {
		return "", err
	}
	body, base, err := a.Fetcher.readPage(r.Context(), address, feedOrPage)
	if err != nil {
		return typed, nil
	}
	if _, err := ParseFeed(body, base.String(), time.Now()); err == nil {
		return typed, nil
	}
	feeds, err := discoverLinks(string(body), base)
	if err != nil {
		return "", errors.New("that page is not a feed and does not link to one; try the site's home page, or the address of its feed")
	}
	if len(feeds) == 1 {
		return feeds[0].URL, nil
	}
	a.render(w, r, page{Title: "Choose a feed", Kind: "discovery", Discovered: feeds, DiscoveredTags: tags, GroupScope: group}, 200)
	return "", nil
}

func (a *App) discover(w http.ResponseWriter, r *http.Request) {
	if scope(r) && !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	feeds, err := a.Fetcher.Discover(r.Context(), r.PostFormValue("website"))
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	a.render(w, r, page{Title: "Choose a feed", Kind: "discovery", Discovered: feeds, GroupScope: scope(r)}, 200)
}
