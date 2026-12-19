// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"strings"
)

// incomingKeys lists every key a fetch's stories have or had, so a
// stored row that belongs to one of them is never adopted by another.
func incomingKeys(entries []Entry) map[string]bool {
	keys := make(map[string]bool, len(entries))
	for _, e := range entries {
		keys[e.Key] = true
		for _, old := range e.legacyKeys {
			keys[old] = true
		}
	}
	return keys
}

// adoptLegacyEntry moves a story Tidings stored under an earlier form of
// its key onto its current key, so changing how keys are computed does not
// show every story twice. A row stored under one of e's legacy keys is
// adopted; failing that, a story keyed on its address adopts the latest row
// at the same address, whatever tracking fields or scheme it was stored
// with, unless that row belongs to another story in this fetch. It reports
// whether a row was adopted. Callers check first that no row has e.Key.
func adoptLegacyEntry(ctx context.Context, tx *sql.Tx, feedID int64, e Entry, incoming map[string]bool) (bool, error) {
	for _, old := range e.legacyKeys {
		if old == e.Key {
			continue
		}
		// Private copies restored from an export name the key the
		// publisher's story had; keep them pointing at it.
		if _, err := tx.ExecContext(ctx, `UPDATE entries SET original_key=? WHERE feed_id=? AND import_owner IS NOT NULL AND original_key=?`, e.Key, feedID, old); err != nil {
			return false, err
		}
		res, err := tx.ExecContext(ctx, `UPDATE entries SET key=? WHERE feed_id=? AND key=? AND import_owner IS NULL`, e.Key, feedID, old)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return n > 0, err
		}
	}
	if !e.linkKeyed {
		return false, nil
	}
	addresses := []string{e.URL}
	if rest, ok := strings.CutPrefix(e.URL, "https://"); ok {
		addresses = append(addresses, "http://"+rest)
	} else if rest, ok := strings.CutPrefix(e.URL, "http://"); ok {
		addresses = append(addresses, "https://"+rest)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,key FROM entries WHERE feed_id=? AND import_owner IS NULL AND url IN (?,?) ORDER BY id DESC LIMIT 16`, feedID, addresses[0], addresses[len(addresses)-1])
	if err != nil {
		return false, err
	}
	var id int64
	found := false
	for rows.Next() {
		var key string
		if err = rows.Scan(&id, &key); err != nil {
			rows.Close()
			return false, err
		}
		if !incoming[key] {
			found = true
			break
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err = rows.Close(); err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE entries SET key=? WHERE id=?`, e.Key, id)
	return err == nil, err
}
