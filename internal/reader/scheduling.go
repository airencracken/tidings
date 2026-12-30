package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const minPoll = 5 * time.Minute
const maxPoll = 24 * time.Hour

// quietPoll is the longest wait for a source with nothing new. A source that
// seldom posts is often one a reader least wants to miss.
const quietPoll = 6 * time.Hour
const initialPoll = 30 * time.Minute

func pollDelay(previous time.Duration, checked, now int64, added int) time.Duration {
	if previous < minPoll || previous > maxPoll {
		previous = initialPoll
	}
	if checked == 0 {
		return min(quietPoll, previous)
	}
	interval := previous * 2
	if added > 0 {
		elapsed := time.Duration(max(int64(0), min(int64(maxPoll/time.Second), now-checked))) * time.Second
		target := max(minPoll, min(maxPoll, elapsed/time.Duration(added)))
		interval = (previous + target) / 2
	}
	return max(minPoll, min(quietPoll, interval))
}

// A source that posted in the last postingWindow is checked by how often it
// posts: about four times per average gap between its stories, so a story
// waits on average an eighth of that gap, and never less often than
// activePoll. Quiet nights do not stretch the wait, since a check that finds
// nothing costs the publisher a conditional request. Only a source silent
// for the whole window backs off further, toward quietPoll.
const postingWindow = 14 * 24 * time.Hour
const activePoll = time.Hour
const busyPoll = 10 * time.Minute

// postingDelay is the wait between checks of a source that published the
// given number of stories in the last postingWindow, and false when it
// published none.
func postingDelay(recent int) (time.Duration, bool) {
	if recent <= 0 {
		return 0, false
	}
	return max(busyPoll, min(activePoll, postingWindow/time.Duration(recent)/4)), true
}

func publisherDelay(header http.Header, now time.Time) time.Time {
	var until time.Time
	for _, part := range strings.Split(header.Get("Cache-Control"), ",") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.EqualFold(name, "max-age") {
			if seconds, err := strconv.ParseInt(strings.Trim(value, "\""), 10, 64); err == nil && seconds > 0 {
				until = now.Add(time.Duration(min(seconds, int64(maxPoll/time.Second))) * time.Second)
			}
		}
	}
	if expires, err := http.ParseTime(header.Get("Expires")); err == nil && expires.After(until) {
		until = expires
	}
	if until.After(now.Add(maxPoll)) {
		until = now.Add(maxPoll)
	}
	return until
}

func retryAfter(raw string, now time.Time) time.Time {
	var until time.Time
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds > 0 {
		until = now.Add(time.Duration(min(seconds, int64(maxPoll/time.Second))) * time.Second)
	} else if date, err := http.ParseTime(raw); err == nil {
		until = date
	}
	if until.Before(now) {
		return time.Time{}
	}
	if until.After(now.Add(maxPoll)) {
		return now.Add(maxPoll)
	}
	return until
}

type publisherError struct {
	Status int
	Retry  time.Time
}

func (e *publisherError) Error() string { return fmt.Sprintf("publisher returned HTTP %d", e.Status) }

// maxBackoff caps the wait between checks of a failing source.
const maxBackoff = 6 * time.Hour

// movedChecks is how many fetches in a row must end, through permanent
// redirects only, at the same public address before the stored address
// changes.
const movedChecks = 3

// scheduledPerRun bounds how many due sources one scheduled run fetches.
// After downtime the rest wait for the next minute's run, most overdue
// first, instead of every source being fetched at once.
const scheduledPerRun = 60

// scheduleJitter returns a number in [0,1) that spreads checks out so
// sources added together do not stay in step. Tests replace it.
var scheduleJitter = rand.Float64

// failureBackoff is the wait after the given number of failures in a row:
// five minutes doubling each time, within 20% either way, never more than
// maxBackoff.
func failureBackoff(failures int, jitter float64) time.Duration {
	base := min(maxBackoff, minPoll*time.Duration(1<<min(max(failures, 1)-1, 7)))
	return min(maxBackoff, time.Duration(float64(base)*(0.8+0.4*jitter)))
}

// failureStatus explains a failed check and what Tidings will do next. It
// is stored as the source's error and shown wherever the source is listed.
func failureStatus(failure error, failures int, delay time.Duration, retry time.Time, gone bool) string {
	message := plainText(failure.Error(), 200)
	switch {
	case gone:
		return message + ". The publisher says this feed is gone, so Tidings has stopped checking it. Remove the source, or ask your host to refresh all sources to try again."
	case !retry.IsZero():
		return message + ". The publisher asked Tidings to wait, so the next check is no sooner than it asked."
	case failures > 1:
		return fmt.Sprintf("%s. %d checks in a row have failed, so Tidings now waits about %s between tries, and never more than %s.", message, failures, roughDuration(delay), roughDuration(maxBackoff))
	default:
		return message + "."
	}
}

// roughDuration names a wait in whole minutes or hours.
func roughDuration(d time.Duration) string {
	if d >= 90*time.Minute {
		return fmt.Sprintf("%d hours", int((d+30*time.Minute)/time.Hour))
	}
	minutes := max(1, int((d+30*time.Second)/time.Minute))
	if minutes == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", minutes)
}

func (s *Store) recordFetchFailure(ctx context.Context, id int64, failure error, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var failures int
	if err = tx.QueryRowContext(ctx, "SELECT failures FROM feeds WHERE id=?", id).Scan(&failures); err != nil {
		return err
	}
	failures = min(failures+1, 20)
	delay := failureBackoff(failures, scheduleJitter())
	next := now.Add(delay)
	var retry time.Time
	gone := false
	var upstream *publisherError
	if errors.As(failure, &upstream) {
		retry = upstream.Retry
		gone = upstream.Status == http.StatusGone
		if retry.After(next) {
			next = retry
		}
	}
	retryAfter := int64(0)
	if !retry.IsZero() {
		retryAfter = retry.Unix()
	}
	_, err = tx.ExecContext(ctx, "UPDATE feeds SET checked=?,error=?,failures=?,next_check=?,retry_after=?,gone=? WHERE id=?",
		now.Unix(), plainText(failureStatus(failure, failures, delay, retry, gone), 400), failures, next.Unix(), retryAfter, gone, id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// A slow host occupies just one slot, even if it has hundreds of feeds.
// Requeue that host at the back after each fetch. The dispatcher owns the
// slices and drains all started work before returning on cancellation.
func runPublisherQueues(ctx context.Context, feeds []Feed, fetch func(Feed)) {
	var ready [][]Feed
	index := make(map[string]int)
	for _, f := range feeds {
		u, err := url.Parse(f.URL)
		if err != nil {
			continue
		}
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		i, ok := index[host]
		if !ok {
			i = len(ready)
			index[host] = i
			ready = append(ready, nil)
		}
		ready[i] = append(ready[i], f)
	}
	const slots = 4
	done := make(chan []Feed, slots)
	active := 0
	for {
		for len(ready) > 0 && active < slots && ctx.Err() == nil {
			queue := ready[0]
			ready = ready[1:]
			active++
			go func() {
				fetch(queue[0])
				done <- queue[1:]
			}()
		}
		if active == 0 {
			return
		}
		remaining := <-done
		active--
		if len(remaining) > 0 {
			ready = append(ready, remaining)
		}
	}
}

// refreshCooldown is how soon after a check a reader's refresh may check a
// source again.
const refreshCooldown = 5 * time.Minute

// refreshAllowed reports whether a refresh may check a source now. Stored
// times more than maxPoll ahead were written while the clock ran ahead, as
// no schedule, backoff or Retry-After reaches that far, so they hold nothing
// back; a check stamped later than the cooldown ahead is treated the same,
// since a check cannot happen in the future.
func refreshAllowed(now time.Time, checked, next, retryAfter int64, failures int, gone, force bool) bool {
	unix := now.Unix()
	ahead := now.Add(maxPoll).Unix()
	// A publisher's Retry-After holds even for an owner's forced refresh.
	if retryAfter > unix && retryAfter <= ahead {
		return false
	}
	if force {
		return true
	}
	// Only an owner's forced refresh tries a feed the publisher called gone
	// or bypasses a failing source's backoff.
	if gone || failures > 0 && next > unix && next <= ahead {
		return false
	}
	since := unix - checked
	cooldown := int64(refreshCooldown / time.Second)
	return since >= cooldown || since < -cooldown
}

func (a *App) refreshSource(f Feed, force bool) {
	var checked, next, retryAfter int64
	var failures int
	var gone bool
	if err := a.Store.DB.QueryRowContext(a.ctx, "SELECT checked,next_check,retry_after,failures,gone FROM feeds WHERE id=?", f.ID).Scan(&checked, &next, &retryAfter, &failures, &gone); err != nil {
		return
	}
	if !refreshAllowed(time.Now(), checked, next, retryAfter, failures, gone, force) {
		return
	}
	started := time.Now()
	result, err := a.Fetcher.Fetch(a.ctx, f.URL, f.ETag, f.Modified)
	result.Took = time.Since(started)
	if err == nil {
		err = a.Store.ApplyFetch(a.ctx, f, result)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		if failure := a.Store.recordFetchFailure(a.ctx, f.ID, err, time.Now()); failure != nil && !errors.Is(failure, context.Canceled) {
			slog.Error("record refresh failure", "error", failure)
		}
		if failure := recordFeedCheck(a.ctx, a.Store.DB, f.ID, failedCheck(err, result.Took, time.Now())); failure != nil && !errors.Is(failure, context.Canceled) {
			slog.Error("record feed check", "error", failure)
		}
	}
}

// Kept small enough for a transaction to use the same schedule state as its
// article upserts. A failed upsert never advances the next check.
func saveSchedule(ctx context.Context, tx *sql.Tx, id int64, added int, notBefore time.Time, gap bool) error {
	var checked, interval int64
	if err := tx.QueryRowContext(ctx, "SELECT checked,poll_interval FROM feeds WHERE id=?", id).Scan(&checked, &interval); err != nil {
		return err
	}
	now := time.Now()
	// The posting rate counts stories, not feed keys: a feed that re-lists
	// its stories under new keys has not posted them again.
	rows, err := tx.QueryContext(ctx, `SELECT url FROM entries WHERE feed_id=? AND import_owner IS NULL AND published>? AND published<=?`,
		id, now.Add(-postingWindow).Unix(), now.Add(time.Hour).Unix())
	if err != nil {
		return err
	}
	var links []string
	for rows.Next() {
		var link string
		if err = rows.Scan(&link); err != nil {
			rows.Close()
			return err
		}
		links = append(links, link)
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if err = rows.Err(); err != nil {
		return err
	}
	delay, active := postingDelay(distinctLinks(links))
	if !active {
		delay = pollDelay(time.Duration(interval)*time.Second, checked, now.Unix(), added)
	}
	// Every item was new, so stories may have come and gone unseen: check
	// again well within the time the feed took to fill.
	if gap && checked > 0 {
		delay = gapDelay(delay, now.Sub(time.Unix(checked, 0)))
	}
	// The stored interval stays exact; only the next check is spread out.
	next := now.Add(time.Duration(float64(delay) * (0.9 + 0.2*scheduleJitter())))
	if notBefore.After(next) {
		next = notBefore
	}
	if next.After(now.Add(maxPoll)) {
		next = now.Add(maxPoll)
	}
	_, err = tx.ExecContext(ctx, "UPDATE feeds SET checked=?,error='',failures=0,poll_interval=?,next_check=?,retry_after=0,gone=0 WHERE id=?", now.Unix(), int64(delay/time.Second), next.Unix(), id)
	return err
}
