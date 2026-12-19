// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"encoding/xml"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const parseNow = "2026-12-19T01:00:00Z"

func parseTime(t testing.TB) time.Time {
	t.Helper()
	now, err := time.Parse(time.RFC3339, parseNow)
	if err != nil {
		t.Fatal(err)
	}
	return now
}

func mustParse(t testing.TB, feed string) ParsedFeed {
	t.Helper()
	parsed, err := ParseFeed([]byte(feed), "https://example.com/feed", parseTime(t))
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func rssItems(items string) string {
	return `<?xml version="1.0" encoding="utf-8"?><rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd" xmlns:media="http://search.yahoo.com/mrss/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:content="http://purl.org/rss/1.0/modules/content/" xmlns:feedburner="http://rssnamespace.org/feedburner/ext/1.0"><channel><title>T</title>` + items + `</channel></rss>`
}

func entryTitles(f ParsedFeed) []string {
	var out []string
	for _, e := range f.Entries {
		out = append(out, e.Title)
	}
	return out
}

// TestNamespacedElementsDoNotReplaceFeedElements: itunes:title replaced the
// RSS title (Bionic Planet lost its "123 |" episode numbers, and an empty
// <itunes:title/> gave "Untitled story"), and media:title and
// media:description replaced headlines and summaries.
func TestNamespacedElementsDoNotReplaceFeedElements(t *testing.T) {
	f := mustParse(t, rssItems(`
<item><title>Ep 12: Real</title><itunes:title></itunes:title><link>https://example.com/1</link><guid>1</guid></item>
<item><title>123 |  A Science Paradox</title><itunes:title>A Science Paradox</itunes:title><link>https://example.com/2</link><guid>2</guid></item>
<item><itunes:title>Before the title</itunes:title><title>Headline wins</title><link>https://example.com/3</link><guid>3</guid></item>
<item><title>Headline</title><media:title>Photo caption</media:title><media:description>Photo caption</media:description><description>Real summary</description><link>https://example.com/4</link><guid>4</guid></item>
<item><itunes:title>Only itunes</itunes:title><link>https://example.com/5</link><guid>5</guid></item>
<item><title> </title><media:title>Only media</media:title><link>https://example.com/6</link><guid>6</guid></item>
<item><title>Dates</title><link>https://example.com/7</link><guid>7</guid><dc:date>2026-12-01T00:00:00Z</dc:date><pubDate>Fri, 18 Dec 2026 10:00:00 GMT</pubDate></item>
<item><title>dc date only</title><link>https://example.com/8</link><guid>8</guid><dc:date>2026-12-01T00:00:00Z</dc:date></item>
`))
	want := []string{"Ep 12: Real", "123 | A Science Paradox", "Headline wins", "Headline", "Only itunes", "Only media", "Dates", "dc date only"}
	if got := entryTitles(f); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("titles %q, want %q", got, want)
	}
	if f.Entries[3].Body != "Real summary" {
		t.Fatalf("media:description replaced the summary: %q", f.Entries[3].Body)
	}
	if got := time.Unix(f.Entries[6].Published, 0).UTC(); !got.Equal(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("dc:date beat pubDate: %v", got)
	}
	if got := time.Unix(f.Entries[7].Published, 0).UTC(); !got.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("dc:date fallback lost: %v", got)
	}
	atom := mustParse(t, `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:media="http://search.yahoo.com/mrss/" xmlns:x="urn:other"><title>A</title>
<entry><x:id>other</x:id><id>tag:a,1</id><media:title>Caption</media:title><title>Atom headline</title><x:updated>2020-01-01T00:00:00Z</x:updated><updated>2026-12-17T00:00:00Z</updated><link href="https://example.com/a"/></entry></feed>`)
	e := atom.Entries[0]
	if e.Title != "Atom headline" || e.Key != storyKey("tag:a,1") || time.Unix(e.Published, 0).UTC().Day() != 17 {
		t.Fatalf("atom entry %+v", e)
	}
}

// TestMediaDescriptionIsTheLastBodyFallback: YouTube videos had no body,
// since media:group/media:description was never read.
func TestMediaDescriptionIsTheLastBodyFallback(t *testing.T) {
	youtube := `<feed xmlns:yt="http://www.youtube.com/xml/schemas/2015" xmlns:media="http://search.yahoo.com/mrss/" xmlns="http://www.w3.org/2005/Atom"><title>GreatScott!</title>
<entry><id>yt:video:VDpcs_HGvsM</id><title>You can Now Print PCBs at Home! (And They're Actually Good)</title><link rel="alternate" href="https://www.youtube.com/watch?v=VDpcs_HGvsM"/><published>2026-12-06T15:52:01+00:00</published>
<media:group><media:title>You can Now Print PCBs at Home!</media:title><media:content url="https://www.youtube.com/v/VDpcs_HGvsM?version=3" type="application/x-shockwave-flash" width="640" height="390"/><media:thumbnail url="https://i3.ytimg.com/vi/VDpcs_HGvsM/hqdefault.jpg" width="480" height="360"/><media:description>Check out the printer: https://example.com/p
0:00 Intro &amp; &lt;setup&gt;

5:55 Own Design</media:description></media:group></entry></feed>`
	e := mustParse(t, youtube).Entries[0]
	if e.Body != "Check out the printer: https://example.com/p\n\n0:00 Intro & <setup>\n\n5:55 Own Design" {
		t.Fatalf("body %q", e.Body)
	}
	if !strings.Contains(e.BodyHTML, "<p>0:00 Intro &amp; &lt;setup&gt;</p>") {
		t.Fatalf("body HTML %q", e.BodyHTML)
	}
	if e.ImageURL != "https://i3.ytimg.com/vi/VDpcs_HGvsM/hqdefault.jpg" || e.Title != "You can Now Print PCBs at Home! (And They're Actually Good)" {
		t.Fatalf("entry %+v", e)
	}
	f := mustParse(t, rssItems(`
<item><title>a</title><link>https://example.com/a</link><media:description>Item level
second line</media:description></item>
<item><title>b</title><link>https://example.com/b</link><media:description>Caption</media:description><itunes:summary>Episode notes</itunes:summary></item>
<item><title>c</title><link>https://example.com/c</link><media:description type="html">&lt;b&gt;Bold&lt;/b&gt; caption</media:description></item>
`))
	if f.Entries[0].Body != "Item level\n\nsecond line" || f.Entries[1].Body != "Episode notes" || f.Entries[2].Body != "Bold caption" {
		t.Fatalf("fallbacks %q %q %q", f.Entries[0].Body, f.Entries[1].Body, f.Entries[2].Body)
	}
}

// TestBlankGUIDsAreNotKeys: a whitespace-only guid gave every item one key,
// and the store silently kept only the last.
func TestBlankGUIDsAreNotKeys(t *testing.T) {
	f := mustParse(t, rssItems(`<item><title>A</title><link>https://example.com/a</link><guid>
</guid></item><item><title>B</title><link>https://example.com/b</link><guid>
</guid></item><item><title>C</title><link>https://example.com/c</link><guid>   </guid></item>
<item><title>D</title><link>https://example.com/d</link><guid>  padded  </guid></item>
<item><title>E</title><link>https://example.com/e</link><id>
  tag:e  </id></item>`))
	if len(f.Entries) != 5 || f.Skipped != 0 {
		t.Fatalf("entries %d skipped %d", len(f.Entries), f.Skipped)
	}
	keys := map[string]bool{}
	for _, e := range f.Entries {
		keys[e.Key] = true
	}
	if len(keys) != 5 {
		t.Fatal("blank guids shared a key")
	}
	if f.Entries[0].Key != linkKey("https://example.com/a") || !f.Entries[0].linkKeyed {
		t.Fatal("a blank guid was not treated as missing")
	}
	if f.Entries[3].Key != storyKey("padded") || len(f.Entries[3].legacyKeys) != 1 || f.Entries[3].legacyKeys[0] != storyKey("  padded  ") {
		t.Fatalf("padded guid keys %+v", f.Entries[3])
	}
	if f.Entries[4].Key != storyKey("tag:e") || f.Entries[4].legacyKeys[0] != storyKey("\n  tag:e  ") {
		t.Fatalf("padded id keys %+v", f.Entries[4])
	}
}

// TestRepeatedKeysAreCounted: two items with one key are stored as one
// story; the second is counted in Skipped so the loss shows.
func TestRepeatedKeysAreCounted(t *testing.T) {
	f := mustParse(t, rssItems(`<item><title>A</title><link>https://example.com/a</link><guid>same</guid></item><item><title>B</title><link>https://example.com/b</link><guid>same</guid></item><item><title>C</title><link>https://example.com/c?utm_source=x</link></item><item><title>C again</title><link>http://example.com/c</link></item>`))
	if len(f.Entries) != 2 || f.Skipped != 2 || f.Entries[0].Title != "A" || f.Entries[1].Title != "C" {
		t.Fatalf("entries %q skipped %d", entryTitles(f), f.Skipped)
	}
}

// TestLinkKeysIgnoreTrackingAndScheme is a property: a guid-less story keeps
// its key whatever utm_ fields the feed adds, in any order, and whether it
// links over http or https.
func TestLinkKeysIgnoreTrackingAndScheme(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 19))
	fields := []string{"utm_source=rss", "utm_medium=feed", "utm_campaign=c%d", "fbclid=%d", "gclid=x%d"}
	paths := []string{"/a", "/story?id=7", "/2026/12/18/news/?page=2", "/%E6%97%A5%E6%9C%AC"}
	for i := range 400 {
		path := paths[rng.IntN(len(paths))]
		want := linkKey("https://example.com" + path)
		link := "https://example.com" + path
		if rng.IntN(2) == 0 {
			link = "http://example.com" + path
		}
		for _, j := range rng.Perm(len(fields))[:rng.IntN(len(fields)+1)] {
			sep := "?"
			if strings.Contains(link, "?") {
				sep = "&"
			}
			field := strings.Replace(fields[j], "%d", string(rune('a'+i%26)), 1)
			link += sep + field
		}
		f := mustParse(t, rssItems(`<item><title>x</title><link>`+xmlEscape(link)+`</link></item>`))
		if len(f.Entries) != 1 || f.Entries[0].Key != want {
			t.Fatalf("%s: key changed", link)
		}
	}
}

func xmlEscape(s string) string {
	var b strings.Builder
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		panic(err)
	}
	return b.String()
}

// TestTitlesKeepLiteralAngleBrackets: titles were read as HTML twice, so
// "Why <dialog> beats modals" lost its element name and a title starting
// "<script>" became "Untitled story".
func TestTitlesKeepLiteralAngleBrackets(t *testing.T) {
	f := mustParse(t, rssItems(`
<item><title>Why &lt;dialog&gt; beats modals</title><link>https://example.com/1</link></item>
<item><title>&lt;script&gt; loading strategies</title><link>https://example.com/2</link></item>
<item><title><![CDATA[Avoid <script> in templates, then relax]]></title><link>https://example.com/3</link></item>
<item><title>Why x&lt;y and y&gt;z matters</title><link>https://example.com/4</link></item>
<item><title><![CDATA[Tom&#8217;s &amp; Jerry&#039;s]]></title><link>https://example.com/5</link></item>
<item><title>&lt;b&gt;Breaking:&lt;/b&gt; news</title><link>https://example.com/6</link></item>
<item><title>Using &amp;lt;br&amp;gt; well</title><link>https://example.com/7</link></item>
<item><title><![CDATA[<b>New:</b> the <script> element]]></title><link>https://example.com/8</link></item>
`))
	want := []string{"Why <dialog> beats modals", "<script> loading strategies", "Avoid <script> in templates, then relax", "Why x<y and y>z matters", "Tom’s & Jerry's", "Breaking: news", "Using <br> well", "New: the element"}
	if got := entryTitles(f); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("titles\n%q\nwant\n%q", got, want)
	}
	atom := mustParse(t, `<feed xmlns="http://www.w3.org/2005/Atom"><title type="text">Feed &lt;tags&gt;</title>
<entry><title type="text">Literal &lt;b&gt;bold&lt;/b&gt; &amp;amp;</title><link href="/1"/></entry>
<entry><title type="html">&lt;b&gt;Bold&lt;/b&gt; &amp;lt;dialog&amp;gt;</title><link href="/2"/></entry>
<entry><title type="xhtml"><div xmlns="http://www.w3.org/1999/xhtml"><em>Rich</em> &amp;lt; text</div></title><link href="/3"/></entry>
<entry><title>Gap genes in &lt;i&gt;Drosophila&lt;/i&gt;</title><link href="/4"/></entry>
<entry><title type="html">Kept &lt;script&gt;alert(1)&lt;/script&gt;tail</title><link href="/5"/></entry>
</feed>`)
	want = []string{"Literal <b>bold</b> &amp;", "Bold <dialog>", "Rich &lt; text", "Gap genes in Drosophila", "Kept tail"}
	if got := entryTitles(atom); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("atom titles\n%q\nwant\n%q", got, want)
	}
	if atom.Title != "Feed <tags>" {
		t.Fatalf("feed title %q", atom.Title)
	}
	if rss := mustParse(t, `<rss><channel><title>Why &lt;dialog&gt; &amp;amp; more</title></channel></rss>`); rss.Title != "Why <dialog> & more" {
		t.Fatalf("rss feed title %q", rss.Title)
	}
}

// TestTitleRoundTrip is a property: any text written as an RSS title, XML
// escaped and without inline tags or character references, reads back as
// itself once whitespace is collapsed.
func TestTitleRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 7))
	alphabet := []rune("ab <>&;/\"'=#xyz0123456789script dialog é日本\t")
	checked := 0
	for range 3000 {
		n := 1 + rng.IntN(40)
		runes := make([]rune, n)
		for i := range runes {
			runes[i] = alphabet[rng.IntN(len(alphabet))]
		}
		text := string(runes)
		if titleMarkup.MatchString(text) || strings.Contains(text, "&") {
			continue
		}
		checked++
		want := strings.Join(strings.Fields(text), " ")
		if want == "" {
			want = "Untitled story"
		}
		f := mustParse(t, rssItems(`<item><title>`+xmlEscape(text)+`</title><link>https://example.com/x</link></item>`))
		if got := f.Entries[0].Title; got != want {
			t.Fatalf("%q read as %q", text, got)
		}
	}
	if checked < 500 {
		t.Fatalf("only %d titles checked", checked)
	}
}

func TestCleanTitleIsTextAndBounded(t *testing.T) {
	for in, want := range map[string]string{
		"Why <dialog> beats modals":   "Why <dialog> beats modals",
		"  a\tb\x00c\u0085d  ":        "a b c d",
		strings.Repeat("界", 300):      strings.Repeat("界", 200),
		"<script>alert(1)</script> x": "<script>alert(1)</script> x",
		"\xff\xfe bad bytes":          "bad bytes",
	} {
		got := cleanTitle(in, 200)
		if got != want || !utf8.ValidString(got) {
			t.Errorf("cleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestFeedDatesReadMoreForms: zone names such as KST and EET were refused,
// as were colon offsets in RFC 822 dates, GMT+1, Sept, and full names.
func TestFeedDatesReadMoreForms(t *testing.T) {
	want := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	for _, raw := range []string{
		"Fri, 18 Dec 2026 11:00:00 EET",
		"Fri, 18 Dec 2026 12:00:00 EEST",
		"Fri, 18 Dec 2026 12:00:00 MSK",
		"Fri, 18 Dec 2026 17:00:00 HKT",
		"Fri, 18 Dec 2026 18:00:00 JST",
		"Fri, 18 Dec 2026 18:00:00 KST",
		"Fri, 18 Dec 2026 10:00:00 CET",
		"Fri, 18 Dec 2026 11:00:00 CEST",
		"Fri, 18 Dec 2026 19:00:00 AEST",
		"Fri, 18 Dec 2026 20:00:00 AEDT",
		"Fri, 18 Dec 2026 21:00:00 NZST",
		"Fri, 18 Dec 2026 14:30:00 IST",
		"Fri, 18 Dec 2026 10:00:00 +01:00",
		"18 Dec 2026 10:00 +01:00",
		"2026-12-18 10:00:00 +01:00",
		"Fri, 18 Dec 2026 10:00:00 GMT+1",
		"Fri, 18 Dec 2026 10:00:00 GMT+01",
		"Fri, 18 Dec 2026 14:30:00 GMT+5:30",
		"Fri, 18 Dec 2026 04:00:00 UTC-5",
		"Friday, 18 December 2026 09:00 GMT",
		"Friday 18 Dec 2026 09:00:00 GMT",
		"Fri, 18 Sept 2026 09:00:00 GMT",
	} {
		expected := want
		if strings.Contains(raw, "Sept") {
			expected = time.Date(2026, 9, 18, 9, 0, 0, 0, time.UTC)
		}
		got, zoned, ok := feedDateZone(raw)
		if !ok || !zoned || !got.Equal(expected) {
			t.Errorf("%q: got %v zoned=%v ok=%v", raw, got, zoned, ok)
		}
	}
	for _, raw := range []string{"2026-12-18 17:57:36", "2026-12-18T17:57", "18 Dec 2026 17:57:36"} {
		if _, zoned, ok := feedDateZone(raw); !ok || zoned {
			t.Errorf("%q: zoned=%v ok=%v", raw, zoned, ok)
		}
	}
	if _, zoned, ok := feedDateZone("2026-12-18"); !ok || !zoned {
		t.Error("a date without a time took part in offset inference")
	}
	for _, raw := range []string{"Fri, 18 Dec 2026 10:00:00 GMT+25", "Fri, 18 Dec 2026 10:00:00 XYZT", "Dec 18, 2026", "Sept"} {
		if got, ok := feedDate(raw); ok {
			t.Errorf("%q read as %v", raw, got)
		}
	}
}

// jejuFeed is an excerpt of jejunews.com's feed: times in Korea Standard
// Time, written without a zone, served with a Last-Modified header in GMT.
const jejuFeed = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>제주일보 - 전체기사</title><lastBuildDate>2026-12-18 18:07:21</lastBuildDate>
<item><title>제주도, 도교육청 조직개편안 제주도의회 '통과'</title><link>http://www.jejunews.com/news/articleView.html?idxno=2229534</link><pubDate>2026-12-18 17:57:36</pubDate></item>
<item><title>농작물 피해 '수심'</title><link>http://www.jejunews.com/news/articleView.html?idxno=2229533</link><pubDate>2026-12-18 17:24:31</pubDate></item>
<item><title>Zoned</title><link>http://www.jejunews.com/news/articleView.html?idxno=1</link><pubDate>Fri, 18 Dec 2026 08:00:00 GMT</pubDate></item>
</channel></rss>`

// TestZonelessDatesTakeThePublisherOffset: jejunews stores Korean times
// without a zone, and they were read as UTC, nine hours ahead.
func TestZonelessDatesTakeThePublisherOffset(t *testing.T) {
	now := parseTime(t)
	served := time.Date(2026, 12, 19, 1, 0, 48, 0, time.UTC)
	modified := time.Date(2026, 12, 18, 9, 7, 21, 0, time.UTC)
	stamp := func(f ParsedFeed, i int) time.Time { return time.Unix(f.Entries[i].Published, 0).UTC() }
	f, err := parseFeed([]byte(jejuFeed), "https://www.jejunews.com/rss/allArticle.xml", now, feedHints{Modified: modified, Served: served})
	if err != nil {
		t.Fatal(err)
	}
	if !stamp(f, 0).Equal(time.Date(2026, 12, 18, 8, 57, 36, 0, time.UTC)) || !stamp(f, 1).Equal(time.Date(2026, 12, 18, 8, 24, 31, 0, time.UTC)) {
		t.Fatalf("zone-less times %v %v", stamp(f, 0), stamp(f, 1))
	}
	if !stamp(f, 2).Equal(time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("a zoned time moved: %v", stamp(f, 2))
	}
	cases := []struct {
		name   string
		newest time.Time
		hints  feedHints
		want   time.Duration
	}{
		{"modified east", time.Date(2026, 12, 18, 18, 7, 21, 0, time.UTC), feedHints{Modified: modified, Served: served}, 9 * time.Hour},
		{"modified after a recent item", time.Date(2026, 12, 18, 17, 57, 36, 0, time.UTC), feedHints{Modified: modified, Served: served}, 9 * time.Hour},
		{"modified half hour", modified.Add(5*time.Hour + 30*time.Minute), feedHints{Modified: modified, Served: served}, 5*time.Hour + 30*time.Minute},
		{"modified west exact", modified.Add(-5 * time.Hour), feedHints{Modified: modified, Served: served}, -5 * time.Hour},
		{"modified west inexact", modified.Add(-5*time.Hour - 7*time.Minute), feedHints{Modified: modified, Served: served}, 0},
		{"utc feed matches modified", modified, feedHints{Modified: modified, Served: served}, 0},
		{"utc feed older than modified", modified.Add(-90*time.Minute - 17*time.Second), feedHints{Modified: modified, Served: served}, 0},
		{"served only, future", served.Add(8*time.Hour + 40*time.Minute), feedHints{Served: served}, 9 * time.Hour},
		{"served only, past", served.Add(-4 * time.Hour), feedHints{Served: served}, 0},
		{"no headers uses now", now.Add(3 * time.Hour), feedHints{}, 3 * time.Hour},
		{"implausibly far ahead", served.Add(15 * time.Hour), feedHints{Served: served}, 0},
		{"west beyond twelve", modified.Add(-13 * time.Hour), feedHints{Modified: modified, Served: served}, 0},
		{"modified after served is ignored", served.Add(2 * time.Hour), feedHints{Modified: served.Add(3 * time.Hour), Served: served}, 2 * time.Hour},
		{"within clock skew", served.Add(4 * time.Minute), feedHints{Served: served}, 0},
	}
	for _, tc := range cases {
		if got := publisherOffset(tc.newest, tc.hints, now); got != tc.want {
			t.Errorf("%s: offset %v, want %v", tc.name, got, tc.want)
		}
	}
	// Without evidence the old behavior holds: zone-less times are UTC.
	plain, err := ParseFeed([]byte(strings.ReplaceAll(jejuFeed, "2026-12-18 1", "2026-12-17 1")), "https://www.jejunews.com/rss/allArticle.xml", now)
	if err != nil {
		t.Fatal(err)
	}
	if !stamp(plain, 0).Equal(time.Date(2026, 12, 17, 17, 57, 36, 0, time.UTC)) {
		t.Fatalf("a past zone-less time moved: %v", stamp(plain, 0))
	}
}

// TestFeedEncodings: an HTTP charset was ignored, so a Latin-1 feed without
// an XML declaration failed with "invalid UTF-8"; a byte order mark failed
// with "text outside the feed root".
func TestFeedEncodings(t *testing.T) {
	latin1 := []byte("<rss><channel><title>Caf\xe9</title><item><title>R\xe9sum\xe9</title><link>https://example.com/1</link></item></channel></rss>")
	if f, err := ParseFeed(append([]byte{}, latin1...), "https://example.com/", parseTime(t)); err != nil || f.Title != "Café" {
		t.Fatalf("undeclared Latin-1 refused: %+v %v", f, err)
	}
	for _, label := range []string{"ISO-8859-1", "iso-8859-1", `"latin1"`, "windows-1252"} {
		f, err := parseFeed(latin1, "https://example.com/", parseTime(t), feedHints{Charset: label})
		if err != nil || f.Title != "Café" || f.Entries[0].Title != "Résumé" {
			t.Fatalf("%s: %+v %v", label, f, err)
		}
	}
	if _, err := parseFeed(latin1, "https://example.com/", parseTime(t), feedHints{Charset: "utf-8"}); err == nil {
		t.Fatal("bytes that are not the declared UTF-8 were accepted")
	}
	declared := []byte(`<?xml version="1.0" encoding="ISO-8859-1"?>` + string(latin1))
	if f, err := parseFeed(declared, "https://example.com/", parseTime(t), feedHints{Charset: "utf-8"}); err != nil || f.Title != "Café" {
		t.Fatalf("declaration lost to the header: %+v %v", f, err)
	}
	koi8 := []byte("<rss><channel><title>\xf0\xd2\xc9\xd7\xc5\xd4</title></channel></rss>")
	if f, err := parseFeed(koi8, "https://example.com/", parseTime(t), feedHints{Charset: "koi8-r"}); err != nil || f.Title != "Привет" {
		t.Fatalf("koi8-r: %+v %v", f, err)
	}
	bom := append([]byte{0xEF, 0xBB, 0xBF}, rssFixture...)
	if f, err := ParseFeed(bom, "https://example.org/feed", fixtureTime); err != nil || f.Title != "A & B" {
		t.Fatalf("UTF-8 BOM: %+v %v", f, err)
	}
	utf16 := []byte{0xFF, 0xFE}
	for _, r := range `<?xml version="1.0" encoding="UTF-16"?><rss><channel><title>Ünïcode</title></channel></rss>` {
		utf16 = append(utf16, byte(r), byte(r>>8))
	}
	if f, err := ParseFeed(utf16, "https://example.org/feed", fixtureTime); err != nil || f.Title != "Ünïcode" {
		t.Fatalf("UTF-16: %+v %v", f, err)
	}
	if f, err := parseFeed([]byte(rssFixture), "https://example.org/feed", fixtureTime, feedHints{Charset: "x-unknown-charset"}); err != nil || f.Title != "A & B" {
		t.Fatalf("unknown charset label: %+v %v", f, err)
	}
}

const jsonFeedFixture = `{
  "version": "https://jsonfeed.org/version/1.1",
  "title": "JSON <Notes>",
  "home_page_url": "https://example.com/",
  "items": [
    {"id": "1", "url": "https://example.com/one?utm_source=json", "title": "First &amp; <best>", "content_html": "<p>Hello <b>json</b></p><p>The post <a href=\"https://example.com/one\">First</a> appeared first on <a href=\"https://example.com\">Notes</a>.</p>", "date_published": "2026-12-18T10:00:00+01:00", "image": "https://example.com/one.jpg", "tags": ["Go", "Feeds"]},
    {"id": 2, "url": "https://example.com/two", "content_text": "Line one\nLine two", "date_modified": "2026-12-17T00:00:00Z",
     "attachments": [{"url": "https://example.com/two.mp3", "mime_type": "audio/mpeg", "duration_in_seconds": 61}]},
    {"id": "https://example.com/three", "title": "Permalink id"},
    {"id": "4", "external_url": "https://other.org/four", "title": "External"},
    {"id": "5", "title": "No link"}
  ]
}`

func TestJSONFeed(t *testing.T) {
	f, err := ParseFeed([]byte(jsonFeedFixture), "https://example.com/feed.json", parseTime(t))
	if err != nil {
		t.Fatal(err)
	}
	if f.Title != "JSON <Notes>" || len(f.Entries) != 4 || f.Skipped != 1 {
		t.Fatalf("feed %q entries %d skipped %d", f.Title, len(f.Entries), f.Skipped)
	}
	one, two := f.Entries[0], f.Entries[1]
	if one.Title != "First &amp; <best>" || one.URL != "https://example.com/one" || one.Body != "Hello json" || one.ImageURL != "https://example.com/one.jpg" || one.Key != storyKey("1") {
		t.Fatalf("first %+v", one)
	}
	if !time.Unix(one.Published, 0).Equal(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)) || strings.Join(one.Topics, ",") != "Go,Feeds" {
		t.Fatalf("first date or topics %+v", one)
	}
	if two.Title != "Untitled story" || two.Body != "Line one\n\nLine two" || two.Key != storyKey("2") || two.AudioURL != "https://example.com/two.mp3" || two.AudioDuration != 61 {
		t.Fatalf("second %+v", two)
	}
	if f.Entries[2].URL != "https://example.com/three" || f.Entries[3].URL != "https://other.org/four" {
		t.Fatalf("links %q %q", f.Entries[2].URL, f.Entries[3].URL)
	}
	for name, data := range map[string]string{
		"not a feed":     `{"name": "package.json"}`,
		"wrong version":  `{"version": "https://jsonfeed.org/version/2", "items": []}`,
		"broken":         `{"version": "https://jsonfeed.org/version/1", "items": [`,
		"wrong types":    `{"version": "https://jsonfeed.org/version/1", "items": [{"title": 5}]}`,
		"items not list": `{"version": "https://jsonfeed.org/version/1", "items": {}}`,
	} {
		if _, err := ParseFeed([]byte(data), "https://example.com/feed.json", parseTime(t)); err == nil || strings.Contains(err.Error(), "outside the feed root") {
			t.Errorf("%s: %v", name, err)
		}
	}
	many := `{"version": "https://jsonfeed.org/version/1", "items": [` + strings.TrimSuffix(strings.Repeat(`{"id": "x", "url": "https://example.com/x"},`, MaxEntries+5), ",") + `]}`
	if f, err := ParseFeed([]byte(many), "https://example.com/feed.json", parseTime(t)); err != nil || len(f.Entries) != 1 || f.Skipped != MaxEntries+4 {
		t.Fatalf("many: %d %d %v", len(f.Entries), f.Skipped, err)
	}
}

// TestFeedLinks: xml:base was ignored, feedburner:origLink was ignored, and
// rel="ALTERNATE" did not count as alternate, so the item was skipped.
func TestFeedLinks(t *testing.T) {
	atom := mustParse(t, `<feed xmlns="http://www.w3.org/2005/Atom" xml:base="https://blog.example.net/posts/"><title>B</title>
<entry><id>1</id><title>Relative</title><link rel="ALTERNATE" type="text/html" href="first.html"/><content type="html">&lt;img src="pics/a.png"&gt;&lt;a href="more.html"&gt;more&lt;/a&gt;</content></entry>
<entry xml:base="/archive/2026/"><id>2</id><title>Entry base</title><link rel=" Alternate " href="second.html"/></entry>
<entry><id>3</id><title>Link base</title><link xml:base="https://cdn.example.net/x/" href="third.html"/></entry>
<entry xml:base="javascript:alert(1)//"><id>4</id><title>Bad base</title><link href="fourth.html"/></entry>
</feed>`)
	got := []string{}
	for _, e := range atom.Entries {
		got = append(got, e.URL)
	}
	want := []string{"https://blog.example.net/posts/first.html", "https://blog.example.net/archive/2026/second.html", "https://cdn.example.net/x/third.html", "https://blog.example.net/posts/fourth.html"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("links %q", got)
	}
	if atom.Entries[0].ImageURL != "https://blog.example.net/posts/pics/a.png" || !strings.Contains(atom.Entries[0].BodyHTML, "https://blog.example.net/posts/more.html") {
		t.Fatalf("body base %q %q", atom.Entries[0].ImageURL, atom.Entries[0].BodyHTML)
	}
	rss := mustParse(t, rssItems(`<item><title>Relayed</title><link>https://feedproxy.google.com/~r/x/~3/abc/</link><feedburner:origLink>https://www.example.com/real-story/</feedburner:origLink><guid isPermaLink="false">https://www.example.com/?p=1</guid></item>
<item><title>Blank orig</title><link>https://www.example.com/kept</link><feedburner:origLink> </feedburner:origLink></item>`))
	if rss.Entries[0].URL != "https://www.example.com/real-story/" || rss.Entries[1].URL != "https://www.example.com/kept" {
		t.Fatalf("origLink %q %q", rss.Entries[0].URL, rss.Entries[1].URL)
	}
	upper := mustParse(t, `<feed xmlns="http://www.w3.org/2005/Atom"><entry><id>u</id><title>Upper</title><link rel="SELF" href="https://example.com/api"/><link rel="ALTERNATE" href="https://example.com/story"/></entry></feed>`)
	if len(upper.Entries) != 1 || upper.Entries[0].URL != "https://example.com/story" || upper.Skipped != 0 {
		t.Fatalf("upper-case rel %+v", upper)
	}
}

// TestStoryImages covers the images feeds offer that were skipped or chosen
// badly: untyped media:content (Le Monde, Republika), an <img> in the
// description when content:encoded is the body (Gematsu), itunes:image
// (Bionic Planet), Blogger's 72-pixel thumbnails, and WordPress emoji.
func TestStoryImages(t *testing.T) {
	f := mustParse(t, rssItems(`
<item><title>Le Monde</title><link>https://example.com/1</link><media:content url="https://img.lemde.fr/2026/12/18/0/0/644/322/b1262e5.jpg" width="644" height="322"><media:description>Caption</media:description></media:content></item>
<item><title>Republika</title><link>https://example.com/2</link><media:content url="https://static.republika.co.id/uploads/images/detailnews/a-559.jpeg" ></media:content></item>
<item><title>Untyped video</title><link>https://example.com/3</link><media:content url="https://example.com/clip.mp4"/></item>
<item><title>Gematsu</title><link>https://example.com/4</link><description><![CDATA[<p><img src="https://www.gematsu.com/wp-content/uploads/2026/12/Vampire-Party.jpg" width="1920" height="1080"></p><p>poncle has announced…</p>]]></description><content:encoded><![CDATA[<p>Text only.</p>]]></content:encoded></item>
<item><title>Podcast</title><link>https://example.com/5</link><itunes:image href="https://static.libsyn.com/p/assets/Bionic1900.jpg"/></item>
<item><title>Blogger</title><link>https://example.com/6</link><media:thumbnail url="https://blogger.googleusercontent.com/img/b/R29vZ2xl/AVvX/s72-c/prominence.jpg" height="72" width="72"/></item>
<item><title>Emoji</title><link>https://example.com/7</link><content:encoded><![CDATA[<p><img draggable="false" role="img" class="emoji" alt="refresh" src="https://s.w.org/images/core/emoji/17.0.2/72x72/1f504.png"> <img class="wp-smiley" src="https://example.com/smile.png"> <img src="https://s.w.org/images/core/emoji/17.0.2/svg/26a0.svg"> <img src="https://example.com/icon.png" width="16" height="16"> <img src="https://example.com/pixel.gif" width="1" height="1"><img src="https://example.com/real.jpg" width="800"></p>]]></content:encoded></item>
<item><title>Tiny thumbnail</title><link>https://example.com/8</link><media:thumbnail url="https://example.com/tiny.jpg" width="40" height="40"/><content:encoded><![CDATA[<img src="https://example.com/body.jpg">]]></content:encoded></item>
<item><title>Body before artwork</title><link>https://example.com/9</link><itunes:image href="https://example.com/show.jpg"/><description><![CDATA[<img src="https://example.com/episode.jpg">]]></description></item>
`))
	want := []string{
		"https://img.lemde.fr/2026/12/18/0/0/644/322/b1262e5.jpg",
		"https://static.republika.co.id/uploads/images/detailnews/a-559.jpeg",
		"",
		"https://www.gematsu.com/wp-content/uploads/2026/12/Vampire-Party.jpg",
		"https://static.libsyn.com/p/assets/Bionic1900.jpg",
		"https://blogger.googleusercontent.com/img/b/R29vZ2xl/AVvX/s1600/prominence.jpg",
		"https://example.com/real.jpg",
		"https://example.com/body.jpg",
		"https://example.com/episode.jpg",
	}
	for i, e := range f.Entries {
		if e.ImageURL != want[i] {
			t.Errorf("%s: image %q, want %q", e.Title, e.ImageURL, want[i])
		}
	}
	for in, out := range map[string]string{
		"https://blogger.googleusercontent.com/img/b/X/s72-c/Book%20TTPM.JPG":      "https://blogger.googleusercontent.com/img/b/X/s1600/Book%20TTPM.JPG",
		"https://1.bp.blogspot.com/-a/b/c/s320/photo.png":                          "https://1.bp.blogspot.com/-a/b/c/s1600/photo.png",
		"https://blogger.googleusercontent.com/img/a/AVvXsEh=s72-c":                "https://blogger.googleusercontent.com/img/a/AVvXsEh=s1600",
		"https://blogger.googleusercontent.com/img/a/AVvXsEh=w640-h400":            "https://blogger.googleusercontent.com/img/a/AVvXsEh=w640-h400",
		"https://example.com/s72-c/photo.jpg":                                      "https://example.com/s72-c/photo.jpg",
		"https://blogger.googleusercontent.com/img/b/X/s1600/a.jpg":                "https://blogger.googleusercontent.com/img/b/X/s1600/a.jpg",
		"https://blogger.googleusercontent.com/img/b/X/s72-c/Tanam+Padi+%255B.jpg": "https://blogger.googleusercontent.com/img/b/X/s1600/Tanam+Padi+%255B.jpg",
		"::not a url": "::not a url",
	} {
		if got := largeBloggerImage(in); got != out {
			t.Errorf("largeBloggerImage(%q) = %q, want %q", in, got, out)
		}
	}
}

// TestFeedBoilerplateIsStripped: "The post X appeared first on Y." and a
// trailing "Continue reading" link stayed in story text and cards.
func TestFeedBoilerplateIsStripped(t *testing.T) {
	f := mustParse(t, rssItems(`
<item><title>SED</title><link>https://example.com/1</link><description><![CDATA[<p>Modern software rarely uses a single language.</p>
<p>The post <a href="https://softwareengineeringdaily.com/podcasts/inside/">Inside Meta’s Open-Source Build System</a> appeared first on <a href="https://softwareengineeringdaily.com">Software Engineering Daily</a>.</p>]]></description></item>
<item><title>Energy</title><link>https://example.com/2</link><description><![CDATA[Dear Energy Institute Blog Readers: The year 2026 has been about as &#8230; <a href="https://energyathaas.wordpress.com/2026/12/14/most-read/" class="read-more">Continue Reading <span class="screen-reader-text">Most Read Energy Institute Blog Posts of&#160;2026</span></a>]]></description></item>
<item><title>Plain</title><link>https://example.com/3</link><description>A short excerpt. The post Plain Story appeared first on Example News.</description></item>
<item><title>Both</title><link>https://example.com/4</link><description><![CDATA[<p>Body text.</p><p><a href="https://example.com/4">Continue reading &rarr;</a></p><p>The post <a href="https://example.com/4">Both</a> appeared first on <a href="https://example.com">Ex</a>.</p>]]></description></item>
<item><title>Prose</title><link>https://example.com/5</link><description><![CDATA[<p>The post office reopened after the storm, and the mayor said the building appeared first on a list of repairs.</p>]]></description></item>
<item><title>Mid</title><link>https://example.com/6</link><description><![CDATA[<p><a href="https://example.com/x">Read more</a> about the plan below.</p><p>Details follow.</p>]]></description></item>
<item><title>Title inside</title><link>https://example.com/7</link><description><![CDATA[<p>Intro.</p><p>The post <a href="https://example.com/7">The post office returns</a> appeared first on <a href="https://example.com">Ex</a>.</p>]]></description></item>
`))
	want := []string{
		"Modern software rarely uses a single language.",
		"Dear Energy Institute Blog Readers: The year 2026 has been about as …",
		"A short excerpt.",
		"Body text.",
		"The post office reopened after the storm, and the mayor said the building appeared first on a list of repairs.",
		"Read more about the plan below.\n\nDetails follow.",
		"Intro.",
	}
	for i, e := range f.Entries {
		if e.Body != want[i] {
			t.Errorf("%s: body %q, want %q", e.Title, e.Body, want[i])
		}
		if strings.Contains(e.BodyHTML, "appeared first on <a") || strings.Contains(e.BodyHTML, "Continue Reading") {
			t.Errorf("%s: body HTML kept boilerplate %q", e.Title, e.BodyHTML)
		}
	}
}

// TestFeedParsingAdversarialInputs feeds malformed and extreme input to the
// parser: it must refuse or bound it, and never panic.
func TestFeedParsingAdversarialInputs(t *testing.T) {
	huge := strings.Repeat("A", 200000)
	f := mustParse(t, rssItems(`<item><title>`+huge+`</title><link>https://example.com/h</link><guid>`+huge+`</guid><pubDate>`+huge+`</pubDate></item>
<item><title></title><link>https://example.com/e</link><guid></guid><description></description></item>
<item><title><![CDATA[<b>unclosed <i>tags]]></title><link>https://example.com/u</link></item>
<item><title>&#xA0;&#x2028;spaced</title><link>https://example.com/r</link></item>`))
	if len(f.Entries) != 4 || utf8.RuneCountInString(f.Entries[0].Title) != 500 || f.Entries[1].Title != "Untitled story" || f.Entries[2].Title != "unclosed tags" || f.Entries[3].Title != "spaced" {
		t.Fatalf("entries %q", entryTitles(f))
	}
	for name, data := range map[string][]byte{
		"BOM then garbage":   append([]byte{0xEF, 0xBB, 0xBF}, "not xml"...),
		"BOM only":           {0xEF, 0xBB, 0xBF},
		"odd UTF-16":         {0xFF, 0xFE, '<', 0, 'r'},
		"JSON array":         []byte(`[1,2,3]`),
		"JSON open brace":    []byte(`{`),
		"JSON null":          []byte(`null`),
		"two roots":          []byte(`<rss><channel/></rss><rss/>`),
		"unterminated item":  []byte(`<rss><channel><item><title>x`),
		"declaration only":   []byte(`<?xml version="1.0" encoding="utf-8"?>`),
		"bogus declaration":  []byte(`<?xml version="1.0" encoding="no-such-charset"?><rss><channel/></rss>`),
		"text after root":    []byte(`<rss><channel/></rss>trailing`),
		"html served as rss": []byte(`<!DOCTYPE html><html><body>Hi</body></html>`),
	} {
		if _, err := ParseFeed(data, "https://example.com/", parseTime(t)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, raw := range []string{"", "\x00", "<", "&", "&amp;amp;amp;", strings.Repeat("<b>", 5000), "<script>" + huge} {
		if got := titleText(xmlText{Text: raw}, 500); utf8.RuneCountInString(got) > 500 || !utf8.ValidString(got) {
			t.Errorf("titleText(%.20q) = %.40q", raw, got)
		}
		_ = stripFeedBoilerplate(raw + " appeared first on " + raw)
		_ = largeBloggerImage("https://blogger.googleusercontent.com/" + raw)
	}
	if got, ok := feedDate(strings.Repeat("Mon, ", 20)); ok {
		t.Fatalf("read %v", got)
	}
	if publisherOffset(time.Time{}, feedHints{}, parseTime(t)) != 0 {
		t.Fatal("a zero newest time inferred an offset")
	}
}

func FuzzParseFeedWithHints(f *testing.F) {
	for _, seed := range []string{rssFixture, jejuFeed, jsonFeedFixture, rssItems(`<item><title>&lt;x&gt;</title><link>/a</link></item>`), "\xEF\xBB\xBF<rss/>", "{}"} {
		f.Add([]byte(seed), "")
	}
	f.Fuzz(func(t *testing.T, data []byte, label string) {
		parsed, err := parseFeed(data, "https://example.com/feed", fixtureTime, feedHints{Charset: label})
		if err != nil {
			return
		}
		keys := map[string]bool{}
		for _, e := range parsed.Entries {
			if keys[e.Key] || e.Published > fixtureTime.Unix() || !utf8.ValidString(e.Title) || e.Title == "" {
				t.Fatalf("entry %+v", e)
			}
			keys[e.Key] = true
		}
	})
}
