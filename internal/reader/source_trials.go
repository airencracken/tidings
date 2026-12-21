// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"log/slog"
	"time"
)

// A trial follow is a personal subscription that ends by itself unless the
// member keeps it. Following the source any other way also keeps it.
const (
	trialLength = 14 * 24 * time.Hour
	// trialRemembered is how long an ended trial stays on the Sources page.
	trialRemembered = 14 * 24 * time.Hour
	// trialReminder is how long before a trial ends the reading view says so.
	trialReminder = 3 * 24 * time.Hour
)

// trialEnds is when a source's running trial ends, or 0 without one.
const trialEnds = `coalesce((SELECT t.ends FROM source_trials t WHERE t.user_id=s.user_id AND t.feed_id=f.id AND t.ended=0),0)`

// startTrial marks a subscription just added in tx as a trial.
func startTrial(ctx context.Context, tx *sql.Tx, user, feed, ends int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO source_trials(user_id,feed_id,ends) VALUES(?,?,?)`, user, feed, ends)
	return err
}

// keepTrial makes a running trial an ordinary subscription, and reports
// whether there was one.
func keepTrial(ctx context.Context, tx *sql.Tx, user, feed int64) (bool, error) {
	result, err := tx.ExecContext(ctx, `DELETE FROM source_trials WHERE user_id=? AND feed_id=? AND ended=0`, user, feed)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// moveTrial carries a member's trial to a source's new address, before the
// subscription itself moves. A member who follows either address for good
// follows the new one for good.
func moveTrial(ctx context.Context, tx *sql.Tx, user, from, to int64) error {
	for _, q := range []string{
		`DELETE FROM source_trials WHERE user_id=?1 AND feed_id=?3 AND ended=0
 AND NOT EXISTS(SELECT 1 FROM source_trials WHERE user_id=?1 AND feed_id=?2 AND ended=0)`,
		`INSERT OR REPLACE INTO source_trials(user_id,feed_id,ends) SELECT user_id,?3,ends FROM source_trials
 WHERE user_id=?1 AND feed_id=?2 AND ended=0
 AND NOT EXISTS(SELECT 1 FROM subscriptions WHERE user_id=?1 AND feed_id=?3)`,
	} {
		if _, err := tx.ExecContext(ctx, q, user, from, to); err != nil {
			return err
		}
	}
	return nil
}

// EndTrials unfollows every source whose trial has run out by now, and
// forgets trials that ended long ago. Saved stories stay, as they do when a
// member unfollows a source.
func (s *Store) EndTrials(ctx context.Context, now time.Time) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, `UPDATE source_trials SET ended=1 WHERE ended=0 AND ends<=?`, now.Unix())
	if err != nil {
		return 0, err
	}
	ended, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if ended > 0 {
		// Following a source again clears its ended trial, so a subscription
		// beside one can only belong to a trial that has just run out.
		if _, err := tx.ExecContext(ctx, `DELETE FROM subscriptions WHERE EXISTS(
 SELECT 1 FROM source_trials t WHERE t.user_id=subscriptions.user_id AND t.feed_id=subscriptions.feed_id AND t.ended=1)`); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM source_trials WHERE ended=1 AND ends<=?`, now.Add(-trialRemembered).Unix()); err != nil {
		return 0, err
	}
	return ended, tx.Commit()
}

// endedTrials lists the sources whose trial lately ran out for one member.
func (s *Store) endedTrials(ctx context.Context, user int64) ([]Feed, error) {
	return s.trials(ctx, `t.user_id=? AND t.ended=1 ORDER BY t.ends DESC,f.title,f.id`, user)
}

// endingTrials lists one member's trials that end soon, soonest first.
func (s *Store) endingTrials(ctx context.Context, user int64, now time.Time) ([]Feed, error) {
	return s.trials(ctx, `t.user_id=? AND t.ended=0 AND t.ends<=? ORDER BY t.ends,f.title,f.id`, user, now.Add(trialReminder).Unix())
}

func (s *Store) trials(ctx context.Context, where string, args ...any) ([]Feed, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT f.id,f.url,f.title,t.ends FROM source_trials t JOIN feeds f ON f.id=t.feed_id WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feed
	for rows.Next() {
		var f Feed
		if err := rows.Scan(&f.ID, &f.URL, &f.Title, &f.TrialEnds); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (a *App) endTrials(ctx context.Context, now time.Time) {
	if n, err := a.Store.EndTrials(ctx, now); err != nil {
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "end trial follows", "error", err)
		}
	} else if n > 0 {
		slog.InfoContext(ctx, "ended trial follows", "count", n)
	}
}
