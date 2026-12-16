// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/airencracken/comfylib/ratelimit"
	"github.com/airencracken/comfylib/sharelink"
)

// A share page asks for its images all at once, up to one per inline image
// plus the lead picture, so image requests have their own, larger budget.
const (
	shareImagesPerHour = 6000
	shareImageBurst    = 200
)

func newShareImageLimit() *ratelimit.Limiter {
	return ratelimit.New(shareImagesPerHour, shareImageBurst)
}

// isShareSubpath reports whether a path under sharePath names more than a
// token, such as a share page's image.
func isShareSubpath(path string) bool {
	return strings.Contains(strings.TrimPrefix(path, sharePath), "/")
}

// shareImagePath is where a share page loads one of its images: the lead
// picture for an empty key, an inline article image otherwise.
func shareImagePath(token, key string) string {
	if key == "" {
		return sharePath + token + "/image"
	}
	return sharePath + token + "/image/" + key
}

// shareImages says which of a story's images a share page may show: only
// when the owner has turned feed images on, and only images an earlier
// signed-in visit already cached. A visitor never makes Tidings fetch.
type shareImages struct {
	token string
	cache *imageCache
}

// lead is the card's picture, or nothing when it is not cached.
func (s shareImages) lead(e Entry) sharelink.Image {
	if e.ImageURL == "" || !s.cache.has(e.ImageURL) {
		return sharelink.Image{}
	}
	return sharelink.Image{URL: shareImagePath(s.token, "")}
}

// article renders the full story with its cached images pointing at the
// share link's image route; uncached images are left out.
func (s shareImages) article(e Entry) template.HTML {
	if e.BodyHTML == "" {
		return renderArticle(e, false)
	}
	allowed := inlineImages(e.BodyHTML, e.URL)
	return template.HTML(articleHTML(e.BodyHTML, e.URL, func(address string) string {
		key := imageKey(address)
		if allowed[key] == "" || !s.cache.has(allowed[key]) {
			return ""
		}
		return shareImagePath(s.token, key)
	}))
}

// shareImagesFor is the card's image source, or nil when images are off.
func (a *App) shareImagesFor(ctx context.Context, token string) (*shareImages, error) {
	enabled, err := a.Store.ImagesEnabled(ctx)
	if err != nil || !enabled {
		return nil, err
	}
	return &shareImages{token: token, cache: a.images}, nil
}

// shareImage serves GET and HEAD /share/{token}/image[/{key}]: an image of a
// story behind a working link, from the cache only. Every failure is the
// same plain 404, so the route says nothing a bad token could learn from.
func (a *App) shareImage(w http.ResponseWriter, r *http.Request) {
	sharelink.SetHeaders(w.Header(), sharelink.BasePolicy())
	data, err := a.shareImageData(r.Context(), r.PathValue("token"), r.PathValue("key"))
	if err != nil {
		if !errors.Is(err, errShareImageMissing) {
			slog.ErrorContext(r.Context(), "share link: image", "error", err)
		}
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

var errShareImageMissing = errors.New("share image unavailable")

func (a *App) shareImageData(ctx context.Context, token, key string) ([]byte, error) {
	link, err := a.links.Resolve(ctx, token)
	if errors.Is(err, sharelink.ErrUnavailable) {
		return nil, errShareImageMissing
	}
	if err != nil {
		return nil, err
	}
	enabled, err := a.Store.ImagesEnabled(ctx)
	if err != nil {
		return nil, err
	}
	id, ok := storyID(link.Item)
	if !enabled || !ok {
		return nil, errShareImageMissing
	}
	e, err := readEntry(ctx, a.Store.DB, link.Member, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errShareImageMissing
	}
	if err != nil {
		return nil, err
	}
	address := e.ImageURL
	if key != "" {
		// Only a full-story copy is shown with its images.
		if !e.FullStory {
			return nil, errShareImageMissing
		}
		address = inlineImages(e.BodyHTML, e.URL)[key]
	}
	if address == "" {
		return nil, errShareImageMissing
	}
	data, err := a.images.cached(address)
	if err != nil {
		return nil, errShareImageMissing
	}
	return data, nil
}
