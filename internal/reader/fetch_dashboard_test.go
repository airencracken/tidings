// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// feedWith is an RSS feed of n fresh stories named after prefix, plus the
// given raw items.
func feedWith(prefix string, n int, extra ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><rss version="2.0"><channel><title>Checks</title>`)
	for i := range n {
		fmt.Fprintf(&b, `<item><title>%s story %d</title><link>https://example.org/%s/%d</link><pubDate>%s</pubDate></item>`,
			prefix, i, prefix, i, time.Now().Add(-time.Duration(i)*time.Hour).UTC().Format(time.RFC1123Z))
	}
	for _, item := range extra {
		b.WriteString(item)
	}
	b.WriteString(`</channel></rss>`)
	return b.String()
}

// serve makes the harness's publisher answer every request with status
// and body.
func serve(h *harness, status int, body string) {
	h.app.Fetcher = &Fetcher{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}}
}

func latestCheck(t *testing.T, s *Store, feed int64) sourceCheck {
	t.Helper()
	checks, err := s.sourceChecks(t.Context(), feed)
	if err != nil || len(checks) == 0 {
		t.Fatalf("no check recorded: %v", err)
	}
	return checks[0]
}

func TestFeedChecksRecordEachRefresh(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "checks", false)
	if _, err := h.store.DB.Exec("UPDATE feeds SET checked=?,poll_interval=21600 WHERE id=?", time.Now().Add(-8*time.Hour).Unix(), f.ID); err != nil {
		t.Fatal(err)
	}

	// Six new items and two Tidings cannot use: every usable item is new.
	serve(h, 200, feedWith("first", 6, `<item><title>No link</title></item>`, `<item><title>Script</title><link>javascript:alert(1)</link></item>`))
	h.app.refreshSource(f, true)
	c := latestCheck(t, h.store, f.ID)
	if c.Outcome != checkNew || c.Status != 200 || c.Items != 6 || c.Added != 6 || c.Skipped != 2 || !c.Gap || c.Bytes == 0 {
		t.Fatalf("first check = %+v", c)
	}
	var next int64
	if err := h.store.DB.QueryRow("SELECT next_check FROM feeds WHERE id=?", f.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	// Without the gap the next check would be about 3h40m away; with it,
	// a quarter of the eight hours since the last check, give or take 10%.
	if wait := time.Until(time.Unix(next, 0)); wait > 2*time.Hour+13*time.Minute || wait < time.Hour+45*time.Minute {
		t.Fatalf("after a possible gap the next check is %v away", wait)
	}

	// The same feed again adds nothing.
	h.app.refreshSource(f, true)
	if c := latestCheck(t, h.store, f.ID); c.Outcome != checkUnchanged || c.Items != 6 || c.Added != 0 || c.Gap {
		t.Fatalf("repeat check = %+v", c)
	}
	// One new story among the old ones is not a gap.
	serve(h, 200, feedWith("first", 6, `<item><title>Late</title><link>https://example.org/late</link></item>`))
	h.app.refreshSource(f, true)
	if c := latestCheck(t, h.store, f.ID); c.Outcome != checkNew || c.Added != 1 || c.Items != 7 || c.Gap {
		t.Fatalf("one new story = %+v", c)
	}
	serve(h, 304, "")
	h.app.refreshSource(f, true)
	if c := latestCheck(t, h.store, f.ID); c.Outcome != checkNotModified || c.Status != 304 || c.Items != 0 || c.Result() != "Not modified" {
		t.Fatalf("not modified = %+v", c)
	}
	serve(h, 503, "busy")
	h.app.refreshSource(f, true)
	if c := latestCheck(t, h.store, f.ID); c.Outcome != checkFailed || c.Status != 503 || c.Result() != "Failed (HTTP 503)" || !strings.Contains(c.Error, "503") {
		t.Fatalf("failure = %+v", c)
	}
	serve(h, 200, "<html>not a feed</html>")
	if _, err := h.store.DB.Exec("UPDATE feeds SET retry_after=0 WHERE id=?", f.ID); err != nil {
		t.Fatal(err)
	}
	h.app.refreshSource(f, true)
	if c := latestCheck(t, h.store, f.ID); c.Outcome != checkFailed || c.Status != 0 || c.Result() != "Failed" || c.Error == "" {
		t.Fatalf("parse failure = %+v", c)
	}
}

func TestFirstFetchIsNeverAGap(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "fresh", false)
	if _, err := h.store.DB.Exec("DELETE FROM entries WHERE feed_id=?; DELETE FROM feed_checks WHERE feed_id=?; UPDATE feeds SET checked=0 WHERE id=?", f.ID, f.ID, f.ID); err != nil {
		t.Fatal(err)
	}
	serve(h, 200, feedWith("fresh", 10))
	h.app.refreshSource(f, true)
	if c := latestCheck(t, h.store, f.ID); c.Added != 10 || c.Gap {
		t.Fatalf("a source's first fetch was called a gap: %+v", c)
	}
}

func TestPossibleGapAndGapDelay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		before       bool
		items, added int
		want         bool
	}{
		{true, 5, 5, true}, {true, 20, 20, true}, {true, 4, 4, false}, {true, 20, 19, false},
		{false, 20, 20, false}, {true, 0, 0, false}, {true, 5, 0, false},
	} {
		if got := possibleGap(tc.before, tc.items, tc.added); got != tc.want {
			t.Errorf("possibleGap(%v,%d,%d) = %v", tc.before, tc.items, tc.added, got)
		}
	}
	for _, tc := range []struct{ delay, since, want time.Duration }{
		{4 * time.Hour, 8 * time.Hour, 2 * time.Hour},
		{time.Hour, 8 * time.Hour, time.Hour},
		{4 * time.Hour, 10 * time.Minute, minPoll},
		{4 * time.Hour, 0, minPoll},
	} {
		if got := gapDelay(tc.delay, tc.since); got != tc.want {
			t.Errorf("gapDelay(%v,%v) = %v, want %v", tc.delay, tc.since, got, tc.want)
		}
	}
}

func TestGapDelayProperty(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(7, 28))
	for range 2000 {
		delay := minPoll + time.Duration(r.Int64N(int64(maxPoll-minPoll)))
		since := time.Duration(r.Int64N(int64(48 * time.Hour)))
		got := gapDelay(delay, since)
		if got < minPoll || got > delay {
			t.Fatalf("gapDelay(%v,%v) = %v, outside [minPoll, delay]", delay, since, got)
		}
	}
}

func TestParseFeedCountsSkippedItems(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		extra   []string
		skipped int
	}{
		"usable":     {nil, 0},
		"no link":    {[]string{`<item><title>x</title></item>`}, 1},
		"script":     {[]string{`<item><title>x</title><link>javascript:alert(1)</link></item>`}, 1},
		"mail":       {[]string{`<item><title>x</title><link>mailto:a@example.org</link></item>`}, 1},
		"guid only":  {[]string{`<item><title>x</title><guid isPermaLink="false">https://example.org/g</guid></item>`}, 1},
		"bad escape": {[]string{`<item><title>x</title><link>https://example.org/%zz</link></item>`}, 1},
	} {
		parsed, err := ParseFeed([]byte(feedWith("p", 2, tc.extra...)), "https://example.org/feed", time.Now())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if parsed.Skipped != tc.skipped || len(parsed.Entries) != 2 {
			t.Errorf("%s: skipped %d of %d, kept %d", name, parsed.Skipped, tc.skipped, len(parsed.Entries))
		}
	}
	many := make([]string, 0, MaxEntries+3)
	for i := range MaxEntries + 3 {
		many = append(many, fmt.Sprintf(`<item><title>%d</title><link>https://example.org/m/%d</link></item>`, i, i))
	}
	parsed, err := ParseFeed([]byte(feedWith("p", 0, many...)), "https://example.org/feed", time.Now())
	if err != nil || len(parsed.Entries) != MaxEntries || parsed.Skipped != 3 {
		t.Fatalf("past the entry limit: kept %d, skipped %d, %v", len(parsed.Entries), parsed.Skipped, err)
	}
}

func TestRecordFeedCheckKeepsTheLastFifty(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := testSource(t, s, 2, "keep", false)
	other := testSource(t, s, 2, "other", false)
	for i := range keptChecks + 15 {
		if err := recordFeedCheck(t.Context(), s.DB, f.ID, feedCheck{At: time.Unix(int64(1000+i), 0), Outcome: checkUnchanged, Items: i}); err != nil {
			t.Fatal(err)
		}
	}
	var n, oldest int
	if err := s.DB.QueryRow("SELECT count(*),min(items) FROM feed_checks WHERE feed_id=?", f.ID).Scan(&n, &oldest); err != nil {
		t.Fatal(err)
	}
	if n != keptChecks || oldest != 15 {
		t.Fatalf("kept %d checks, oldest %d", n, oldest)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM feed_checks WHERE feed_id=?", other.ID).Scan(&n); err != nil || n == 0 {
		t.Fatalf("pruning one source removed another's checks: %d, %v", n, err)
	}
	if _, err := s.DB.Exec("DELETE FROM feeds WHERE id=?", f.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM feed_checks WHERE feed_id=?", f.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a removed source kept %d checks: %v", n, err)
	}
}

func TestRecordFeedCheckAdversarialValues(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := testSource(t, s, 2, "odd", false)
	err := recordFeedCheck(t.Context(), s.DB, f.ID, feedCheck{At: time.Now(), Outcome: checkFailed, Status: 100000, Items: -4, Added: 9, Skipped: -1,
		Bytes: -10, Took: -time.Second, Error: strings.Repeat("<b>long</b> ", 200)})
	if err != nil {
		t.Fatalf("out-of-range values were not clamped: %v", err)
	}
	c := latestCheck(t, s, f.ID)
	if c.Status != 999 || c.Items != 0 || c.Added != 0 || c.Skipped != 0 || c.Bytes != 0 || c.Millis != 0 || len([]rune(c.Error)) > 300 || strings.Contains(c.Error, "<b>") {
		t.Fatalf("stored %+v", c)
	}
	for _, bad := range []string{
		"INSERT INTO feed_checks(feed_id,at,outcome) VALUES(?,1,'maybe')",
		"INSERT INTO feed_checks(feed_id,at,outcome,items,added) VALUES(?,1,'new',2,3)",
		"INSERT INTO feed_checks(feed_id,at,outcome,gap) VALUES(?,1,'new',2)",
		"INSERT INTO feed_checks(feed_id,at,outcome) VALUES(?,0,'new')",
		"INSERT INTO feed_checks(feed_id,at,outcome) VALUES(999999,1,'new')",
	} {
		if _, err := s.DB.Exec(bad, f.ID); err == nil {
			t.Errorf("schema accepted %s", bad)
		}
	}
}

func TestFeedCheckRollsBackWithItsFetch(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := testSource(t, s, 2, "atomic", false)
	before := len(mustChecks(t, s, f.ID))
	tx, err := s.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = recordFeedCheck(t.Context(), tx, f.ID, feedCheck{At: time.Now(), Outcome: checkNew, Items: 1, Added: 1}); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if after := len(mustChecks(t, s, f.ID)); after != before {
		t.Fatalf("a rolled-back fetch left a check: %d then %d", before, after)
	}
}

func mustChecks(t *testing.T, s *Store, feed int64) []sourceCheck {
	t.Helper()
	checks, err := s.sourceChecks(t.Context(), feed)
	if err != nil {
		t.Fatal(err)
	}
	return checks
}

func TestFetchHealth(t *testing.T) {
	t.Parallel()
	now := time.Now()
	checked := now.Add(-time.Hour).Unix()
	recent := now.Add(-24 * time.Hour).Unix()
	for _, tc := range []struct {
		name string
		f    fetchSource
		gone bool
		want int
	}{
		{"healthy", fetchSource{Checked: checked, Newest: recent}, false, healthGood},
		{"gone", fetchSource{Checked: checked, Failures: 2, Gaps: 1}, true, healthStopped},
		{"failing", fetchSource{Checked: checked, Failures: 1, Gaps: 3, Skipped: 1}, false, healthFailing},
		{"gaps", fetchSource{Checked: checked, Gaps: 1, Skipped: 2, FullStories: sourceRefusesFetch}, false, healthMissing},
		{"skips", fetchSource{Checked: checked, Skipped: 1}, false, healthSkipping},
		{"openings", fetchSource{Checked: checked, FullStories: sourceSendsOpenings}, false, healthPartial},
		{"refuses", fetchSource{Checked: checked, FullStories: sourceRefusesFetch}, false, healthPartial},
		{"unchecked", fetchSource{}, false, healthUnchecked},
		{"quiet", fetchSource{Checked: checked, Newest: now.Add(-40 * 24 * time.Hour).Unix()}, false, healthQuiet},
		{"no stories yet is not quiet", fetchSource{Checked: checked}, false, healthGood},
	} {
		level, notes := fetchHealth(tc.f, tc.gone, now)
		if level != tc.want {
			t.Errorf("%s: level %d (%s), want %d", tc.name, level, healthNames[level], tc.want)
		}
		if (level == healthGood) != (len(notes) == 0) {
			t.Errorf("%s: notes %q for level %d", tc.name, notes, level)
		}
		if healthNames[level] == "" {
			t.Errorf("%s: level %d has no name", tc.name, level)
		}
	}
	if (fetchSource{Level: healthPartial}).Attention() != true || (fetchSource{Level: healthQuiet}).Attention() {
		t.Error("attention should cover partial stories and leave quiet sources out")
	}
}

func TestSparklineProperty(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(14, 2))
	for range 500 {
		var days [fetchDays]int
		want := 0
		for i := range days {
			if r.IntN(3) > 0 {
				days[i] = r.IntN(200)
			}
			want += days[i]
		}
		bars, total := sparkline(days, time.Now())
		if total != want || len(bars) != fetchDays {
			t.Fatalf("total %d of %d, %d bars", total, want, len(bars))
		}
		for i, b := range bars {
			var height, y float64
			fmt.Sscanf(b.Height, "%g%%", &height)
			fmt.Sscanf(b.Y, "%g%%", &y)
			if b.Count != days[i] || height < 0 || height > 100 || (days[i] > 0) != (height > 0) || y+height < 99.99 || y+height > 100.01 {
				t.Fatalf("bar %d of %v = %+v", i, days, b)
			}
			if !strings.HasSuffix(b.Label, plural(days[i], "story", "stories")) {
				t.Fatalf("bar label %q", b.Label)
			}
		}
	}
}

func TestFetchingPage(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	good := testSource(t, h.store, 1, "steady", false)
	gap := testSource(t, h.store, 1, "overflowing", false)
	testSource(t, h.store, 1, "zeta", false)
	testSource(t, h.store, 1, "shared", true)
	if _, err := h.store.DB.Exec("UPDATE entries SET published=? WHERE feed_id=?", time.Now().Add(-time.Hour).Unix(), good.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("UPDATE feeds SET failures=2,error='down' WHERE title='zeta'"); err != nil {
		t.Fatal(err)
	}
	if err := recordFeedCheck(t.Context(), h.store.DB, gap.ID, feedCheck{At: time.Now(), Outcome: checkNew, Status: 200, Items: 20, Added: 20, Gap: true}); err != nil {
		t.Fatal(err)
	}
	// Member 2's private sources: one failing, one fine.
	private := testSource(t, h.store, 2, "secretdiary", false)
	testSource(t, h.store, 2, "quietprivate", false)
	if _, err := h.store.DB.Exec("UPDATE feeds SET failures=1 WHERE id=?", private.ID); err != nil {
		t.Fatal(err)
	}
	// A source nobody follows any more is left out.
	gone := testSource(t, h.store, 1, "unfollowed", false)
	if _, err := h.store.DB.Exec("DELETE FROM subscriptions WHERE feed_id=?", gone.ID); err != nil {
		t.Fatal(err)
	}

	got := h.request(1, "GET", "/sources/fetching", nil)
	body := got.Body.String()
	if got.Code != http.StatusOK || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("owner got %d %q", got.Code, got.Header().Get("Cache-Control"))
	}
	failing, overflowing, steady := strings.Index(body, ">zeta<"), strings.Index(body, ">overflowing<"), strings.Index(body, ">steady<")
	if failing < 0 || overflowing < failing || steady < overflowing {
		t.Fatalf("sources are not worst first: failing %d, gap %d, healthy %d", failing, overflowing, steady)
	}
	for _, want := range []string{"<h1>Fetching</h1>", "May miss stories", "Failing", "Healthy", `href="/source/` + fmt.Sprint(good.ID) + `"`, ">shared<",
		"reading-charts.js", "possible gaps this week", "What the health names mean", "Plus 2 private sources other members follow, 1 needing attention."} {
		if !strings.Contains(body, want) {
			t.Errorf("owner's Fetching page lacks %q", want)
		}
	}
	for _, hidden := range []string{"unfollowed", "secretdiary", "quietprivate", "/source/" + fmt.Sprint(private.ID) + `"`} {
		if strings.Contains(body, hidden) {
			t.Errorf("owner's Fetching page shows %q", hidden)
		}
	}

	// A member sees their own sources and the household's, never anyone
	// else's, and no count of others' private sources.
	member := h.request(2, "GET", "/sources/fetching", nil).Body.String()
	for _, want := range []string{">secretdiary<", ">quietprivate<", ">shared<"} {
		if !strings.Contains(member, want) {
			t.Errorf("member's Fetching page lacks %q", want)
		}
	}
	for _, hidden := range []string{">steady<", ">zeta<", ">overflowing<", "private sources other members"} {
		if strings.Contains(member, hidden) {
			t.Errorf("member's Fetching page shows %q", hidden)
		}
	}
	if other := h.request(3, "GET", "/sources/fetching", nil).Body.String(); strings.Contains(other, "secretdiary") || !strings.Contains(other, ">shared<") {
		t.Error("member 3 sees member 2's source, or not the household's")
	}

	attention := h.request(1, "GET", "/sources/fetching?show=attention", nil).Body.String()
	if !strings.Contains(attention, ">overflowing<") || strings.Contains(attention, ">steady<") || !strings.Contains(attention, `aria-current="page">Needs attention`) {
		t.Fatal("Needs attention did not filter to problem sources")
	}

	if got := h.request(0, "GET", "/sources/fetching", nil); got.Code == http.StatusOK || strings.Contains(got.Body.String(), "steady") {
		t.Errorf("a visitor reached Fetching: %d", got.Code)
	}
	for _, query := range []string{"show=everything", "show=attention&show=attention", "show=" + url.QueryEscape("<script>")} {
		if got := h.request(1, "GET", "/sources/fetching?"+query, nil); got.Code != http.StatusBadRequest || strings.Contains(got.Body.String(), "<script>") {
			t.Errorf("?%s got %d", query, got.Code)
		}
	}
	if got := h.request(1, "POST", "/sources/fetching", nil); got.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST to Fetching got %d", got.Code)
	}
	for path, who := range map[string]int64{"/admin": 1, "/sources": 2} {
		if !strings.Contains(h.request(who, "GET", path, nil).Body.String(), `href="/sources/fetching"`) {
			t.Errorf("%s does not link to Fetching", path)
		}
	}
}

func TestFetchingTotalsCountPrivateSourcesOnlyForTheOwner(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	mine := testSource(t, s, 1, "mine", false)
	theirs := testSource(t, s, 2, "theirs", false)
	now := time.Now()
	for _, c := range []struct {
		feed  int64
		check feedCheck
	}{
		{mine.ID, feedCheck{At: now, Outcome: checkNew, Items: 3, Added: 3}},
		{theirs.ID, feedCheck{At: now, Outcome: checkNew, Items: 9, Added: 9, Gap: true}},
		{theirs.ID, feedCheck{At: now, Outcome: checkFailed}},
	} {
		if err := recordFeedCheck(t.Context(), s.DB, c.feed, c.check); err != nil {
			t.Fatal(err)
		}
	}
	base := map[int64]int{}
	for _, uid := range []int64{1, 2} {
		d, err := s.fetchDashboard(t.Context(), uid, false, now.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		base[uid] = d.Checks24
	}
	owner, err := s.fetchDashboard(t.Context(), 1, true, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	member, err := s.fetchDashboard(t.Context(), 2, false, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if owner.Followed != 1 || owner.Private != 1 || owner.PrivateAttention != 1 || owner.Gaps7 != 1 || owner.Failed24 != 1 || owner.Added24 < 12 {
		t.Fatalf("owner totals %+v", owner)
	}
	if member.Followed != 1 || member.Private != 0 || member.Sources[0].Title != "theirs" || member.Added24 < 9 || member.Added24 >= owner.Added24 {
		t.Fatalf("member totals %+v", member)
	}
	asMember, err := s.fetchDashboard(t.Context(), 1, false, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if asMember.Private != 0 || asMember.Gaps7 != 0 || asMember.Failed24 != 0 {
		t.Fatalf("a member's totals include others' private sources: %+v", asMember)
	}
}

func TestFetchingPageWithNothingWrong(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	if body := h.request(2, "GET", "/sources/fetching", nil).Body.String(); !strings.Contains(body, "You don’t follow any sources yet.") {
		t.Fatal("no empty state without sources")
	}
	testSource(t, h.store, 2, "fine", false)
	if body := h.request(2, "GET", "/sources/fetching?show=attention", nil).Body.String(); !strings.Contains(body, "No source needs attention.") {
		t.Fatal("no empty state for Needs attention")
	}
}

func TestSourcePageRecentChecks(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "watched", false)
	if err := recordFeedCheck(t.Context(), h.store.DB, f.ID, feedCheck{At: time.Now(), Outcome: checkNew, Status: 200, Items: 8, Added: 8, Gap: true, Skipped: 2, Bytes: 4096, Took: 120 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if err := recordFeedCheck(t.Context(), h.store.DB, f.ID, failedCheck(&publisherError{Status: 403}, time.Second, time.Now())); err != nil {
		t.Fatal(err)
	}
	path := "/source/" + fmt.Sprint(f.ID)
	follower := h.request(2, "GET", path, nil).Body.String()
	for _, want := range []string{"Recent checks", "Failed (HTTP 403)", "8 new stories", "Every item was new; some may have been missed.", "2 without a usable link", "4 KiB", "120 ms"} {
		if !strings.Contains(follower, want) {
			t.Errorf("source page lacks %q", want)
		}
	}
	if strings.Index(follower, "Failed (HTTP 403)") > strings.Index(follower, "8 new stories") {
		t.Error("checks are not newest first")
	}
	if !strings.Contains(follower, `href="/sources/fetching"`) {
		t.Error("the source page does not link to Fetching")
	}
	// Someone who does not follow it, the owner included, cannot open a
	// member's private source page at all.
	for _, uid := range []int64{1, 3} {
		if strings.Contains(h.request(uid, "GET", path, nil).Body.String(), "Recent checks") {
			t.Errorf("user %d sees a private source's checks", uid)
		}
	}
	// A story saved before unfollowing keeps the source's page open;
	// the checks stay with followers.
	var story int64
	if err := h.store.DB.QueryRow("SELECT id FROM entries WHERE feed_id=? LIMIT 1", f.ID).Scan(&story); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("INSERT INTO subscriptions(user_id,feed_id) VALUES(3,?)", f.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetState(t.Context(), 3, story, "saved", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("DELETE FROM subscriptions WHERE user_id=3 AND feed_id=?", f.ID); err != nil {
		t.Fatal(err)
	}
	if saver := h.request(3, "GET", path, nil); saver.Code != http.StatusOK || strings.Contains(saver.Body.String(), "Recent checks") {
		t.Errorf("a member who only saved a story got %d, or sees the checks", saver.Code)
	}
	shared := testSource(t, h.store, 1, "householdfeed", true)
	if !strings.Contains(h.request(3, "GET", "/source/"+fmt.Sprint(shared.ID)+"?scope=household", nil).Body.String(), "Recent checks") {
		t.Error("a household source's checks are hidden from members")
	}
}

func TestFeedChecksMigration(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	if _, err := s.DB.Exec("DROP TABLE catalog_profile_stories; DROP TABLE catalog_profiles; ALTER TABLE instance_options DROP COLUMN catalog_refresh; DROP TABLE feed_checks; PRAGMA user_version=27"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var n int
	if err := upgraded.DB.QueryRow("SELECT count(*) FROM sqlite_master WHERE type IN ('table','index') AND name IN ('feed_checks','feed_checks_recent')").Scan(&n); err != nil || n != 2 {
		t.Fatalf("upgrade created %d of the table and index: %v", n, err)
	}
}

func TestFailedCheck(t *testing.T) {
	t.Parallel()
	now := time.Now()
	if c := failedCheck(fmt.Errorf("wrapped: %w", &publisherError{Status: 451}), time.Second, now); c.Status != 451 || c.Outcome != checkFailed || c.Took != time.Second || !c.At.Equal(now) {
		t.Fatalf("%+v", c)
	}
	if c := failedCheck(errors.New("dial tcp: no route"), 0, now); c.Status != 0 || c.Error != "dial tcp: no route" {
		t.Fatalf("%+v", c)
	}
}
