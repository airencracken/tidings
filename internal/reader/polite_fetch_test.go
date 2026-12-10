// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/quick"
	"time"
)

// fakePublisher is a real HTTP server standing in for every publisher.
// Feed addresses keep their public names; the fetcher's dialer reaches
// this server instead of resolving them, so redirects, validators and
// status codes all go over HTTP.
type fakePublisher struct {
	mu       sync.Mutex
	server   *httptest.Server
	requests []*http.Request
	handle   func(w http.ResponseWriter, r *http.Request)
}

func newFakePublisher(t *testing.T) *fakePublisher {
	t.Helper()
	p := &fakePublisher{}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.requests = append(p.requests, r.Clone(context.Background()))
		handle := p.handle
		p.mu.Unlock()
		handle(w, r)
	}))
	t.Cleanup(p.server.Close)
	return p
}

func (p *fakePublisher) fetcher() *Fetcher {
	address := p.server.Listener.Addr().String()
	return newFetcher(func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	})
}

func (p *fakePublisher) serve(handle func(w http.ResponseWriter, r *http.Request)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handle = handle
}

func (p *fakePublisher) count(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, r := range p.requests {
		if path == "" || r.Host+r.URL.Path == path {
			n++
		}
	}
	return n
}

func (p *fakePublisher) last() *http.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests[len(p.requests)-1]
}

// politeHarness subscribes member 2 to one feed served by a fake publisher.
func politeHarness(t *testing.T, address string) (*harness, *fakePublisher, Feed) {
	t.Helper()
	h := webHarness(t)
	p := newFakePublisher(t)
	h.app.Fetcher = p.fetcher()
	if err := h.store.Subscribe(t.Context(), 2, []Feed{{URL: address, Title: "Fake"}}, false); err != nil {
		t.Fatal(err)
	}
	f := Feed{URL: address}
	if err := h.store.DB.QueryRow(`SELECT id FROM feeds WHERE url=?`, address).Scan(&f.ID); err != nil {
		t.Fatal(err)
	}
	return h, p, f
}

// due makes every source checkable again without waiting.
func due(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.DB.Exec(`UPDATE feeds SET checked=0,next_check=0`); err != nil {
		t.Fatal(err)
	}
}

func feedState(t *testing.T, s *Store, id int64) (url, etag, modified, status string, failures int, gone bool, retryAfter int64, movedTo string, movedCount int) {
	t.Helper()
	if err := s.DB.QueryRow(`SELECT url,etag,modified,error,failures,gone,retry_after,moved_to,moved_count FROM feeds WHERE id=?`, id).
		Scan(&url, &etag, &modified, &status, &failures, &gone, &retryAfter, &movedTo, &movedCount); err != nil {
		t.Fatal(err)
	}
	return
}

func refreshMember(h *harness, uid int64) {
	h.app.StartRefresh(uid, false)
	h.app.Wait()
}

func TestPoliteFetchUsesValidatorsAndHonours304(t *testing.T) {
	h, p, f := politeHarness(t, "http://news.example.org/feed")
	p.serve(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` && r.Header.Get("If-Modified-Since") == "Wed, 09 Dec 2026 08:00:00 GMT" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Wed, 09 Dec 2026 08:00:00 GMT")
		_, _ = fmt.Fprint(w, rssFixture)
	})
	refreshMember(h, 2)
	_, etag, modified, _, _, _, _, _, _ := feedState(t, h.store, f.ID)
	if etag != `"v1"` || modified != "Wed, 09 Dec 2026 08:00:00 GMT" {
		t.Fatalf("validators not stored: %q %q", etag, modified)
	}
	var stories int
	if err := h.store.DB.QueryRow(`SELECT count(*) FROM entries WHERE feed_id=?`, f.ID).Scan(&stories); err != nil || stories == 0 {
		t.Fatal(stories, err)
	}
	due(t, h.store)
	refreshMember(h, 2)
	if r := p.last(); r.Header.Get("If-None-Match") != `"v1"` || r.Header.Get("If-Modified-Since") == "" {
		t.Fatalf("second fetch was not conditional: %v", r.Header)
	}
	var after int
	if err := h.store.DB.QueryRow(`SELECT count(*) FROM entries WHERE feed_id=?`, f.ID).Scan(&after); err != nil || after != stories {
		t.Fatal("304 changed stories", after, err)
	}
	_, etag, _, status, failures, _, _, _, _ := feedState(t, h.store, f.ID)
	if etag != `"v1"` || status != "" || failures != 0 {
		t.Fatalf("304 was treated as a change or a failure: %q %q %d", etag, status, failures)
	}
}

func TestRetryAfterHoldsForEveryRefresh(t *testing.T) {
	h, p, f := politeHarness(t, "http://busy.example.org/feed")
	p.serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7200")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	refreshMember(h, 2)
	_, _, _, status, failures, _, retryAfter, _, _ := feedState(t, h.store, f.ID)
	if failures != 1 || retryAfter < time.Now().Add(119*time.Minute).Unix() || !strings.Contains(status, "asked Tidings to wait") {
		t.Fatalf("Retry-After not recorded: %d %d %q", failures, retryAfter, status)
	}
	if _, err := h.store.DB.Exec(`UPDATE feeds SET checked=0,next_check=0`); err != nil {
		t.Fatal(err)
	}
	refreshMember(h, 2)
	h.app.StartRefresh(0, true)
	h.app.Wait()
	h.app.startRefresh(0, true, true)
	h.app.Wait()
	if n := p.count(""); n != 1 {
		t.Fatalf("Retry-After was ignored: %d requests", n)
	}
	// Once the time passes, the source is checked again and recovers.
	if _, err := h.store.DB.Exec(`UPDATE feeds SET retry_after=? WHERE id=?`, time.Now().Add(-time.Second).Unix(), f.ID); err != nil {
		t.Fatal(err)
	}
	p.serve(func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, rssFixture) })
	h.app.startRefresh(0, true, true)
	h.app.Wait()
	_, _, _, status, failures, _, retryAfter, _, _ = feedState(t, h.store, f.ID)
	if p.count("") != 2 || failures != 0 || retryAfter != 0 || status != "" {
		t.Fatalf("source did not recover: %d %d %q", failures, retryAfter, status)
	}
}

func TestGoneFeedStopsBeingChecked(t *testing.T) {
	h, p, f := politeHarness(t, "http://closed.example.org/feed")
	p.serve(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) })
	refreshMember(h, 2)
	_, _, _, status, _, gone, _, _, _ := feedState(t, h.store, f.ID)
	if !gone || !strings.Contains(status, "HTTP 410") || !strings.Contains(status, "stopped checking") {
		t.Fatalf("410 not recorded: %v %q", gone, status)
	}
	due(t, h.store)
	refreshMember(h, 2)
	h.app.StartRefresh(0, true)
	h.app.Wait()
	if p.count("") != 1 {
		t.Fatal("a gone feed was checked again without an owner")
	}
	// The status is shown where members see the source.
	if body := h.request(2, http.MethodGet, "/sources", nil).Body.String(); !strings.Contains(body, "stopped checking") {
		t.Fatal("sources page hides the gone status")
	}
	// An owner's forced refresh tries again; a working feed clears it.
	p.serve(func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, rssFixture) })
	h.app.startRefresh(0, true, true)
	h.app.Wait()
	_, _, _, status, _, gone, _, _, _ = feedState(t, h.store, f.ID)
	if p.count("") != 2 || gone || status != "" {
		t.Fatalf("forced refresh did not revive the feed: %v %q", gone, status)
	}
}

func TestPermanentRedirectUpdatesAddressAfterRepeatedMoves(t *testing.T) {
	h, p, f := politeHarness(t, "http://old.example.org/feed")
	target := "http://new.example.org/rss"
	var temporary atomic.Bool
	p.serve(func(w http.ResponseWriter, r *http.Request) {
		switch r.Host + r.URL.Path {
		case "old.example.org/feed":
			code := http.StatusMovedPermanently
			if temporary.Load() {
				code = http.StatusFound
			}
			http.Redirect(w, r, "http://middle.example.org/hop", code)
		case "middle.example.org/hop":
			http.Redirect(w, r, target, http.StatusPermanentRedirect)
		default:
			_, _ = fmt.Fprint(w, rssFixture)
		}
	})
	fetch := func() {
		due(t, h.store)
		refreshMember(h, 2)
	}
	fetch()
	fetch()
	address, _, _, _, _, _, _, movedTo, count := feedState(t, h.store, f.ID)
	if address != "http://old.example.org/feed" || movedTo != target || count != 2 {
		t.Fatalf("moved too early or not tracked: %q %q %d", address, movedTo, count)
	}
	// A temporary hop breaks the run.
	temporary.Store(true)
	fetch()
	if address, _, _, _, _, _, _, movedTo, count = feedState(t, h.store, f.ID); address != "http://old.example.org/feed" || movedTo != "" || count != 0 {
		t.Fatalf("temporary redirect counted: %q %q %d", address, movedTo, count)
	}
	temporary.Store(false)
	for range movedChecks {
		fetch()
	}
	address, _, _, _, _, _, _, movedTo, count = feedState(t, h.store, f.ID)
	if address != target || movedTo != "" || count != 0 {
		t.Fatalf("address not updated after %d permanent moves: %q %q %d", movedChecks, address, movedTo, count)
	}
	// The next fetch goes straight to the new address.
	before := p.count("old.example.org/feed")
	fetch()
	if p.count("old.example.org/feed") != before || p.count("new.example.org/rss") == 0 {
		t.Fatal("fetch still started at the old address")
	}
}

func TestPermanentRedirectNeverMovesToPrivateOrTakenAddresses(t *testing.T) {
	for _, target := range []string{"http://192.168.1.5/feed", "http://intranet.local/feed", "http://localhost/feed", "http://printer/feed", "http://[fd00::1]/feed", "http://taken.example.org/feed"} {
		t.Run(target, func(t *testing.T) {
			h, p, f := politeHarness(t, "http://source.example.org/feed")
			if err := h.store.Subscribe(t.Context(), 3, []Feed{{URL: "http://taken.example.org/feed", Title: "Taken"}}, false); err != nil {
				t.Fatal(err)
			}
			p.serve(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/feed" && r.Host == "source.example.org" {
					http.Redirect(w, r, target, http.StatusMovedPermanently)
					return
				}
				_, _ = fmt.Fprint(w, rssFixture)
			})
			for range movedChecks + 1 {
				due(t, h.store)
				refreshMember(h, 2)
			}
			address, _, _, status, failures, _, _, _, _ := feedState(t, h.store, f.ID)
			if address != "http://source.example.org/feed" {
				t.Fatalf("moved to %q", address)
			}
			// Following the redirect keeps working; it is not a failure.
			if status != "" || failures != 0 {
				t.Fatalf("redirect became a failure: %q %d", status, failures)
			}
		})
	}
}

func TestFailingSourceBacksOffWithJitterAndExplainsIt(t *testing.T) {
	jitter := 0.0
	original := scheduleJitter
	scheduleJitter = func() float64 { return jitter }
	t.Cleanup(func() { scheduleJitter = original })
	h, p, f := politeHarness(t, "http://flaky.example.org/feed")
	p.serve(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	var gaps []time.Duration
	for range 4 {
		if _, err := h.store.DB.Exec(`UPDATE feeds SET checked=0,next_check=0 WHERE id=?`, f.ID); err != nil {
			t.Fatal(err)
		}
		h.app.startRefresh(0, true, true)
		h.app.Wait()
		var checked, next int64
		if err := h.store.DB.QueryRow(`SELECT checked,next_check FROM feeds WHERE id=?`, f.ID).Scan(&checked, &next); err != nil {
			t.Fatal(err)
		}
		gaps = append(gaps, time.Duration(next-checked)*time.Second)
	}
	for i, want := range []time.Duration{4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute} {
		if gaps[i] != want {
			t.Fatalf("gap %d is %s, want %s (%v)", i, gaps[i], want, gaps)
		}
	}
	_, _, _, status, failures, _, _, _, _ := feedState(t, h.store, f.ID)
	if failures != 4 || !strings.Contains(status, "4 checks in a row have failed") || !strings.Contains(status, "32 minutes") || !strings.Contains(status, "6 hours") {
		t.Fatalf("status does not explain the backoff: %q", status)
	}
	// A member's refresh waits out the backoff; only an owner can force it.
	if _, err := h.store.DB.Exec(`UPDATE feeds SET checked=0 WHERE id=?`, f.ID); err != nil {
		t.Fatal(err)
	}
	before := p.count("")
	refreshMember(h, 2)
	if p.count("") != before {
		t.Fatal("member refresh ignored the backoff")
	}
	// Owners see the explanation for household sources too.
	if err := h.store.Subscribe(t.Context(), 1, []Feed{{URL: "http://flaky.example.org/feed"}}, true); err != nil {
		t.Fatal(err)
	}
	if body := h.request(1, http.MethodGet, "/sources?scope=household", nil).Body.String(); !strings.Contains(body, "checks in a row have failed") {
		t.Fatal("household sources page hides the backoff")
	}
}

func TestFailureBackoffBoundsProperty(t *testing.T) {
	check := func(failures uint8, jitter float64) bool {
		n := int(failures%25) + 1
		j := math.Mod(math.Abs(jitter), 1)
		got := failureBackoff(n, j)
		base := min(maxBackoff, minPoll*time.Duration(1<<min(n-1, 7)))
		low := time.Duration(float64(base) * 0.8)
		high := min(maxBackoff, time.Duration(float64(base)*1.2))
		if got < low || got > high || got > maxBackoff {
			return false
		}
		// More failures never mean a shorter wait at the same jitter.
		return failureBackoff(n+1, j) >= got
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 5000}); err != nil {
		t.Fatal(err)
	}
}

func TestSuccessfulChecksAreSpreadOut(t *testing.T) {
	s := testStore(t)
	original := scheduleJitter
	t.Cleanup(func() { scheduleJitter = original })
	var nexts []int64
	for i, jitter := range []float64{0, 0.5, 0.999} {
		scheduleJitter = func() float64 { return jitter }
		f := testSource(t, s, 2, fmt.Sprint("spread", i), false)
		if _, err := s.DB.Exec(`UPDATE feeds SET checked=0,poll_interval=1800 WHERE id=?`, f.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.ApplyFetch(t.Context(), f, FetchResult{Unchanged: true}); err != nil {
			t.Fatal(err)
		}
		var checked, next, interval int64
		if err := s.DB.QueryRow(`SELECT checked,next_check,poll_interval FROM feeds WHERE id=?`, f.ID).Scan(&checked, &next, &interval); err != nil {
			t.Fatal(err)
		}
		if interval != 1800 {
			t.Fatal("jitter leaked into the stored interval", interval)
		}
		gap := next - checked
		if gap < 1620 || gap > 1980 {
			t.Fatalf("jitter %v gave a gap of %ds", jitter, gap)
		}
		nexts = append(nexts, gap)
	}
	if nexts[0] == nexts[1] || nexts[1] == nexts[2] {
		t.Fatalf("checks were not spread: %v", nexts)
	}
}

func TestScheduledRunsTakeTheMostOverdueFirstAndSpreadTheRest(t *testing.T) {
	h := webHarness(t)
	p := newFakePublisher(t)
	h.app.Fetcher = p.fetcher()
	p.serve(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) })
	var feeds []Feed
	for i := range scheduledPerRun + 10 {
		feeds = append(feeds, Feed{URL: fmt.Sprintf("http://host%d.example.org/feed", i)})
	}
	if err := h.store.Subscribe(t.Context(), 2, feeds, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	// host0 is the most overdue, host69 the least.
	if _, err := h.store.DB.Exec(`UPDATE feeds SET checked=?,next_check=?-(1000-id)`, now-3600, now); err != nil {
		t.Fatal(err)
	}
	h.app.StartRefresh(0, true)
	h.app.Wait()
	if n := p.count(""); n != scheduledPerRun {
		t.Fatalf("scheduled run fetched %d sources", n)
	}
	if p.count("host0.example.org/feed") != 1 || p.count(fmt.Sprintf("host%d.example.org/feed", scheduledPerRun+9)) != 0 {
		t.Fatal("scheduled run did not start with the most overdue sources")
	}
	h.app.StartRefresh(0, true)
	h.app.Wait()
	if n := p.count(""); n != scheduledPerRun+10 {
		t.Fatalf("the rest waited too long: %d", n)
	}
}

func TestPoliteFetchingRejectsAdversarialResponses(t *testing.T) {
	h, p, f := politeHarness(t, "http://odd.example.org/feed")
	for _, c := range []struct {
		name   string
		handle func(w http.ResponseWriter, r *http.Request)
		check  func(retryAfter int64, status string) bool
	}{
		{"huge Retry-After is capped at a day", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "99999999999999")
			w.WriteHeader(http.StatusServiceUnavailable)
		}, func(retryAfter int64, _ string) bool {
			return retryAfter <= time.Now().Add(maxPoll+time.Minute).Unix() && retryAfter > 0
		}},
		{"negative Retry-After is ignored", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "-60")
			w.WriteHeader(http.StatusTooManyRequests)
		}, func(retryAfter int64, _ string) bool { return retryAfter == 0 }},
		{"far-future date is capped", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "Fri, 01 Jan 2100 00:00:00 GMT")
			w.WriteHeader(http.StatusServiceUnavailable)
		}, func(retryAfter int64, _ string) bool { return retryAfter <= time.Now().Add(maxPoll+time.Minute).Unix() }},
		{"redirect loop fails", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, r.URL.Path, http.StatusMovedPermanently)
		}, func(_ int64, status string) bool { return strings.Contains(status, "too many feed redirects") }},
		{"redirect to an unusual port fails", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://odd.example.org:8080/feed", http.StatusMovedPermanently)
		}, func(_ int64, status string) bool { return strings.Contains(status, "ports 80 and 443") }},
		{"a status line injection stays text", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(599)
		}, func(_ int64, status string) bool {
			return strings.Contains(status, "HTTP 599") && !strings.ContainsAny(status, "\r\n<>")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := h.store.DB.Exec(`UPDATE feeds SET checked=0,next_check=0,retry_after=0,failures=0,error='' WHERE id=?`, f.ID); err != nil {
				t.Fatal(err)
			}
			p.serve(c.handle)
			h.app.startRefresh(0, true, true)
			h.app.Wait()
			address, _, _, status, _, _, retryAfter, _, _ := feedState(t, h.store, f.ID)
			if !c.check(retryAfter, status) || address != "http://odd.example.org/feed" {
				t.Fatalf("retry_after=%d status=%q address=%q", retryAfter, status, address)
			}
		})
	}
}

func TestPoliteFetchSchemaAndAtomicity(t *testing.T) {
	s := testStore(t)
	f := testSource(t, s, 2, "atomic", false)
	for _, q := range []string{"UPDATE feeds SET gone=2", "UPDATE feeds SET retry_after=-1", "UPDATE feeds SET moved_count=101", "UPDATE feeds SET moved_to=?"} {
		if _, err := s.DB.Exec(q, strings.Repeat("a", 2049)); err == nil {
			t.Fatal("invalid fetch state accepted:", q)
		}
	}
	if _, err := s.DB.Exec(`UPDATE feeds SET moved_to='https://moved.example.org/feed',moved_count=? WHERE id=?`, movedChecks-1, f.ID); err != nil {
		t.Fatal(err)
	}
	// A failure while moving the address rolls back the whole fetch.
	if _, err := s.DB.Exec(`CREATE TRIGGER fail_move BEFORE UPDATE OF url ON feeds BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	var beforeChecked int64
	if err := s.DB.QueryRow(`SELECT checked FROM feeds WHERE id=?`, f.ID).Scan(&beforeChecked); err != nil {
		t.Fatal(err)
	}
	err := s.ApplyFetch(t.Context(), f, FetchResult{MovedTo: "https://moved.example.org/feed", Feed: ParsedFeed{Title: "Moved", Entries: []Entry{{Key: "brand-new", Title: "New", URL: "https://example.org/new", Published: time.Now().Unix()}}}})
	if err == nil {
		t.Fatal("failed move accepted")
	}
	var stories int
	var checked int64
	if err := s.DB.QueryRow(`SELECT (SELECT count(*) FROM entries WHERE key='brand-new'),checked FROM feeds WHERE id=?`, f.ID).Scan(&stories, &checked); err != nil {
		t.Fatal(err)
	}
	if stories != 0 || checked != beforeChecked {
		t.Fatal("a failed move left part of the fetch behind")
	}
}
