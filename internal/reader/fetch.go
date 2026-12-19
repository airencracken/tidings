package reader

import (
	"context"
	"crypto/tls"
	"github.com/airencracken/comfylib/publicweb"
	"io"
	"mime"
	"net"
	"net/http"
	"time"
)

type FetchResult struct {
	Address        string
	Feed           ParsedFeed
	ETag, Modified string
	Unchanged      bool
	NotBefore      time.Time
	// MovedTo is set when every redirect on the way was permanent.
	MovedTo string
	// Status, Bytes and Took describe the response, for the source's
	// check history.
	Status int
	Bytes  int
	Took   time.Duration
}
type Fetcher struct{ Client *http.Client }

// NewFetcher fetches through publicweb.Dialer, which resolves each name
// itself, refuses any private answer, and dials the checked address, so a
// second DNS lookup cannot rebind a fetch, or a redirect, to a private
// network.
func NewFetcher() *Fetcher {
	dialer := &publicweb.Dialer{Timeout: 10 * time.Second}
	return newFetcher(dialer.DialContext)
}

// newFetcher builds the fetch client around a dialer. Tests pass a dialer
// that reaches a local fake publisher; everything else is the same.
func newFetcher(dial func(ctx context.Context, network, address string) (net.Conn, error)) *Fetcher {
	t := &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS12,
		// Some publishers challenge Go 1.26's expanded TLS group profile. Keep
		// the widely deployed hybrid exchange and modern classical groups.
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384},
	}, ResponseHeaderTimeout: 15 * time.Second, MaxResponseHeaderBytes: 64 << 10, MaxIdleConns: 8, IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true}
	t.DialContext = dial
	// Follow at most four redirects, each to an address publicweb accepts.
	return &Fetcher{Client: &http.Client{Transport: t, Timeout: 25 * time.Second, CheckRedirect: publicweb.CheckRedirect(4)}}
}

// permanentTarget returns where a response's redirects ended when every
// hop was a permanent redirect (301 or 308), and "" otherwise.
func permanentTarget(res *http.Response) string {
	hops := 0
	for r := res.Request; r != nil && r.Response != nil; r = r.Response.Request {
		if r.Response.StatusCode != http.StatusMovedPermanently && r.Response.StatusCode != http.StatusPermanentRedirect {
			return ""
		}
		hops++
	}
	if hops == 0 {
		return ""
	}
	target, err := WebURL(res.Request.URL.String())
	if err != nil {
		return ""
	}
	// followPermanentMove decides whether the address is public.
	return target
}

func (f *Fetcher) Fetch(ctx context.Context, raw, etag, modified string) (FetchResult, error) {
	var out FetchResult
	u, err := WebURL(raw)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("User-Agent", "Tidings/0.1 (+https://github.com/airencracken/tidings)")
	req.Header.Set("Accept", "application/atom+xml, application/rss+xml, application/feed+json, application/xml, text/xml;q=0.9, application/json;q=0.8")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if modified != "" {
		req.Header.Set("If-Modified-Since", modified)
	}
	res, err := f.Client.Do(req)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	out.NotBefore = publisherDelay(res.Header, time.Now())
	out.MovedTo = permanentTarget(res)
	out.Status = res.StatusCode
	if res.StatusCode == http.StatusNotModified {
		out.Unchanged = true
		return out, nil
	}
	if res.StatusCode != http.StatusOK {
		failure := &publisherError{Status: res.StatusCode}
		if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusServiceUnavailable {
			failure.Retry = retryAfter(res.Header.Get("Retry-After"), time.Now())
		}
		return out, failure
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, MaxFeedBytes+1))
	if err != nil {
		return out, err
	}
	out.Bytes = len(body)
	out.Address, err = WebURL(res.Request.URL.String())
	if err != nil {
		return out, err
	}
	out.Feed, err = parseFeed(body, out.Address, time.Now().UTC(), responseHints(res.Header))
	if err != nil {
		return out, err
	}
	out.ETag = res.Header.Get("ETag")
	out.Modified = res.Header.Get("Last-Modified")
	return out, nil
}

// responseHints reads what a feed response's headers say about the feed:
// the charset its Content-Type names, which applies when the feed has no
// encoding declaration, and its Last-Modified and Date times, against which
// zone-less dates in the feed are compared.
func responseHints(h http.Header) feedHints {
	var hints feedHints
	if _, params, err := mime.ParseMediaType(h.Get("Content-Type")); err == nil {
		hints.Charset = params["charset"]
	}
	if t, err := http.ParseTime(h.Get("Last-Modified")); err == nil {
		hints.Modified = t.UTC()
	}
	if t, err := http.ParseTime(h.Get("Date")); err == nil {
		hints.Served = t.UTC()
	}
	return hints
}
