// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"hash/maphash"
	"log/slog"
	"sync"
	"time"

	"github.com/airencracken/tidings/internal/meaning"
)

const (
	// sensesKept is how many stories' senses are kept at least, about 7 MiB.
	// Up to twice as many can be.
	sensesKept = 40000
	// senseOpening is how much of a story is read for its sense.
	senseOpening = 1000
)

// senseCache keeps what stories are about, so that a page only has to work
// out new ones. It goes by the words themselves, so a story that changed is
// read again. A restart may lose it.
type senseCache struct {
	mu          sync.Mutex
	seed        maphash.Seed
	recent, old map[uint64]meaning.Sense
	// entry and listed are the last stories the background work has read.
	entry, listed int64
}

func newSenseCache() *senseCache {
	return &senseCache{seed: maphash.MakeSeed(), recent: map[uint64]meaning.Sense{}}
}

func (c *senseCache) of(net *meaning.Net, title, body string) meaning.Sense {
	body = body[:min(len(body), senseOpening)]
	var h maphash.Hash
	h.SetSeed(c.seed)
	_, _ = h.WriteString(title)
	_ = h.WriteByte(0)
	_, _ = h.WriteString(body)
	key := h.Sum64()
	c.mu.Lock()
	s, ok := c.recent[key]
	if !ok {
		s, ok = c.old[key]
	}
	c.mu.Unlock()
	if !ok {
		s = net.Sense(title, body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, have := c.recent[key]; !have {
		if len(c.recent) >= sensesKept {
			c.old, c.recent = c.recent, map[uint64]meaning.Sense{}
		}
		c.recent[key] = s
	}
	return s
}

// keepSenses reads new stories for Worth a look. The page can do without.
func (a *App) keepSenses(ctx context.Context, now time.Time) {
	if err := a.readSenses(ctx, now); err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "read stories for Worth a look", "error", err)
	}
}

// readSenses works out the senses of recent stories in the background, so that
// nobody waits for them. The first run reads what is already there.
func (a *App) readSenses(ctx context.Context, now time.Time) error {
	net, err := meaning.Default()
	if err != nil {
		return err
	}
	for _, from := range []struct {
		query string
		days  int
		last  *int64
	}{
		{"SELECT id,title,substr(body,1,1000) FROM entries WHERE id>? AND published>=? ORDER BY id LIMIT 5000", recommendationDays, &a.senses.entry},
		{"SELECT rowid,title,substr(body,1,1000) FROM catalog_profile_stories WHERE rowid>? AND published>=? AND link<>'' ORDER BY rowid LIMIT 5000", lookNewDays, &a.senses.listed},
	} {
		for ctx.Err() == nil {
			rows, err := a.Store.DB.QueryContext(ctx, from.query, *from.last, now.AddDate(0, 0, -from.days).Unix())
			if err != nil {
				return err
			}
			type story struct{ title, body string }
			var batch []story
			for rows.Next() {
				var s story
				if err := rows.Scan(from.last, &s.title, &s.body); err != nil {
					_ = rows.Close()
					return err
				}
				batch = append(batch, s)
			}
			_ = rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, s := range batch {
				a.senses.of(net, s.title, s.body)
			}
			if len(batch) == 0 {
				break
			}
		}
	}
	return ctx.Err()
}
