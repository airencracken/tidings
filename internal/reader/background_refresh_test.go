package reader

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/quick"
	"time"
)

// notModified answers every fetch with 304 and records the address.
func notModified(mu *sync.Mutex, order *[]string, also func(*http.Request)) *Fetcher {
	return &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		*order = append(*order, r.URL.String())
		mu.Unlock()
		if also != nil {
			also(r)
		}
		return &http.Response{StatusCode: 304, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}}
}

// A reader's Refresh pressed during a scheduled run goes next, even when
// the minute tick has queued another scheduled run each time one ends.
func TestReaderRefreshGoesBeforeQueuedScheduledRun(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	mine := testSource(t, h.store, 2, "mine", false)
	var busy []Feed
	for i := range 5 {
		busy = append(busy, testSource(t, h.store, 1, fmt.Sprintf("busy%d", i), false))
	}
	if _, err := h.store.DB.Exec("UPDATE feeds SET checked=0,next_check=?", time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("UPDATE feeds SET next_check=0 WHERE id=?", busy[0].ID); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []string
	pressed := false
	h.app.Fetcher = notModified(&mu, &order, func(r *http.Request) {
		for i, f := range busy {
			if f.URL != r.URL.String() {
				continue
			}
			if !pressed {
				pressed = true
				h.app.StartRefresh(2, false)
			}
			if i+1 < len(busy) {
				if _, err := h.store.DB.Exec("UPDATE feeds SET next_check=0 WHERE id=?", busy[i+1].ID); err != nil {
					t.Error(err)
				}
				h.app.StartRefresh(0, true)
			}
		}
	})
	h.app.StartRefresh(0, true)
	h.app.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(order) < 2 || order[0] != busy[0].URL || order[1] != mine.URL {
		t.Fatalf("reader's source should follow the running scheduled run: %v", order)
	}
	// The scheduled runs still all happen afterwards.
	for _, f := range busy {
		if !slices.Contains(order, f.URL) {
			t.Fatalf("scheduled run for %s never ran: %v", f.URL, order)
		}
	}
}

// An owner's forced run covers every source, so it goes before waiting
// reader requests and replaces them.
func TestForcedRunGoesFirstAndCoversWaitingRequests(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	mine := testSource(t, h.store, 2, "mine", false)
	other := testSource(t, h.store, 3, "other", false)
	var mu sync.Mutex
	var order []string
	// Checked an hour ago, so a reader's own request would fetch too.
	if _, err := h.store.DB.Exec("UPDATE feeds SET checked=?", time.Now().Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	h.app.Fetcher = notModified(&mu, &order, nil)
	h.app.refreshMu.Lock()
	h.app.refreshPending = map[int64]bool{2: true, 3: true}
	h.app.refreshAll, h.app.refreshForce = true, true
	h.app.refreshMu.Unlock()
	h.app.StartRefresh(2, false) // starts the worker; the forced run covers it
	h.app.Wait()
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(order)
	want := []string{mine.URL, other.URL}
	slices.Sort(want)
	if !slices.Equal(order, want) {
		t.Fatalf("forced run should fetch each source once: %v", order)
	}
}

// blockedRun starts a refresh whose first fetch waits until release is
// closed, and returns once that fetch has begun.
func blockedRun(t *testing.T, h *harness, start func()) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	started := make(chan struct{}, 16)
	var once sync.Once
	h.app.Fetcher = &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		started <- struct{}{}
		<-gate
		return &http.Response{StatusCode: 304, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}}
	release = func() { once.Do(func() { close(gate) }); h.app.Wait() }
	t.Cleanup(release)
	start()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("refresh never fetched")
	}
	return release
}

func fetchStatusJSON(t *testing.T, h *harness, uid int64) fetchOverview {
	t.Helper()
	w := h.request(uid, "GET", "/api/v1/fetch-status", nil)
	if w.Code != 200 {
		t.Fatalf("fetch status %d: %s", w.Code, w.Body)
	}
	var out fetchOverview
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// A scheduled run checks due sources, whoever follows them, so it does not
// tell every reader their sources are queued or fetching.
func TestScheduledRunIsNotReportedAsReadersFetch(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	testSource(t, h.store, 2, "mine", false)
	other := testSource(t, h.store, 3, "other", false)
	if _, err := h.store.DB.Exec("UPDATE feeds SET checked=?,next_check=CASE id WHEN ? THEN 0 ELSE ? END", time.Now().Add(-time.Hour).Unix(), other.ID, time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	release := blockedRun(t, h, func() { h.app.StartRefresh(0, true) })
	h.app.StartRefresh(0, true) // the next minute's run waits
	status := h.app.RefreshStatus(2)
	if status.Running || status.Queued || status.Requested {
		t.Fatalf("scheduled run reported to a reader: %+v", status)
	}
	if got := fetchStatusJSON(t, h, 2); got.State == "queued" || got.State == "fetching" {
		t.Fatalf("fetch status during a scheduled run = %+v", got)
	}
	if strings.Contains(h.request(2, "GET", "/", nil).Body.String(), "data-fetch-status") {
		t.Fatal("a scheduled run interrupted the reading table")
	}
	// The reader's own request is queued and says so.
	h.app.StartRefresh(2, false)
	status = h.app.RefreshStatus(2)
	if !status.Queued || !status.Requested || status.Running {
		t.Fatalf("reader's waiting request = %+v", status)
	}
	if got := fetchStatusJSON(t, h, 2); got.State != "queued" {
		t.Fatalf("fetch status with a waiting request = %+v", got)
	}
	if status := h.app.RefreshStatus(3); status.Queued || status.Running {
		t.Fatalf("another reader sees this reader's request: %+v", status)
	}
	release()
}

func TestReadersOwnRunAndForcedRunAreReported(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	testSource(t, h.store, 2, "mine", false)
	testSource(t, h.store, 3, "other", false)
	if _, err := h.store.DB.Exec("UPDATE feeds SET checked=?", time.Now().Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	release := blockedRun(t, h, func() { h.app.StartRefresh(2, false) })
	if status := h.app.RefreshStatus(2); !status.Running || !status.Requested || status.Queued {
		t.Fatalf("reader's own running fetch = %+v", status)
	}
	if got := fetchStatusJSON(t, h, 2); got.State != "fetching" {
		t.Fatalf("fetch status during own fetch = %+v", got)
	}
	if status := h.app.RefreshStatus(3); status.Running || status.Queued {
		t.Fatalf("another reader sees this reader's fetch: %+v", status)
	}
	// A forced run waiting behind it is queued for everyone.
	h.app.startRefresh(0, true, true)
	if status := h.app.RefreshStatus(3); !status.Queued || status.Running || status.Requested {
		t.Fatalf("queued forced run = %+v", status)
	}
	release()

	release = blockedRun(t, h, func() { h.app.startRefresh(0, true, true) })
	for _, uid := range []int64{2, 3} {
		if status := h.app.RefreshStatus(uid); !status.Running || status.Requested {
			t.Fatalf("forced run for reader %d = %+v", uid, status)
		}
	}
	if status := h.app.RefreshStatus(0); status.Running || status.Queued {
		t.Fatalf("no reader: %+v", status)
	}
	release()
}

// A random interleaving of requests never loses a reader's request: every
// reader who asked has their source fetched by the time the worker stops.
func TestRefreshQueueServesEveryReaderProperty(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feeds := map[int64]Feed{2: testSource(t, h.store, 2, "two", false), 3: testSource(t, h.store, 3, "three", false)}
	check := func(seed uint64) bool {
		if _, err := h.store.DB.Exec("UPDATE feeds SET checked=0,next_check=?", time.Now().Add(time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
		r := rand.New(rand.NewPCG(seed, 1))
		var mu sync.Mutex
		var order []string
		asked := map[int64]bool{}
		steps := 0
		h.app.Fetcher = notModified(&mu, &order, func(*http.Request) {
			if steps > 6 {
				return
			}
			steps++
			switch r.IntN(4) {
			case 0, 1:
				uid := int64(2 + r.IntN(2))
				asked[uid] = true
				h.app.StartRefresh(uid, false)
			case 2:
				h.app.StartRefresh(0, true)
			}
		})
		asked[2] = true
		h.app.StartRefresh(2, false)
		h.app.Wait()
		mu.Lock()
		defer mu.Unlock()
		for uid := range asked {
			if !slices.Contains(order, feeds[uid].URL) {
				return false
			}
		}
		return true
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 30}); err != nil {
		t.Fatal(err)
	}
}

func setFeed(t *testing.T, s *Store, id int64, set string, args ...any) {
	t.Helper()
	if _, err := s.DB.Exec("UPDATE feeds SET "+set+" WHERE id=?", append(args, id)...); err != nil {
		t.Fatal(err)
	}
}

// The next automatic check skips feeds the publisher called gone, which
// scheduled runs never check, and honors a publisher's Retry-After.
func TestNextAutomaticCheckSkipsGoneFeeds(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	ctx := context.Background()
	now := time.Now()
	gone := testSource(t, h.store, 2, "gone", false)
	healthy := testSource(t, h.store, 2, "healthy", false)
	if err := h.store.recordFetchFailure(ctx, gone.ID, &publisherError{Status: http.StatusGone}, now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	setFeed(t, h.store, healthy.ID, "checked=?,next_check=?,retry_after=0", now.Add(-time.Hour).Unix(), now.Add(2*time.Hour).Unix())
	summary, err := h.store.fetchSummaryAt(ctx, 2, now)
	if err != nil {
		t.Fatal(err)
	}
	if summary.NextCheck != now.Add(2*time.Hour).Unix() || summary.Checkable != 1 || summary.Sources != 2 {
		t.Fatalf("summary with a gone feed = %+v", summary)
	}
	// Retry-After later than next_check wins.
	setFeed(t, h.store, healthy.ID, "retry_after=?", now.Add(3*time.Hour).Unix())
	if summary, _ = h.store.fetchSummaryAt(ctx, 2, now); summary.NextCheck != now.Add(3*time.Hour).Unix() {
		t.Fatalf("Retry-After ignored: %+v", summary)
	}
	// A time more than a day ahead is due now, so the source's cooldown
	// after its last check is the soonest.
	setFeed(t, h.store, healthy.ID, "retry_after=0,next_check=?", now.AddDate(1, 0, 0).Unix())
	if summary, _ = h.store.fetchSummaryAt(ctx, 2, now); summary.NextCheck != now.Add(-time.Hour).Unix()+300 {
		t.Fatalf("time a year ahead shown as next: %+v", summary)
	}
	// The reader-facing line never names a past time: due sources are
	// checked at the next minute tick.
	tick := now.Add(40 * time.Second)
	h.app.refreshMu.Lock()
	h.app.refreshNextCheck = tick
	h.app.refreshMu.Unlock()
	over, err := h.app.fetchOverview(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Next automatic check at " + tick.UTC().Format("15:04"); !strings.HasPrefix(over.NextCheck, want) {
		t.Fatalf("next check line = %q, want %q", over.NextCheck, want)
	}
	// With only gone feeds left nothing is checked automatically.
	setFeed(t, h.store, healthy.ID, "gone=1")
	if summary, _ = h.store.fetchSummaryAt(ctx, 2, now); summary.Checkable != 0 || summary.NextCheck != 0 {
		t.Fatalf("all gone: %+v", summary)
	}
	if over, _ = h.app.fetchOverview(ctx, 2); over.NextCheck != "" {
		t.Fatalf("all gone still promises a check: %q", over.NextCheck)
	}
}

// Each page that lists a source's next check says a gone feed will not be
// checked again instead of naming a time that has passed.
func TestGoneFeedPagesSayItIsNotCheckedAgain(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	gone := testSource(t, h.store, 2, "gone", false)
	live := testSource(t, h.store, 2, "live", false)
	if err := h.store.recordFetchFailure(context.Background(), gone.ID, &publisherError{Status: http.StatusGone}, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	setFeed(t, h.store, live.ID, "next_check=?", time.Now().Add(2*time.Hour).Unix())
	const note = "Not checked again until the host refreshes all sources"
	source := h.request(2, "GET", fmt.Sprintf("/source/%d", gone.ID), nil).Body.String()
	if !strings.Contains(source, note) || strings.Contains(source, "Next check") {
		t.Fatalf("source page for a gone feed:\n%s", source)
	}
	if page := h.request(2, "GET", fmt.Sprintf("/source/%d", live.ID), nil).Body.String(); strings.Contains(page, note) || !strings.Contains(page, "Next check") {
		t.Fatal("source page for a live feed lost its next check")
	}
	sources := h.request(2, "GET", "/sources", nil).Body.String()
	goneRow := sources[strings.Index(sources, fmt.Sprintf(`id="source-%d"`, gone.ID)):]
	goneRow = goneRow[:strings.Index(goneRow, "</article>")]
	liveRow := sources[strings.Index(sources, fmt.Sprintf(`id="source-%d"`, live.ID)):]
	liveRow = liveRow[:strings.Index(liveRow, "</article>")]
	if !strings.Contains(goneRow, note) || strings.Contains(goneRow, "Next check") || strings.Contains(liveRow, note) || !strings.Contains(liveRow, "Next check") {
		t.Fatalf("sources rows:\n%s\n%s", goneRow, liveRow)
	}
	fetching := h.request(2, "GET", "/sources/fetching", nil).Body.String()
	if strings.Count(fetching, note) != 1 || strings.Count(fetching, `<span class="fetch-note">Next `) != 1 {
		t.Fatalf("fetching page:\n%s", fetching)
	}
	// The private flag never reaches the API.
	export := h.request(2, "GET", "/api/v1/export", nil).Body.String()
	if strings.Contains(strings.ToLower(export), `"gone":`) {
		t.Fatal("export names gone feeds")
	}
}

func TestRefreshAllowed(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	u := now.Unix()
	year := now.AddDate(1, 0, 0).Unix()
	hour := int64(3600)
	for _, tc := range []struct {
		name                 string
		checked, next, retry int64
		failures             int
		gone, force, want    bool
	}{
		{"due", u - hour, u - 60, 0, 0, false, false, true},
		{"just checked", u - 60, u + hour, 0, 0, false, false, false},
		{"checked a little ahead", u + 60, u + hour, 0, 0, false, false, false},
		{"checked far ahead", year, year, 0, 0, false, false, true},
		{"checked an hour ahead", u + hour, u + hour, 0, 0, false, false, true},
		{"retry after", u - hour, 0, u + hour, 0, false, true, false},
		{"retry after a year ahead", u - hour, 0, year, 0, false, false, true},
		{"retry after at the limit", u - hour, 0, u + int64(maxPoll/time.Second), 0, false, true, false},
		{"backing off", u - hour, u + hour, 0, 2, false, false, false},
		{"backoff a year ahead", u - hour, year, 0, 2, false, false, true},
		{"backoff forced", u - hour, u + hour, 0, 2, false, true, true},
		{"gone", u - hour, 0, 0, 1, true, false, false},
		{"gone forced", u - hour, 0, 0, 1, true, true, true},
		{"cooldown forced", u, u, 0, 0, false, true, true},
		{"never checked", 0, 0, 0, 0, false, false, true},
		{"cooldown edge", u - 300, u, 0, 0, false, false, true},
		{"negative times", -1 << 40, -1 << 40, -1 << 40, 0, false, false, true},
		{"huge times", 1 << 62, 1 << 62, 1 << 62, 3, false, false, true},
	} {
		if got := refreshAllowed(now, tc.checked, tc.next, tc.retry, tc.failures, tc.gone, tc.force); got != tc.want {
			t.Errorf("%s: refreshAllowed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Whatever was stored, times more than maxPoll ahead never hold back a
// source that is not gone, and a forced refresh is held back only by a
// believable Retry-After.
func TestRefreshAllowedFarFutureProperty(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	limit := now.Add(maxPoll).Unix()
	check := func(checked, next, retry int64, failures uint8, force bool) bool {
		far := func(v int64) int64 {
			if v < 0 {
				v = -v
			}
			return limit + 1 + v%(1<<40)
		}
		if !refreshAllowed(now, far(checked), far(next), far(retry), int(failures), false, force) {
			return false
		}
		believable := retry > now.Unix() && retry <= limit
		return refreshAllowed(now, checked, next, retry, int(failures), true, true) == !believable
	}
	if err := quick.Check(check, nil); err != nil {
		t.Fatal(err)
	}
}

// Timestamps written while the clock ran ahead do not stop checks: the
// scheduled run and a reader's Refresh both check the source.
func TestFutureTimestampsDoNotStopChecks(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "ahead", false)
	ahead := time.Now().AddDate(1, 0, 0).Unix()
	for _, run := range []struct {
		name  string
		start func()
	}{{"scheduled", func() { h.app.StartRefresh(0, true) }}, {"reader", func() { h.app.StartRefresh(2, false) }}} {
		setFeed(t, h.store, f.ID, "checked=?,next_check=?,retry_after=?,failures=1", ahead, ahead, ahead)
		var mu sync.Mutex
		var order []string
		h.app.Fetcher = notModified(&mu, &order, nil)
		run.start()
		h.app.Wait()
		if len(order) != 1 {
			t.Fatalf("%s run fetched %v", run.name, order)
		}
		var checked int64
		if err := h.store.DB.QueryRow("SELECT checked FROM feeds WHERE id=?", f.ID).Scan(&checked); err != nil {
			t.Fatal(err)
		}
		if checked > time.Now().Unix() {
			t.Fatalf("%s run left checked ahead", run.name)
		}
	}
}

func TestScheduledQueryTreatsFarFutureAsDue(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now()
	day := int64(maxPoll / time.Second)
	cases := []struct {
		name        string
		next, retry int64
		gone        bool
		due         bool
	}{
		{"due", now.Unix() - 60, 0, false, true},
		{"later today", now.Unix() + 3600, 0, false, false},
		{"at the limit", now.Unix() + day, 0, false, false},
		{"a year ahead", now.AddDate(1, 0, 0).Unix(), 0, false, true},
		{"retry later today", now.Unix() - 60, now.Unix() + 3600, false, false},
		{"retry a year ahead", now.Unix() - 60, now.AddDate(1, 0, 0).Unix(), false, true},
		{"gone and a year ahead", now.AddDate(1, 0, 0).Unix(), 0, true, false},
	}
	ids := map[int64]string{}
	for _, tc := range cases {
		f := testSource(t, s, 2, strings.ReplaceAll(tc.name, " ", "-"), false)
		ids[f.ID] = tc.name
		setFeed(t, s, f.ID, "next_check=?,retry_after=?,gone=?", tc.next, tc.retry, tc.gone)
	}
	feeds, err := refreshFeeds(context.Background(), s.DB, 0, true, false, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range feeds {
		got = append(got, ids[f.ID])
	}
	// Stuck sources count as most overdue and come first.
	want := []string{"a year ahead", "due", "retry a year ahead"}
	if !slices.Equal(got, want) {
		t.Fatalf("scheduled run lists %q, want %q", got, want)
	}
}

func TestStoryAddressAndDistinctStories(t *testing.T) {
	t.Parallel()
	same := []string{
		"https://Example.org/s/1", "http://example.org/s/1", "https://example.org/s/1?utm_source=x",
		" https://EXAMPLE.ORG/s/1 ", "HTTPS://example.org/s/1",
	}
	for _, u := range same {
		if got := storyAddress(u); got != storyAddress(same[0]) {
			t.Errorf("storyAddress(%q) = %q, want %q", u, got, storyAddress(same[0]))
		}
	}
	for _, pair := range [][2]string{
		{"https://example.org/S/1", "https://example.org/s/1"},
		{"https://example.org/s/1?id=2", "https://example.org/s/1?id=3"},
		{"https://example.org/s/1", "https://example.com/s/1"},
	} {
		if storyAddress(pair[0]) == storyAddress(pair[1]) {
			t.Errorf("%q and %q should differ", pair[0], pair[1])
		}
	}
	for _, u := range []string{"", "   ", "\t\n"} {
		if storyAddress(u) != "" {
			t.Errorf("empty link %q has an address", u)
		}
	}
	for _, u := range []string{"javascript:alert(1)", "%zz://bad", "https://", "http://[::1", "mailto:a@b", strings.Repeat("x", 10000)} {
		_ = storyAddress(u) // never panics
	}
	if n := distinctStories(append(same, "", "", "https://example.org/s/2")); n != 4 {
		t.Fatalf("distinctStories = %d, want 4 (one story, two without links, one more)", n)
	}
	if distinctStories(nil) != 0 {
		t.Fatal("no stories counted")
	}
}

// distinctStories never exceeds the number of links, ignores order and
// does not change when every link is listed twice.
func TestDistinctStoriesProperty(t *testing.T) {
	t.Parallel()
	check := func(ids []uint8, seed uint64) bool {
		var links []string
		for _, id := range ids {
			switch id % 4 {
			case 0:
				links = append(links, "")
			case 1:
				links = append(links, fmt.Sprintf("http://example.org/%d", id%16))
			default:
				links = append(links, fmt.Sprintf("https://example.org/%d?utm_medium=%d", id%16, id))
			}
		}
		n := distinctStories(links)
		shuffled := slices.Clone(links)
		rand.New(rand.NewPCG(seed, 2)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		var doubled []string
		for _, l := range links {
			if l != "" {
				doubled = append(doubled, l, l)
			} else {
				doubled = append(doubled, l)
			}
		}
		return n <= len(links) && n == distinctStories(shuffled) && n == distinctStories(doubled)
	}
	if err := quick.Check(check, nil); err != nil {
		t.Fatal(err)
	}
}

func churnFeed(round, n int) string {
	var items strings.Builder
	for i := range n {
		fmt.Fprintf(&items, `<item><title>Story %d</title><link>https://example.org/s%d?utm_campaign=r%d</link><guid>%d-%d</guid><pubDate>%s</pubDate></item>`,
			i, i, round, round, i, time.Now().Add(-time.Duration(i)*24*time.Hour).UTC().Format(time.RFC1123Z))
	}
	return `<rss version="2.0"><channel><title>c</title>` + items.String() + `</channel></rss>`
}

// A feed whose guids change on every fetch, with the same stories, is not
// a gap each time and is not checked at the five-minute floor.
func TestRekeyedStoriesAreNotAGap(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "churn", false)
	for round := range 4 {
		setFeed(t, h.store, f.ID, "checked=?", time.Now().Add(-30*time.Minute).Unix())
		serve(h, 200, churnFeed(round, 10))
		h.app.refreshSource(f, true)
		c := latestCheck(t, h.store, f.ID)
		if round > 0 && c.Gap {
			t.Fatalf("round %d: re-keyed stories called a gap: %+v", round, c)
		}
	}
	var next int64
	if err := h.store.DB.QueryRow("SELECT next_check FROM feeds WHERE id=?", f.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if wait := time.Until(time.Unix(next, 0)); wait < time.Hour {
		t.Fatalf("same ten stories with churning guids: next check in %s", wait.Round(time.Second))
	}
	// Genuinely new stories alongside re-keyed ones are counted, and a feed
	// of only new stories is still a possible gap.
	setFeed(t, h.store, f.ID, "checked=?", time.Now().Add(-30*time.Minute).Unix())
	serve(h, 200, feedWith("brand-new", 6))
	h.app.refreshSource(f, true)
	if c := latestCheck(t, h.store, f.ID); !c.Gap || c.Added != 6 {
		t.Fatalf("six new stories = %+v", c)
	}
}

// Stories listed twice in one fetch under different keys count once.
func TestFreshStoriesCountsDuplicatesInOneFetchOnce(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := testSource(t, s, 2, "dupes", false)
	added := []followCandidate{{id: 1001, url: "https://example.org/a"}, {id: 1002, url: "http://EXAMPLE.org/a?utm_source=x"}, {id: 1003, url: ""}, {id: 1004, url: ""}, {id: 1005, url: f.URL + "/story"}}
	n, err := freshStories(context.Background(), s.DB, f.ID, added)
	if err != nil {
		t.Fatal(err)
	}
	// a once, both link-less stories, and not the already stored story.
	if n != 3 {
		t.Fatalf("freshStories = %d, want 3", n)
	}
	if n, err = freshStories(context.Background(), s.DB, f.ID, nil); n != 0 || err != nil {
		t.Fatalf("no stories: %d %v", n, err)
	}
}

// The posting rate counts stories, not keys: a feed that stored each story
// under four keys is checked as often as its real rate calls for.
func TestPostingRateCountsStoriesNotKeys(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := testSource(t, s, 2, "rate", false)
	now := time.Now()
	for story := range 50 {
		for key := range 4 {
			if _, err := s.DB.Exec("INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(?,?,?,?,'',?)", f.ID, fmt.Sprintf("k%d-%d", story, key), "t",
				fmt.Sprintf("https://example.org/p/%d?utm_source=%d", story, key), now.Add(-time.Duration(story)*time.Hour).Unix()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.ApplyFetch(context.Background(), f, FetchResult{Unchanged: true}); err != nil {
		t.Fatal(err)
	}
	var next int64
	if err := s.DB.QueryRow("SELECT next_check FROM feeds WHERE id=?", f.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	// 51 stories in two weeks: about every 1h39m, give or take 10%.
	want, _ := postingDelay(51)
	if wait := time.Until(time.Unix(next, 0)); wait < want*85/100 || wait > want*115/100 {
		t.Fatalf("next check in %s, want about %s", wait.Round(time.Minute), want.Round(time.Minute))
	}
}

// A possible gap on a source that posts often still checks it again
// within a quarter of the time since the last check, sooner than its
// posting rate alone would.
func TestGapShortensActiveSourceWait(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "active", false)
	setFeed(t, h.store, f.ID, "checked=?", time.Now().Add(-2*time.Hour).Unix())
	serve(h, 200, feedWith("active", 6))
	h.app.refreshSource(f, true)
	if c := latestCheck(t, h.store, f.ID); !c.Gap {
		t.Fatalf("all-new check not a gap: %+v", c)
	}
	var next int64
	if err := h.store.DB.QueryRow("SELECT next_check FROM feeds WHERE id=?", f.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	// The posting rate alone says two hours; the gap says 30 minutes.
	if wait := time.Until(time.Unix(next, 0)); wait < 25*time.Minute || wait > 35*time.Minute {
		t.Fatalf("after a gap on an active source the next check is %s away", wait.Round(time.Second))
	}
}

// A failure late in the fetch's transaction leaves no stories, check or
// schedule change behind.
func TestApplyFetchWithRekeyedStoriesIsAtomic(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := testSource(t, s, 2, "atomic", false)
	var before, checks int
	var next int64
	s.DB.QueryRow("SELECT count(*) FROM entries WHERE feed_id=?", f.ID).Scan(&before)
	s.DB.QueryRow("SELECT count(*) FROM feed_checks WHERE feed_id=?", f.ID).Scan(&checks)
	s.DB.QueryRow("SELECT next_check FROM feeds WHERE id=?", f.ID).Scan(&next)
	if _, err := s.DB.Exec(`CREATE TRIGGER fail_schedule BEFORE UPDATE OF next_check ON feeds BEGIN SELECT RAISE(ABORT,'schedule write failed'); END`); err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseFeed([]byte(churnFeed(9, 8)), f.URL, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyFetch(context.Background(), f, FetchResult{Feed: parsed}); err == nil {
		t.Fatal("failed schedule write reported success")
	}
	var after, checksAfter int
	var nextAfter int64
	s.DB.QueryRow("SELECT count(*) FROM entries WHERE feed_id=?", f.ID).Scan(&after)
	s.DB.QueryRow("SELECT count(*) FROM feed_checks WHERE feed_id=?", f.ID).Scan(&checksAfter)
	s.DB.QueryRow("SELECT next_check FROM feeds WHERE id=?", f.ID).Scan(&nextAfter)
	if after != before || checksAfter != checks || nextAfter != next {
		t.Fatalf("partial write: entries %d->%d, checks %d->%d, next %d->%d", before, after, checks, checksAfter, next, nextAfter)
	}
}
