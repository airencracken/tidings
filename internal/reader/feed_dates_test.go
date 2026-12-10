// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func TestFeedDateReadsPublisherForms(t *testing.T) {
	want := time.Date(2006, 1, 2, 15, 4, 5, 0, time.UTC)
	for raw, expected := range map[string]time.Time{
		"Mon, 02 Jan 2006 15:04:05 +0000":     want,
		"Mon, 2 Jan 2006 15:04:05 GMT":        want,
		"Mon, 02 Jan 2006 15:04:05 UT":        want,
		"2 Jan 2006 15:04:05 +0000":           want,
		"  Mon,  2 Jan 2006   15:04:05 GMT  ": want,
		"Monday, 02-Jan-06 15:04:05 GMT":      want,
		"Mon, 02 Jan 06 15:04:05 GMT":         want,
		"Mon, 2 January 2006 15:04:05 GMT":    want,
		"Mon, 02 Jan 2006 10:04:05 EST":       want,
		"Mon, 02 Jan 2006 07:04:05 PST":       want,
		"Mon, 02 Jan 2006 16:04:05 +0100":     want,
		"mon, 02 jan 2006 15:04:05 gmt":       want,
		"2006-01-02T15:04:05Z":                want,
		"2006-01-02T15:04:05+00:00":           want,
		"2006-01-02T16:04:05.000+0100":        want,
		"2006-01-02T15:04:05":                 want,
		"2006-01-02 15:04:05":                 want,
		"Mon, 02 Jan 2006 15:04 +0000":        want.Truncate(time.Minute),
		"2006-01-02T15:04Z":                   want.Truncate(time.Minute),
		"2006-01-02":                          time.Date(2006, 1, 2, 0, 0, 0, 0, time.UTC),
	} {
		got, ok := feedDate(raw)
		if !ok || !got.Equal(expected) {
			t.Errorf("%q: got %v %v, want %v", raw, got, ok, expected)
		}
	}
}

func TestFeedDateRefusesNonsense(t *testing.T) {
	for _, raw := range []string{"", "yesterday", "Mon, 32 Jan 2006 15:04:05 GMT", "2006-13-02", "0001-01-01T00:00:00Z", "1969-12-31T23:59:59Z",
		"Mon, 02 Jan 2006 25:04:05 GMT", strings.Repeat("9", 65), "2006-01-02T15:04:05+99:00", "Mon, 02 Jan 2006 15:04:05 XYZT", "\x00\x01", "Mon,", ","} {
		if got, ok := feedDate(raw); ok {
			t.Errorf("%q read as %v", raw, got)
		}
	}
}

// TestFeedDateRoundTrip formats random instants in each layout a publisher
// might use and reads them back.
func TestFeedDateRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 12))
	zones := []*time.Location{time.UTC, time.FixedZone("", -5*3600), time.FixedZone("", 5*3600+1800), time.FixedZone("", 13*3600)}
	layouts := []string{time.RFC1123Z, time.RFC3339, time.RFC3339Nano, "Mon, 2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04:05 -0700", "Monday, 02-Jan-06 15:04:05 -0700"}
	for range 3000 {
		layout := layouts[rng.IntN(len(layouts))]
		limit := int64(4102444800) // 2100
		if layout == "Monday, 02-Jan-06 15:04:05 -0700" {
			limit = 3029529600 // 2066, inside Go's two-digit year window
		}
		instant := time.Unix(86400+rng.Int64N(limit), 0).In(zones[rng.IntN(len(zones))])
		raw := instant.Format(layout)
		got, ok := feedDate(raw)
		if !ok || !got.Equal(instant) {
			t.Fatalf("%q: got %v %v, want %v", raw, got, ok, instant)
		}
	}
}

func FuzzFeedDate(f *testing.F) {
	for _, seed := range []string{"Mon, 2 Jan 2006 15:04:05 GMT", "2006-01-02T15:04:05Z", "2006-01-02", "Tue, 3 Jun 2008 11:05:30 EST", ",", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got, ok := feedDate(raw)
		if !ok {
			if !got.IsZero() {
				t.Fatalf("%q: refused but returned %v", raw, got)
			}
			return
		}
		if got.Year() < 1970 || got.Year() > 9999 {
			t.Fatalf("%q: out of range %v", raw, got)
		}
	})
}

func TestRSSItemsWithOnlyAPermalinkGUIDAreKept(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	feed := `<?xml version="1.0"?><rss version="2.0"><channel><title>T</title>
<item><title>Permalink guid</title><guid>https://example.org/guid-only</guid><pubDate>Mon, 7 Dec 2026 08:00:00 GMT</pubDate></item>
<item><title>Explicit permalink</title><guid isPermaLink="true">https://example.org/explicit</guid></item>
<item><title>Not a permalink</title><guid isPermaLink="false">https://example.org/not-a-link</guid></item>
<item><title>Opaque guid</title><guid>tag:example.org,2026:1</guid></item>
<item><title>Script guid</title><guid>javascript:alert(1)</guid></item>
<item><title>Private guid</title><guid>https://user:pass@example.org/x</guid></item>
<item><title>Link wins</title><link>https://example.org/link</link><guid>https://example.org/guid</guid></item>
</channel></rss>`
	parsed, err := ParseFeed([]byte(feed), "https://example.org/feed", now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range parsed.Entries {
		got = append(got, e.Title+" "+e.URL)
	}
	want := []string{"Permalink guid https://example.org/guid-only", "Explicit permalink https://example.org/explicit", "Link wins https://example.org/link"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
	if parsed.Entries[0].Published != time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC).Unix() {
		t.Fatal("single-digit day was not read")
	}
}
