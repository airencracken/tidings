// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

// Days run midnight to midnight in the member's zone, so the 25-hour day
// when clocks go back holds exactly its own stories.
func TestReadingDaysFollowMemberMidnights(t *testing.T) {
	t.Parallel()
	york, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t)
	feed := recommendationSource(t, s, 2, "days-source", false)
	at := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, york) }
	story := 0
	event := func(uid int64, kind string, when time.Time) {
		story++
		readingEvent(t, s, uid, recommendationStory(t, s, feed.ID, 0, fmt.Sprint("Day story ", story), when), kind, when)
	}
	event(2, readingRead, at(1, 0, 30))
	event(2, readingRead, at(1, 1, 30))
	// 23:30 on 1 November is 25 hours after its midnight.
	event(2, readingSkipped, at(1, 23, 30))
	event(2, readingSaved, at(2, 0, 10))
	event(2, readingRead, at(3, 23, 59))
	// A story read on the stroke of midnight belongs to the new day.
	event(2, readingRead, at(3, 0, 0))
	// Outside the window, opened, and another member's count for nothing.
	event(2, readingRead, at(4, 0, 0))
	event(2, readingRead, time.Date(2026, 10, 31, 23, 59, 0, 0, york))
	event(2, readingOpened, at(2, 12, 0))
	event(3, readingRead, at(2, 12, 0))
	w, err := parseReadingWindow(url.Values{"from": {"2026-11-01"}, "to": {"2026-11-03"}}, york, at(10, 12, 0))
	if err != nil {
		t.Fatal(err)
	}
	days, err := s.readingDays(t.Context(), 2, w)
	if err != nil {
		t.Fatal(err)
	}
	want := []readingCounts{{Read: 2, Skipped: 1}, {Saved: 1}, {Read: 2}}
	if len(days) != len(want) {
		t.Fatalf("%d days, want %d", len(days), len(want))
	}
	for i, d := range days {
		if d.readingCounts != want[i] {
			t.Errorf("day %d %s: %+v, want %+v", i, d.Date, d.readingCounts, want[i])
		}
		if d.Date.Hour() != 0 || d.Date.Location() != york {
			t.Errorf("day %d starts at %s", i, d.Date)
		}
	}
	none, err := s.readingDays(t.Context(), 1, w)
	if err != nil || len(none) != 3 || none[0].readingCounts != (readingCounts{}) {
		t.Fatal("a member with no history got counts", none, err)
	}
}

func calendarDays(start time.Time, reads ...int) []readingDay {
	out := make([]readingDay, len(reads))
	for i, n := range reads {
		out[i] = readingDay{Date: start.AddDate(0, 0, i), readingCounts: readingCounts{Read: n}}
	}
	return out
}

func TestReadingCalendarLayout(t *testing.T) {
	t.Parallel()
	if readingCalendar(nil) != nil {
		t.Fatal("no days gave a calendar")
	}
	// Wednesday 25 November to Wednesday 2 December 2026.
	weeks := readingCalendar(calendarDays(time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC), 0, 1, 2, 3, 4, 8, 0, 6))
	if len(weeks) != 2 {
		t.Fatalf("%d weeks, want 2", len(weeks))
	}
	levels := func(w calendarWeek) string {
		var b strings.Builder
		for _, c := range w.Days {
			if c.Blank {
				b.WriteByte('.')
			} else {
				b.WriteString(strconv.Itoa(c.Level))
			}
		}
		return b.String()
	}
	if got := levels(weeks[0]) + "|" + levels(weeks[1]); got != "..01122|403...." {
		t.Fatalf("levels %s", got)
	}
	if weeks[0].Month != "Nov" || weeks[1].Month != "" {
		t.Errorf("months %q %q: December starts too close to November's label", weeks[0].Month, weeks[1].Month)
	}
	first := weeks[0].Days[2]
	if first.Date != "Wed 25 Nov" || first.Tip != "Nothing read" {
		t.Errorf("first day %+v", first)
	}
	if busy := weeks[1].Days[0]; busy.Tip != "8 read · 0 saved · 0 skipped" || busy.Level != 4 {
		t.Errorf("busiest day %+v", busy)
	}
	// A calendar with nothing read is all level 0, not a division by zero.
	for _, c := range readingCalendar(calendarDays(time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), 0, 0, 0))[0].Days[:3] {
		if c.Level != 0 || c.Blank {
			t.Fatalf("empty day %+v", c)
		}
	}
}

// Whatever the days, every day lands once in order, Monday at the top,
// levels rise with reads, and the busiest day is the darkest.
func TestReadingCalendarProperty(t *testing.T) {
	t.Parallel()
	check := func(seed uint64, offset uint16, length uint16) bool {
		r := rand.New(rand.NewPCG(seed, 1))
		start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(offset%400))
		reads := make([]int, 1+int(length%readingHistoryDays))
		most := 0
		for i := range reads {
			if r.IntN(3) > 0 {
				reads[i] = r.IntN(40)
			}
			most = max(most, reads[i])
		}
		weeks := readingCalendar(calendarDays(start, reads...))
		i, labels := 0, -3
		for w, week := range weeks {
			if week.Month != "" {
				if w-labels < 3 {
					return false
				}
				labels = w
			}
			for row, c := range week.Days {
				if c.Blank {
					if i > 0 && i < len(reads) {
						return false
					}
					continue
				}
				day := start.AddDate(0, 0, i)
				if c.Date != day.Format("Mon 2 Jan") || (int(day.Weekday())+6)%7 != row {
					return false
				}
				switch n := reads[i]; {
				case n == 0 && c.Level != 0, n > 0 && (c.Level < 1 || c.Level > 4), n == most && n > 0 && c.Level != 4:
					return false
				}
				for j := range reads[:i] {
					if reads[j] < reads[i] && levelOf(weeks, start, j) > c.Level {
						return false
					}
				}
				i++
			}
		}
		return i == len(reads) && len(weeks) <= readingHistoryDays/7+2
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 120}); err != nil {
		t.Fatal(err)
	}
}

func levelOf(weeks []calendarWeek, start time.Time, i int) int {
	date := start.AddDate(0, 0, i).Format("Mon 2 Jan")
	for _, w := range weeks {
		for _, c := range w.Days {
			if !c.Blank && c.Date == date {
				return c.Level
			}
		}
	}
	return -1
}

func TestCalendarSize(t *testing.T) {
	t.Parallel()
	for weeks, want := range map[int]string{1: "large", 6: "large", 7: "medium", 16: "medium", 17: "small", 27: "small", 28: "tiny", 54: "tiny"} {
		if got := calendarSize(weeks); got != want {
			t.Errorf("calendarSize(%d) = %q, want %q", weeks, got, want)
		}
	}
}

func TestReadingMix(t *testing.T) {
	t.Parallel()
	if readingMix(readingCounts{Opened: 4}) != nil {
		t.Fatal("opened stories alone drew a bar")
	}
	mix := readingMix(readingCounts{Read: 6, Saved: 1, Skipped: 3, Opened: 9})
	if len(mix) != 3 {
		t.Fatalf("%d segments", len(mix))
	}
	want := []mixSegment{
		{Name: "Read", Class: "chart-read", Count: 6, Share: 60, X: "0.00%", Width: "60.00%", Fits: true},
		{Name: "Saved", Class: "chart-saved", Count: 1, Share: 10, X: "60.00%", Width: "10.00%"},
		{Name: "Skipped", Class: "chart-skipped", Count: 3, Share: 30, X: "70.00%", Width: "30.00%", Fits: true},
	}
	for i := range want {
		if mix[i] != want[i] {
			t.Errorf("segment %d %+v, want %+v", i, mix[i], want[i])
		}
	}
	// A kind with nothing gets no block, and the rest still fill the bar.
	if only := readingMix(readingCounts{Skipped: 2}); len(only) != 1 || only[0].Width != "100.00%" || only[0].Share != 100 {
		t.Fatal("a lone kind did not fill the bar", only)
	}
	if edge := readingMix(readingCounts{Read: 12, Skipped: 88}); !edge[0].Fits || readingMix(readingCounts{Read: 11, Skipped: 89})[0].Fits {
		t.Fatal("labels fit from 12% of the bar")
	}
}

func TestReadingMixProperty(t *testing.T) {
	t.Parallel()
	check := func(read, saved, skipped uint16) bool {
		mix := readingMix(readingCounts{Read: int(read), Saved: int(saved), Skipped: int(skipped)})
		if read == 0 && saved == 0 && skipped == 0 {
			return mix == nil
		}
		end := 0.0
		for _, m := range mix {
			x, _ := strconv.ParseFloat(strings.TrimSuffix(m.X, "%"), 64)
			w, _ := strconv.ParseFloat(strings.TrimSuffix(m.Width, "%"), 64)
			// Each value is rounded to 0.01, so a tiny share can print as 0.00%
			// and neighbors can be up to 0.01 apart.
			if m.Count == 0 || w < 0 || x < end-0.02 || x > end+0.02 || m.Share < 0 || m.Share > 100 {
				return false
			}
			end = x + w
		}
		return end > 99.97 && end < 100.03
	}
	if err := quick.Check(check, nil); err != nil {
		t.Fatal(err)
	}
}

func TestReadingBarsJoinRankings(t *testing.T) {
	t.Parallel()
	if readingBars(readingRanking{}) != nil && len(readingBars(readingRanking{})) != 0 {
		t.Fatal("an empty ranking drew bars")
	}
	row := func(label string, read, skipped int) readingRow {
		return readingRow{Label: label, readingCounts: readingCounts{Read: read, Skipped: skipped, Opened: 1}}
	}
	sport, space, books := row("Sport", 1, 8), row("Space", 4, 0), row("books", 2, 2)
	bars := readingBars(readingRanking{MostRead: []readingRow{space, books, sport}, MostSkipped: []readingRow{sport, books}})
	var got []string
	for _, b := range bars {
		got = append(got, b.Label)
	}
	if strings.Join(got, ",") != "Sport,Space,books" {
		t.Fatalf("bars %q: each row once, busiest first, ties by reads then name", got)
	}
	if b := bars[0]; b.SkipX != "10.00%" || b.SkipWidth != "40.00%" || b.ReadEnd != "55.00%" || b.ReadWidth != "5.00%" {
		t.Errorf("busiest bar %+v", b)
	}
	if b := bars[1]; b.SkipWidth != "0.00%" || b.SkipX != "50.00%" || b.ReadWidth != "20.00%" {
		t.Errorf("unskipped bar %+v", b)
	}
	if bars[0].Tip != "1 read · 8 skipped · 0 saved · 1 opened · 88% skipped" {
		t.Errorf("tip %q", bars[0].Tip)
	}
	if bars[0].Row().Label != "Sport" {
		t.Error("the row actions lost their row")
	}
	// Same label, different source: two rows.
	a, b := sport, sport
	a.FeedID, b.FeedID = 1, 2
	if n := len(readingBars(readingRanking{MostRead: []readingRow{a, b}})); n != 2 {
		t.Errorf("two sources of one name made %d bars", n)
	}
}

// Both arms of every bar meet at the center line and stay within their half.
func TestReadingBarsProperty(t *testing.T) {
	t.Parallel()
	check := func(seed uint64, n uint8) bool {
		r := rand.New(rand.NewPCG(seed, 2))
		var rank readingRanking
		for i := range int(n % 25) {
			row := readingRow{Label: fmt.Sprint("row ", i), readingCounts: readingCounts{Read: r.IntN(50), Skipped: r.IntN(50)}}
			if r.IntN(2) == 0 {
				rank.MostRead = append(rank.MostRead, row)
			} else {
				rank.MostSkipped = append(rank.MostSkipped, row)
			}
		}
		bars := readingBars(rank)
		if len(bars) > readingDashboardRows {
			return false
		}
		widest := 0.0
		for i, b := range bars {
			num := func(s string) float64 { v, _ := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64); return v }
			// Two values rounded to 0.01 can sum up to 0.01 off.
			if num(b.SkipX)+num(b.SkipWidth) < 49.98 || num(b.SkipX)+num(b.SkipWidth) > 50.02 || num(b.ReadEnd)-num(b.ReadWidth) < 49.98 || num(b.ReadEnd)-num(b.ReadWidth) > 50.02 ||
				num(b.SkipWidth) > readingBarArm || num(b.ReadWidth) > readingBarArm {
				return false
			}
			if i > 0 && bars[i-1].Read+bars[i-1].Skipped < b.Read+b.Skipped {
				return false
			}
			widest = max(widest, num(b.SkipWidth), num(b.ReadWidth))
		}
		return len(bars) == 0 || widest == readingBarArm || bars[0].Read+bars[0].Skipped == 0
	}
	if err := quick.Check(check, nil); err != nil {
		t.Fatal(err)
	}
}

var inlineStyle = regexp.MustCompile(`\sstyle=`)

func TestReadingChartsRender(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	feed := recommendationSource(t, s, 2, "charts-source", false)
	if _, err := s.DB.Exec("INSERT INTO subscription_tags(user_id,feed_id,tag) VALUES(2,?,'Garden')", feed.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i, kind := range []string{readingRead, readingRead, readingSkipped, readingSaved} {
		id := recommendationStory(t, s, feed.ID, 0, fmt.Sprint("Chart story ", i), now)
		if _, err := s.DB.Exec("INSERT INTO story_topics(entry_id,labels) VALUES(?,?)", id, `["Gardening"]`); err != nil {
			t.Fatal(err)
		}
		readingEvent(t, s, 2, id, kind, now.Add(-time.Duration(i)*24*time.Hour))
	}
	page := h.request(2, "GET", "/reading?days=7", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK {
		t.Fatal(page.Code)
	}
	for _, want := range []string{
		`<figure class="reading-mix">`, `aria-label="What you did with stories: Read 2, 50%, Saved 1, 25%, Skipped 1, 25%"`,
		`>50%</text>`, `<figcaption class="chart-legend">`,
		`<h2 id="reading-days-title">Day by day</h2>`, `class="reading-calendar calendar-large"`, `<summary>Show day by day</summary>`,
		`class="heat heat-4" data-chart-tip="1 read · 0 saved · 0 skipped"`,
		`<ol class="reading-bars">`, `aria-label="Gardening: 2 read · 1 skipped · 1 saved · 0 opened · 33% skipped"`, `tabindex="0"`,
		`<summary>Show as a table</summary>`, `<th scope="row">Gardening</th><td>2</td><td>0</td><td>1</td><td>1</td><td>33%</td>`,
		`<script src="/static/reading-charts.js" defer></script>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if strings.Contains(body, `class="reading-list"`) {
		t.Error("the old lists are still drawn")
	}
	if inlineStyle.MatchString(body) {
		t.Error("the charts use inline styles, which the policy blocks")
	}
	if strings.Count(body, `<details class="reading-table">`) != 4 {
		t.Error("every chart needs its table")
	}
	empty := h.request(3, "GET", "/reading", nil).Body.String()
	if strings.Contains(empty, `class="reading-mix"`) || strings.Contains(empty, `class="reading-bars"`) {
		t.Error("a member with no history got charts")
	}
	if strings.Contains(h.request(2, "GET", "/", nil).Body.String(), "reading-charts.js") {
		t.Error("the chart script loads on the shelves")
	}
	if got := h.request(0, "GET", "/static/reading-charts.js", nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "textContent") || strings.Contains(got.Body.String(), "innerHTML") {
		t.Errorf("chart script %d, or it writes HTML", got.Code)
	}
}

func TestReadingChartsEscapeLabels(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	feed := recommendationSource(t, s, 2, "escape-source", false)
	if _, err := s.DB.Exec("UPDATE feeds SET title=? WHERE id=?", `" onmouseover="alert(1)`, feed.ID); err != nil {
		t.Fatal(err)
	}
	id := recommendationStory(t, s, feed.ID, 0, "Escape story", time.Now())
	if _, err := s.DB.Exec("INSERT INTO story_topics(entry_id,labels) VALUES(?,?)", id, `["</text><script>x()</script>","‮evil"]`); err != nil {
		t.Fatal(err)
	}
	readingEvent(t, s, 2, id, readingRead, time.Now())
	body := h.request(2, "GET", "/reading", nil).Body.String()
	for _, raw := range []string{`" onmouseover="alert(1)`, `<script>x()`, `</text><script>`} {
		if strings.Contains(body, raw) {
			t.Errorf("the charts show %q unescaped", raw)
		}
	}
	if !strings.Contains(body, `data-chart-label="&#34; onmouseover=&#34;alert(1)`) {
		t.Error("the source's name is not kept, escaped, in its chart label")
	}
}
