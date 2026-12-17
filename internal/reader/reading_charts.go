// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The Your reading charts are drawn on the server as SVG with percentage
// geometry, so they need no script and no inline styles; a small script
// only adds tooltips. Colours come from the stylesheet: read is blue,
// skipped orange and saved aqua on every chart.

// readingDay is one day of a member's reading, in their time zone.
type readingDay struct {
	Date time.Time
	readingCounts
}

// readingDays counts each day's reads, saves and skips within the window.
// Days run midnight to midnight in the member's zone, so a day that gains or
// loses an hour to daylight saving still holds exactly its own stories.
func (s *Store) readingDays(ctx context.Context, uid int64, w readingWindow) ([]readingDay, error) {
	var days []readingDay
	var starts []int64
	for d := w.From; d.Before(w.Until); d = d.AddDate(0, 0, 1) {
		days = append(days, readingDay{Date: d})
		starts = append(starts, d.Unix())
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT kind,at FROM reading_events
WHERE user_id=? AND at>=? AND at<? AND kind IN ('read','saved','skipped')`, uid, w.From.Unix(), w.Until.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var at int64
		if err := rows.Scan(&kind, &at); err != nil {
			return nil, err
		}
		i := sort.Search(len(starts), func(i int) bool { return starts[i] > at }) - 1
		if i < 0 {
			continue
		}
		switch kind {
		case readingRead:
			days[i].Read++
		case readingSaved:
			days[i].Saved++
		case readingSkipped:
			days[i].Skipped++
		}
	}
	return days, rows.Err()
}

// calendarCell is one day square of the heatmap. Level 0 is a day with
// nothing read; levels 1 to 4 split the busiest day's reads into quarters.
type calendarCell struct {
	Blank bool
	Level int
	Date  string
	Tip   string
}

// calendarWeek is one column of the heatmap, Monday at the top. Month names
// the month that starts in this week, when there is room to print it.
type calendarWeek struct {
	Month string
	Days  [7]calendarCell
}

// readingCalendar lays the days out in week columns.
func readingCalendar(days []readingDay) []calendarWeek {
	if len(days) == 0 {
		return nil
	}
	most := 0
	for _, d := range days {
		most = max(most, d.Read)
	}
	var weeks []calendarWeek
	lastLabel := -3
	for i, d := range days {
		row := (int(d.Date.Weekday()) + 6) % 7
		if i == 0 || row == 0 {
			weeks = append(weeks, calendarWeek{})
			for r := range 7 {
				weeks[len(weeks)-1].Days[r].Blank = true
			}
		}
		week := len(weeks) - 1
		if (i == 0 || d.Date.Day() == 1) && week-lastLabel >= 3 {
			weeks[week].Month, lastLabel = d.Date.Format("Jan"), week
		}
		level := 0
		if d.Read > 0 {
			level = (4*d.Read + most - 1) / most
		}
		weeks[week].Days[row] = calendarCell{Level: level, Date: d.Date.Format("Mon 2 Jan"), Tip: dayTip(d.readingCounts)}
	}
	return weeks
}

// calendarSize picks the heatmap's square size: a short window gets big
// squares, a long one small squares so a year still fits most screens.
func calendarSize(weeks int) string {
	switch {
	case weeks <= 6:
		return "large"
	case weeks <= 16:
		return "medium"
	case weeks <= 27:
		return "small"
	}
	return "tiny"
}

func dayTip(c readingCounts) string {
	if c.Read+c.Saved+c.Skipped == 0 {
		return "Nothing read"
	}
	return fmt.Sprintf("%d read · %d saved · %d skipped", c.Read, c.Saved, c.Skipped)
}

// mixSegment is one block of the segmented bar that splits what the member
// did with stories. Fits says whether its share is wide enough to print.
type mixSegment struct {
	Name, Class string
	Count       int
	Share       int
	X, Width    string
	Fits        bool
}

// readingMix splits the window's reads, saves and skips into blocks.
func readingMix(c readingCounts) []mixSegment {
	total := c.Read + c.Saved + c.Skipped
	if total == 0 {
		return nil
	}
	var out []mixSegment
	x := 0.0
	for _, part := range []struct {
		name, class string
		count       int
	}{{"Read", "chart-read", c.Read}, {"Saved", "chart-saved", c.Saved}, {"Skipped", "chart-skipped", c.Skipped}} {
		if part.count == 0 {
			continue
		}
		width := float64(part.count) * 100 / float64(total)
		share := (part.count*100 + total/2) / total
		out = append(out, mixSegment{Name: part.name, Class: part.class, Count: part.count, Share: share,
			X: percent(x), Width: percent(width), Fits: width >= 12})
		x += width
	}
	return out
}

// readingBar is one row of a ranking's two-sided chart: skipped stories
// to the left of the centre line, read stories to the right.
type readingBar struct {
	readingRow
	SkipX, SkipWidth, ReadEnd, ReadWidth string
	Tip                                  string
}

// Row is the bar's source, tag or topic, for the row actions.
func (b readingBar) Row() readingRow { return b.readingRow }

// readingBarArm is how much of the row each side may fill, in percent,
// leaving room past the longest bar for its number.
const readingBarArm = 40.0

// readingBars joins a ranking's most read and most skipped rows, busiest
// first, and scales both sides to the same length so they compare.
func readingBars(r readingRanking) []readingBar {
	seen := map[string]bool{}
	var rows []readingRow
	for _, row := range slices.Concat(r.MostRead, r.MostSkipped) {
		key := row.Label + "\x00" + strconv.FormatInt(row.FeedID, 10) + "\x00" + row.Tag
		if !seen[key] {
			seen[key] = true
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(rows, func(a, b readingRow) int {
		return cmp.Or(cmp.Compare(b.Read+b.Skipped, a.Read+a.Skipped), cmp.Compare(b.Read, a.Read),
			cmp.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)))
	})
	rows = rows[:min(len(rows), readingDashboardRows)]
	most := 0
	for _, row := range rows {
		most = max(most, row.Read, row.Skipped)
	}
	out := make([]readingBar, 0, len(rows))
	for _, row := range rows {
		skip, read := 0.0, 0.0
		if most > 0 {
			skip, read = float64(row.Skipped)*readingBarArm/float64(most), float64(row.Read)*readingBarArm/float64(most)
		}
		tip := fmt.Sprintf("%d read · %d skipped · %d saved · %d opened", row.Read, row.Skipped, row.Saved, row.Opened)
		if share := row.SkipShare(); share >= 0 {
			tip += fmt.Sprintf(" · %d%% skipped", share)
		}
		out = append(out, readingBar{readingRow: row, SkipX: percent(50 - skip), SkipWidth: percent(skip),
			ReadEnd: percent(50 + read), ReadWidth: percent(read), Tip: tip})
	}
	return out
}

// percent writes a share of a chart's width for an SVG attribute.
func percent(v float64) string {
	return strconv.FormatFloat(v, 'f', 2, 64) + "%"
}
