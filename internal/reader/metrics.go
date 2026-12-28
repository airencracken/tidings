// SPDX-License-Identifier: AGPL-3.0-or-later
package reader

import (
	"context"
	"github.com/airencracken/comfylib/admin"
	"github.com/airencracken/comfylib/analytics"
	"time"
)

// Metrics returns aggregate instance totals from one bounded read snapshot.
// Authorization is performed by the owner/admin HTTP handler before this call.
func (s *Store) Metrics(ctx context.Context, now time.Time) ([]admin.Metric, error) {
	return admin.Collect(ctx, s.DB, []admin.Query{
		{Label: "Members", SQL: "SELECT count(*) FROM users WHERE suspended=0 AND join_nonce IS NULL", Detail: "", Bytes: false},
		{Label: "Sources", SQL: "SELECT count(*) FROM feeds WHERE url<>?", Args: []any{savedPagesURL}, Detail: "", Bytes: false},
		{Label: "Subscriptions", SQL: "SELECT count(*) FROM subscriptions", Detail: "", Bytes: false},
		{Label: "Cached stories", SQL: "SELECT count(*) FROM entries WHERE site=''", Detail: "Pages members saved themselves are not counted.", Bytes: false},
		{Label: "Sources with errors", SQL: "SELECT count(*) FROM feeds WHERE error<>''", Detail: "", Bytes: false},
		{Label: "Recent stories", SQL: "SELECT count(*) FROM entries WHERE published>=? AND published<=? AND site=''", Detail: "Published in the last 7 days; this does not measure reading activity.", Bytes: false, Args: []any{analytics.WindowStart(now).Unix(), now.Unix()}},
		{Label: "Database size", SQL: "SELECT (SELECT page_count FROM pragma_page_count)*(SELECT page_size FROM pragma_page_size)", Bytes: true, Detail: "Main database allocation; temporary logs, cached media and backups are separate."},
	})
}
