// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// firstArticleWait is the wait after a site refuses a second story; it
	// triples with each further one, up to maxBackoff.
	firstArticleWait = 10 * time.Minute
	// maxArticleSites bounds the sites remembered at once.
	maxArticleSites = 1000
)

// articleBackoff decides when opening a story may ask its site for the full
// text. It goes by site, not by feed, since one feed can link to many sites,
// and only a site's own refusals count: a missing page, a PDF or a timeout
// says nothing about its other stories. It lives in memory and holds no more
// than sites and times, so a restart simply tries again.
type articleBackoff struct {
	mu    sync.Mutex
	sites map[string]articleSite
}

type articleSite struct {
	refusals int
	story    string // the last story refused, so reopening it counts once
	until    time.Time
}

func newArticleBackoff() *articleBackoff {
	return &articleBackoff{sites: map[string]articleSite{}}
}

func articleSiteName(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// waiting reports whether to leave address's site alone at now.
func (b *articleBackoff) waiting(address string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return now.Before(b.sites[articleSiteName(address)].until)
}

// record learns from one fetch of address.
func (b *articleBackoff) record(address string, err error, now time.Time) {
	name := articleSiteName(address)
	if name == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil {
		delete(b.sites, name)
		return
	}
	site := b.sites[name]
	var publisher *publisherError
	switch {
	case errors.As(err, &publisher) && (!publisher.Retry.IsZero() || publisher.Status == http.StatusTooManyRequests):
		// The site said it is busy, and perhaps for how long.
		site.until = now.Add(firstArticleWait)
		if !publisher.Retry.IsZero() {
			site.until = publisher.Retry
		}
	case siteRefused(err):
		if site.story != address {
			site.refusals++
			site.story = address
		}
		if site.refusals < 2 {
			break
		}
		wait := firstArticleWait
		for i := 2; i < site.refusals && wait < maxBackoff; i++ {
			wait *= 3
		}
		site.until = now.Add(min(wait, maxBackoff))
	default:
		return
	}
	if _, known := b.sites[name]; !known && len(b.sites) >= maxArticleSites {
		b.forget()
	}
	b.sites[name] = site
}

// forget drops the site whose wait ends first.
func (b *articleBackoff) forget() {
	oldest := ""
	for name, site := range b.sites {
		if oldest == "" || site.until.Before(b.sites[oldest].until) {
			oldest = name
		}
	}
	delete(b.sites, oldest)
}

// siteRefused reports whether err is the publisher turning Tidings away.
func siteRefused(err error) bool {
	var publisher *publisherError
	if errors.As(err, &publisher) {
		switch publisher.Status {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusUnavailableForLegalReasons:
			return true
		}
		return false
	}
	return errors.Is(err, errArticleBlocked)
}
