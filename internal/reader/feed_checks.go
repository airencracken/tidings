// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Each feed check leaves a short record, so the owner can see whether a
// source is being fetched, what it sends and whether stories slip past.
// These are server-log style: nothing says who asked for a check or who
// follows the source.

// Check outcomes.
const (
	checkNew         = "new"
	checkUnchanged   = "unchanged"
	checkNotModified = "not-modified"
	checkFailed      = "failed"
)

// keptChecks is how many checks each source remembers.
const keptChecks = 50

// gapItems is the fewest items a feed must list before a check where every
// item is new counts as a possible gap: a feed of two or three items is
// often all new simply because the source posts rarely.
const gapItems = 5

// feedCheck is one check of one source.
type feedCheck struct {
	At                    time.Time
	Outcome               string
	Status                int
	Items, Added, Skipped int
	Gap                   bool
	Bytes                 int
	Took                  time.Duration
	Error                 string
}

// dbExecer is a database or a transaction.
type dbExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// possibleGap reports a check that may have missed stories: the feed had
// been fetched before, it lists enough items to tell, and every one was
// new, so more may have come and gone since the last check.
func possibleGap(fetchedBefore bool, items, added int) bool {
	return fetchedBefore && items >= gapItems && added == items
}

// storyAddress names a story by its cleaned link, so the same story under
// a new feed key, a tracking parameter or the other scheme is recognized.
// A story without a link has no address and is always its own story.
func storyAddress(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	clean := CleanArticleURL(raw)
	if scheme, rest, ok := strings.Cut(clean, "://"); ok && (strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https")) {
		return strings.ToLower(rest[:hostEnd(rest)]) + rest[hostEnd(rest):]
	}
	return clean
}

// hostEnd is where the host part of a scheme-less address ends.
func hostEnd(rest string) int {
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		return i
	}
	return len(rest)
}

// distinctStories counts stories by address: links that clean to the same
// address count once, and every story without a link counts by itself.
func distinctStories(urls []string) int {
	seen := map[string]bool{}
	count := 0
	for _, u := range urls {
		address := storyAddress(u)
		if address == "" {
			count++
			continue
		}
		if !seen[address] {
			seen[address] = true
			count++
		}
	}
	return count
}

// freshStories counts the stories a fetch added that are new to the source
// for scheduling: a story already stored under the same address, or listed
// twice in the fetch, is a feed changing its keys, not a new story. A feed
// that changes every key on every fetch would otherwise look like a gap
// each time and be checked at minPoll forever.
func freshStories(ctx context.Context, db queryer, feedID int64, added []followCandidate) (int, error) {
	if len(added) == 0 {
		return 0, nil
	}
	ids := make(map[int64]bool, len(added))
	for _, c := range added {
		ids[c.id] = true
	}
	rows, err := db.QueryContext(ctx, `SELECT id,url FROM entries WHERE feed_id=? AND import_owner IS NULL AND url<>''`, feedID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	known := map[string]bool{}
	for rows.Next() {
		var id int64
		var link string
		if err = rows.Scan(&id, &link); err != nil {
			return 0, err
		}
		if address := storyAddress(link); address != "" && !ids[id] {
			known[address] = true
		}
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	fresh := 0
	for _, c := range added {
		address := storyAddress(c.url)
		if address == "" {
			fresh++
			continue
		}
		if !known[address] {
			known[address] = true
			fresh++
		}
	}
	return fresh, nil
}

// gapDelay is how soon to check a source again after a possible gap: well
// within the time it took the feed to fill with new items, since the
// publisher posts at least that fast.
func gapDelay(delay, sinceLastCheck time.Duration) time.Duration {
	return max(minPoll, min(delay, sinceLastCheck/4))
}

// recordFeedCheck stores a check and forgets the source's older ones.
func recordFeedCheck(ctx context.Context, db dbExecer, feedID int64, c feedCheck) error {
	if _, err := db.ExecContext(ctx, `INSERT INTO feed_checks(feed_id,at,outcome,status,items,added,skipped,gap,bytes,millis,error) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		feedID, c.At.Unix(), c.Outcome, max(0, min(c.Status, 999)), max(0, c.Items), max(0, min(c.Added, c.Items)), max(0, c.Skipped), c.Gap,
		max(0, c.Bytes), max(0, c.Took.Milliseconds()), plainText(c.Error, 300)); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `DELETE FROM feed_checks WHERE feed_id=? AND id<=(
 SELECT id FROM feed_checks WHERE feed_id=? ORDER BY id DESC LIMIT 1 OFFSET ?)`, feedID, feedID, keptChecks)
	return err
}

// failedCheck describes a check that failed, in the words the source's
// page uses, without anything the publisher sent.
func failedCheck(err error, took time.Duration, now time.Time) feedCheck {
	c := feedCheck{At: now, Outcome: checkFailed, Took: took}
	var publisher *publisherError
	if errors.As(err, &publisher) {
		c.Status = publisher.Status
	}
	c.Error = err.Error()
	return c
}
