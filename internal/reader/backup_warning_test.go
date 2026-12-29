// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/airencracken/comfylib/autobackup"
	"github.com/airencracken/comfylib/autobackup/autobackuptest"
)

// Owners learn that backups have stopped from the page they open first.
// Members never do.
func TestOwnersAreWarnedWhenBackupsStop(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	autobackuptest.CheckWarning(t, autobackuptest.App{
		Name: "tidings", Front: []string{"/", "/?view=all"}, Settings: []string{"/admin", "/admin/metrics"},
		Use: func(r *autobackup.Runner) { h.app.config.Backups = r },
		Get: func(isOwner bool, path string) string {
			id := int64(3)
			if isOwner {
				id = 1
			}
			return h.request(id, "GET", path, nil).Body.String()
		},
	})
}

func TestSnapshotOverItsLimitSaysSo(t *testing.T) {
	s := testStore(t)
	err := s.Snapshot(t.Context(), filepath.Join(t.TempDir(), "small"), 4096)
	var over *autobackup.LimitError
	if !errors.As(err, &over) || over.Limit != 4096 || over.Need <= 4096 || over.Archive {
		t.Fatal(err)
	}
}
