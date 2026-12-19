// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/quick"
	"time"

	"github.com/airencracken/comfylib/ratelimit"
)

const (
	shareLeadImage   = "https://images.example.org/lead.jpg"
	shareInlineImage = "https://images.example.org/photo.jpg" // the image in cacheArticle
	shareOtherImage  = "https://images.example.org/elsewhere.jpg"
)

// shareImageFixture is the share fixture with feed images on, a lead image
// on the story, and a publisher that counts every request Tidings makes.
type shareImageFixture struct {
	shareFixture
	fetches *atomic.Int32
}

func newShareImageFixture(t *testing.T) shareImageFixture {
	t.Helper()
	f := shareImageFixture{shareFixture: newShareFixture(t), fetches: &atomic.Int32{}}
	if _, err := f.h.store.DB.Exec("UPDATE entries SET image_url=? WHERE id=?", shareLeadImage, f.story); err != nil {
		t.Fatal(err)
	}
	if err := f.h.store.SetImagesEnabled(t.Context(), 1, true); err != nil {
		t.Fatal(err)
	}
	data := imageFixture(t, 40, 20)
	fetches := f.fetches
	f.h.app.Fetcher = &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "images.example.org" {
			fetches.Add(1)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
		}
		return &http.Response{StatusCode: 304, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}}
	return f
}

// view has alice open an image on the signed-in story route, which caches it.
func (f shareImageFixture) view(t *testing.T, key string) {
	t.Helper()
	path := fmt.Sprintf("/story/%d/image", f.story)
	if key != "" {
		path += "/" + key
	}
	if w := f.h.request(2, http.MethodGet, path, nil); w.Code != http.StatusOK {
		t.Fatalf("signed-in image %s: %d", path, w.Code)
	}
}

func visitPath(h *harness, method, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://tidings.example.test"+path, nil)
	r.RemoteAddr = "203.0.113.9:4000"
	w := httptest.NewRecorder()
	h.app.ServeHTTP(w, r)
	return w
}

var shareImageSrcRE = regexp.MustCompile(`<img[^>]*\ssrc="([^"]*)"`)

func imageSources(body string) []string {
	var out []string
	for _, m := range shareImageSrcRE.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestShareLinkShowsImagesTidingsAlreadyCached(t *testing.T) {
	t.Parallel()
	f := newShareImageFixture(t)
	f.cacheArticle(t)
	key := imageKey(shareInlineImage)
	f.view(t, "")
	f.view(t, key)
	before := f.fetches.Load()
	if before != 2 {
		t.Fatalf("signed-in views fetched %d images", before)
	}
	tok := f.makeLink(t, 2, nil)
	w := visit(f.h, http.MethodGet, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	body := w.Body.String()
	lead, inline := shareImagePath(tok, ""), shareImagePath(tok, key)
	sources := imageSources(body)
	if len(sources) != 2 || !strings.Contains(strings.Join(sources, " "), lead) || !strings.Contains(strings.Join(sources, " "), inline) {
		t.Fatalf("share page images %q", sources)
	}
	if !strings.Contains(body, `class="comfy-share-image" src="`+lead+`"`) {
		t.Error("lead image is not the card's picture")
	}
	if strings.Contains(body, `src="https://images.example.org`) || strings.Contains(body, fmt.Sprintf("/story/%d/image", f.story)) {
		t.Error("share page loads the publisher's image or uses a signed-in route")
	}
	if policy := w.Header().Get("Content-Security-Policy"); !strings.Contains(policy, "img-src 'self'") || strings.Contains(policy, "example.org") {
		t.Errorf("policy %q", policy)
	}
	for _, path := range []string{lead, inline} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := visitPath(f.h, method, path)
			if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/jpeg" || w.Header().Get("Cache-Control") != "no-store" ||
				w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Set-Cookie") != "" {
				t.Fatalf("%s %s: %d %v", method, path, w.Code, w.Header())
			}
			if method == http.MethodHead {
				if w.Body.Len() != 0 {
					t.Errorf("HEAD %s sent a body", path)
				}
				continue
			}
			if _, err := jpeg.DecodeConfig(w.Body); err != nil {
				t.Errorf("%s is not a JPEG: %v", path, err)
			}
		}
	}
	if f.fetches.Load() != before {
		t.Fatalf("share visits fetched %d images from the publisher", f.fetches.Load()-before)
	}
}

func TestShareLinkLinksImagesNotYetCached(t *testing.T) {
	t.Parallel()
	f := newShareImageFixture(t)
	f.cacheArticle(t)
	tok := f.makeLink(t, 2, nil)
	w := visit(f.h, http.MethodGet, tok)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "<img") || !strings.Contains(w.Body.String(), shareArticleTitle) {
		t.Fatalf("uncached images shown: %d %s", w.Code, w.Body.String())
	}
	// An uncached picture is a link to it, which the page never loads.
	if !strings.Contains(w.Body.String(), `href="`+shareInlineImage+`"`) {
		t.Fatalf("uncached picture left no link: %s", w.Body.String())
	}
	for _, path := range []string{shareImagePath(tok, ""), shareImagePath(tok, imageKey(shareInlineImage))} {
		if w := visitPath(f.h, http.MethodGet, path); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if n := f.fetches.Load(); n != 0 {
		t.Fatalf("a visitor made Tidings fetch %d images", n)
	}
	// Caching only the lead leaves the inline image out, and the reverse.
	f.view(t, "")
	sources := imageSources(visit(f.h, http.MethodGet, tok).Body.String())
	if len(sources) != 1 || sources[0] != shareImagePath(tok, "") {
		t.Fatalf("with only the lead cached: %q", sources)
	}
}

func TestShareLinkPreviewShowsOnlyTheLeadImage(t *testing.T) {
	t.Parallel()
	f := newShareImageFixture(t)
	if _, err := f.h.store.DB.Exec("UPDATE entries SET body_html=? WHERE id=?", `<p>Feed markup</p><img src="`+shareInlineImage+`">`, f.story); err != nil {
		t.Fatal(err)
	}
	key := imageKey(shareInlineImage)
	f.view(t, "")
	f.view(t, key)
	tok := f.makeLink(t, 2, nil)
	body := visit(f.h, http.MethodGet, tok).Body.String()
	if sources := imageSources(body); len(sources) != 1 || sources[0] != shareImagePath(tok, "") || !strings.Contains(body, "comfy-share-summary") {
		t.Fatalf("preview images %q", sources)
	}
	// The feed's own markup is not shown on a preview, so neither are its images.
	if w := visitPath(f.h, http.MethodGet, shareImagePath(tok, key)); w.Code != http.StatusNotFound {
		t.Fatalf("preview served an inline image: %d", w.Code)
	}
	if w := visitPath(f.h, http.MethodGet, shareImagePath(tok, "")); w.Code != http.StatusOK {
		t.Fatalf("preview lead image: %d", w.Code)
	}
}

func TestShareLinkImagesFollowTheOwnersImageSetting(t *testing.T) {
	t.Parallel()
	f := newShareImageFixture(t)
	f.cacheArticle(t)
	key := imageKey(shareInlineImage)
	f.view(t, "")
	f.view(t, key)
	tok := f.makeLink(t, 2, nil)
	if err := f.h.store.SetImagesEnabled(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	if body := visit(f.h, http.MethodGet, tok).Body.String(); strings.Contains(body, "<img") || !strings.Contains(body, shareArticleTitle) {
		t.Fatal("images shown while the owner has them off")
	}
	for _, path := range []string{shareImagePath(tok, ""), shareImagePath(tok, key)} {
		if w := visitPath(f.h, http.MethodGet, path); w.Code != http.StatusNotFound {
			t.Errorf("%s with images off: %d", path, w.Code)
		}
	}
}

func TestShareLinkTerminalPreviewHasNoImages(t *testing.T) {
	t.Parallel()
	f := newShareImageFixture(t)
	f.cacheArticle(t)
	f.view(t, "")
	tok := f.makeLink(t, 2, nil)
	r := httptest.NewRequest(http.MethodGet, "https://tidings.example.test/share/"+tok, nil)
	r.Header.Set("Accept", "text/plain")
	r.RemoteAddr = "203.0.113.9:4000"
	w := httptest.NewRecorder()
	f.h.app.ServeHTTP(w, r)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "/image") {
		t.Fatalf("text card: %d %s", w.Code, w.Body.String())
	}
}

func TestShareImageRefusesEveryOtherRequest(t *testing.T) {
	t.Parallel()
	f := newShareImageFixture(t)
	f.cacheArticle(t)
	key := imageKey(shareInlineImage)
	f.view(t, "")
	f.view(t, key)
	// An image cached for a different story must not be reachable by its key.
	if _, err := f.h.app.images.get(t.Context(), shareOtherImage, f.h.app.Fetcher.Client); err != nil {
		t.Fatal(err)
	}
	tok := f.makeLink(t, 2, nil)
	revoked := f.makeLink(t, 2, nil)
	var revokedID int64
	if err := f.h.store.DB.QueryRow("SELECT id FROM share_links ORDER BY id DESC LIMIT 1").Scan(&revokedID); err != nil {
		t.Fatal(err)
	}
	if w := f.h.request(2, http.MethodPost, fmt.Sprintf("/share-links/%d/revoke", revokedID), nil); w.Code != http.StatusSeeOther {
		t.Fatalf("revoke: %d", w.Code)
	}
	_, expired := storeLink(t, f.h.store, 2, f.story, time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
	_, bobs := storeLink(t, f.h.store, 3, f.story, time.Now(), time.Now().Add(time.Hour)) // bob cannot read the story
	mangled := tok[:len(tok)-1] + map[bool]string{true: "a", false: "b"}[tok[len(tok)-1] != 'a']
	for name, path := range map[string]string{
		"revoked lead":      shareImagePath(revoked, ""),
		"revoked inline":    shareImagePath(revoked, key),
		"expired":           shareImagePath(expired, ""),
		"unreadable story":  shareImagePath(bobs, ""),
		"mangled token":     shareImagePath(mangled, ""),
		"reading token":     shareImagePath("tds_"+strings.Repeat("a", 44), ""),
		"other story image": shareImagePath(tok, imageKey(shareOtherImage)),
		"lead by key":       shareImagePath(tok, imageKey(shareLeadImage)),
		"unknown key":       shareImagePath(tok, strings.Repeat("0", 64)),
		"traversal key":     shareImagePath(tok, "..%2f..%2fsessions"),
		"extra segment":     shareImagePath(tok, key) + "/more",
	} {
		w := visitPath(f.h, http.MethodGet, path)
		if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") == "image/jpeg" || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s (%s): %d %q", name, path, w.Code, w.Header().Get("Content-Type"))
		}
	}
	if w := visitPath(f.h, http.MethodGet, "/share//image"); w.Code == http.StatusOK || w.Header().Get("Content-Type") == "image/jpeg" {
		t.Errorf("empty token: %d", w.Code)
	}
	if w := visitPath(f.h, http.MethodPost, shareImagePath(tok, "")); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST to a share image: %d", w.Code)
	}
	if err := f.h.store.SetOutsideSharing(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	if w := visitPath(f.h, http.MethodGet, shareImagePath(tok, "")); w.Code != http.StatusNotFound {
		t.Errorf("image served with sharing off: %d", w.Code)
	}
}

// Property: whatever key a visitor sends, only the story's own inline image
// is served.
func TestShareImageKeyProperty(t *testing.T) {
	t.Parallel()
	f := newShareImageFixture(t)
	f.cacheArticle(t)
	key := imageKey(shareInlineImage)
	f.view(t, key)
	tok := f.makeLink(t, 2, nil)
	f.h.app.shareImageLimit = ratelimit.New(1_000_000, 1_000_000)
	check := func(raw string) bool {
		path := sharePath + tok + "/image/" + url.PathEscape(raw)
		w := visitPath(f.h, http.MethodGet, path)
		if raw == key {
			return w.Code == http.StatusOK
		}
		return w.Code == http.StatusNotFound
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 200}); err != nil {
		t.Fatal(err)
	}
	if !check(key) {
		t.Fatal("the story's own image was refused")
	}
}

func TestShareImagesHaveTheirOwnRateLimit(t *testing.T) {
	t.Parallel()
	f := newShareImageFixture(t)
	f.view(t, "")
	tok := f.makeLink(t, 2, nil)
	f.h.app.shareLimit = ratelimit.New(1, 1)
	f.h.app.shareImageLimit = ratelimit.New(1, 2)
	if w := visit(f.h, http.MethodGet, tok); w.Code != http.StatusOK {
		t.Fatalf("page: %d", w.Code)
	}
	if w := visit(f.h, http.MethodGet, tok); w.Code != http.StatusTooManyRequests {
		t.Fatalf("page over its limit: %d", w.Code)
	}
	for i := range 2 {
		if w := visitPath(f.h, http.MethodGet, shareImagePath(tok, "")); w.Code != http.StatusOK {
			t.Fatalf("image %d after the page limit: %d", i, w.Code)
		}
	}
	w := visitPath(f.h, http.MethodGet, shareImagePath(tok, ""))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("image over its limit: %d %v", w.Code, w.Header())
	}
}

func TestShareSubpathAndImagePath(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]bool{
		"/share/tok":            false,
		"/share/":               false,
		"/share/tok/image":      true,
		"/share/tok/image/abc":  true,
		"/share//image":         true,
		"/share/tok/":           true,
		"/sharex/tok/image/abc": true,
	} {
		if got := isShareSubpath(path); got != want {
			t.Errorf("isShareSubpath(%q) = %v", path, got)
		}
	}
	if got := shareImagePath("tdl_x", ""); got != "/share/tdl_x/image" {
		t.Errorf("lead path %q", got)
	}
	if got := shareImagePath("tdl_x", "k"); got != "/share/tdl_x/image/k" {
		t.Errorf("inline path %q", got)
	}
}

func TestImageCacheLookupNeverFetches(t *testing.T) {
	t.Parallel()
	cache := newImageCache(t.TempDir())
	const address = "https://example.org/photo.png"
	if cache.has(address) {
		t.Fatal("empty cache has an image")
	}
	if _, err := cache.cached(address); err == nil {
		t.Fatal("empty cache returned an image")
	}
	var calls atomic.Int32
	data := imageFixture(t, 30, 30)
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
	})}
	want, err := cache.get(t.Context(), address, client)
	if err != nil {
		t.Fatal(err)
	}
	got, err := cache.cached(address)
	if err != nil || !bytes.Equal(got, want) || !cache.has(address) || calls.Load() != 1 {
		t.Fatalf("cached lookup: %v %d", err, calls.Load())
	}
	for _, bad := range []string{"", "javascript:alert(1)", "http://127.0.0.1/photo.png", "file:///etc/passwd"} {
		if cache.has(bad) {
			t.Errorf("has(%q)", bad)
		}
		if _, err := cache.cached(bad); err == nil {
			t.Errorf("cached(%q) succeeded", bad)
		}
	}
	path := filepath.Join(cache.directory, cachedImageName(address))
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if cache.has(address) {
		t.Error("a world-readable cache file counts as cached")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-imageCacheAge - time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if cache.has(address) {
		t.Error("an expired image counts as cached")
	}
	if _, err := cache.cached(address); err == nil {
		t.Error("cached returned an expired image")
	}
	if calls.Load() != 1 {
		t.Fatal("a cache lookup fetched")
	}
	link := filepath.Join(cache.directory, cachedImageName("https://example.org/link.png"))
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if cache.has("https://example.org/link.png") {
		t.Error("a symlink counts as cached")
	}
}

// The share image handler reports store failures as a plain 404 too.
func TestShareImageStoreFailureIsNotFound(t *testing.T) {
	t.Parallel()
	f := newShareImageFixture(t)
	f.view(t, "")
	tok := f.makeLink(t, 2, nil)
	if _, err := f.h.app.shareImageData(t.Context(), tok, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.h.store.DB.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := f.h.app.shareImageData(t.Context(), tok, "")
	if err == nil || errors.Is(err, errShareImageMissing) {
		t.Fatalf("store failure: %v", err)
	}
	w := visitPath(f.h, http.MethodGet, shareImagePath(tok, ""))
	if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") == "image/jpeg" {
		t.Fatalf("store failure answered %d", w.Code)
	}
}
