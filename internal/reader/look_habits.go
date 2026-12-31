// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"math"
	"time"
)

// Members differ in which sources they like, so Worth a look learns that from
// each member's own opens, saves and skips. Nobody else's count, and no source
// starts out better or worse than another.

const (
	// habitDays is how far back it looks, by when a story came out.
	habitDays = 90
	// habitLeast is how many stories from a source a member has opened, saved
	// or skipped before it says anything.
	habitLeast = 5
	// habitPrior is how many stories' worth of the member's usual habit each
	// source starts with, so that a few stories don't say too much.
	habitPrior = 4.0
	// habitMost is the most a source can go up or down by. An interest in the
	// headline counts for more.
	habitMost = 1.5
)

// habit is how much higher or lower a source's stories come, when a member
// liked and skipped that many of them and usual is the share they usually like.
func habit(liked, skipped int, usual float64) float64 {
	if liked+skipped < habitLeast {
		return 0
	}
	// Someone who never skips, or always does, would make one exception count
	// for everything.
	usual = min(0.8, max(0.2, usual))
	odds := func(p float64) float64 { return p / (1 - p) }
	share := (float64(liked) + habitPrior*usual) / (float64(liked+skipped) + habitPrior)
	return min(habitMost, max(-habitMost, math.Log(odds(share)/odds(usual))))
}

// lookHabits is how much higher or lower each source comes for a member, by
// the source's address. A story marked as read says nothing, because Tidings
// marks some itself. Asking for less like a story is about its subject, so it
// doesn't count against the source either.
func (s *Store) lookHabits(ctx context.Context, uid int64, now time.Time) (map[string]float64, error) {
	since := now.AddDate(0, 0, -habitDays).Unix()
	rows, err := s.DB.QueryContext(ctx, `SELECT source,sum(NOT skipped),sum(skipped) FROM (
  SELECT f.url AS source,coalesce(st.skipped,0) AS skipped FROM entries e JOIN feeds f ON f.id=e.feed_id
  LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
  WHERE e.id IN (SELECT entry_id FROM story_visits WHERE user_id=? UNION SELECT entry_id FROM states WHERE user_id=? AND (saved=1 OR skipped=1))
    AND e.published>=?
  UNION ALL SELECT source_key,1 FROM look_choices WHERE user_id=? AND kind='skip' AND source_key<>'' AND created>=?
) GROUP BY source`, uid, uid, uid, since, uid, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type count struct{ liked, skipped int }
	counts, all := map[string]count{}, count{}
	for rows.Next() {
		var source string
		var c count
		if err := rows.Scan(&source, &c.liked, &c.skipped); err != nil {
			return nil, err
		}
		counts[source] = c
		all.liked, all.skipped = all.liked+c.liked, all.skipped+c.skipped
	}
	usual := float64(all.liked+1) / float64(all.liked+all.skipped+2)
	out := map[string]float64{}
	for source, c := range counts {
		if by := habit(c.liked, c.skipped, usual); by != 0 {
			out[source] = by
		}
	}
	return out, rows.Err()
}
