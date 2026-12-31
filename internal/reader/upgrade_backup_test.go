package reader

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/airencracken/comfylib/autobackup"
)

func quietUpgrade() autobackup.Upgrade {
	return autobackup.Upgrade{Version: "9.9.9", Command: "tidings upgrade-database --without-backup", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// olderStore closes a store with one saved story and leaves it at schema 35.
func olderStore(t *testing.T) (dir string, current, older []string) {
	t.Helper()
	s := testStore(t)
	if err := s.SetState(t.Context(), 2, entryID(t, s, testSource(t, s, 2, "upgrade", false)), "saved", true); err != nil {
		t.Fatal(err)
	}
	current = schemaDump(t, s.DB)
	tasteExec(t, s, "DROP TABLE followed_names; DROP TABLE story_splits; PRAGMA user_version=35")
	older = schemaDump(t, s.DB)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return s.Directory, current, older
}

func openRaw(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "reader.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// The backup holds the database exactly as the older version left it, and
// restores with the ordinary command.
func TestUpgradeBackupRestoresTheOlderDatabase(t *testing.T) {
	t.Parallel()
	dir, current, older := olderStore(t)
	s, err := OpenInstance(t.Context(), dir, quietUpgrade())
	if err != nil {
		t.Fatal(err)
	}
	if got := schemaDump(t, s.DB); !slices.Equal(got, current) {
		t.Errorf("upgraded schema differs: %q", got)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	found, err := filepath.Glob(filepath.Join(dir, "backups", "tidings-before-9.9.9-from-schema-35-*"))
	if err != nil || len(found) != 1 {
		t.Fatal(found, err)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if err := RestoreInstance(t.Context(), found[0], restored, 1<<30); err != nil {
		t.Fatal(err)
	}
	db := openRaw(t, restored)
	var version, saved int
	if err := db.QueryRow("SELECT (SELECT user_version FROM pragma_user_version),(SELECT count(*) FROM states WHERE saved=1)").Scan(&version, &saved); err != nil || version != 35 || saved != 1 {
		t.Fatal(version, saved, err)
	}
	if got := schemaDump(t, db); !slices.Equal(got, older) {
		t.Errorf("restored schema differs: %q", got)
	}
}

func TestFailedUpgradeBackupLeavesTheDatabaseAlone(t *testing.T) {
	t.Parallel()
	dir, _, older := olderStore(t)
	if err := os.WriteFile(filepath.Join(dir, "backups"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenInstance(t.Context(), dir, quietUpgrade()); !errors.As(err, new(*autobackup.UpgradeError)) {
		t.Fatal(s, err)
	}
	if got := schemaDump(t, openRaw(t, dir)); !slices.Equal(got, older) {
		t.Errorf("the database changed: %q", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := OpenInstance(ctx, dir, quietUpgrade()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestInstancesWithNothingToLoseMakeNoUpgradeBackup(t *testing.T) {
	t.Parallel()
	current := testStore(t)
	if err := current.Close(); err != nil {
		t.Fatal(err)
	}
	neverSetUp := filepath.Join(t.TempDir(), "data")
	s, err := OpenStore(neverSetUp)
	if err != nil {
		t.Fatal(err)
	}
	tasteExec(t, s, "DROP TABLE followed_names; DROP TABLE story_splits; PRAGMA user_version=35")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"new": filepath.Join(t.TempDir(), "data"), "current": current.Directory, "never set up": neverSetUp} {
		s, err := OpenInstance(t.Context(), dir, quietUpgrade())
		if err != nil {
			t.Fatal(name, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if found, err := filepath.Glob(filepath.Join(dir, "backups", "tidings-before-*")); err != nil || len(found) != 0 {
			t.Error(name, found, err)
		}
	}
}

func TestTwoProcessesUpgradeOneDatabaseOnce(t *testing.T) {
	t.Parallel()
	dir, _, _ := olderStore(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			s, err := OpenInstance(t.Context(), dir, quietUpgrade())
			if err != nil {
				t.Error(err)
				return
			}
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if found, err := filepath.Glob(filepath.Join(dir, "backups", "tidings-before-*")); err != nil || len(found) != 1 {
		t.Fatal(found, err)
	}
}

func TestAdminPageShowsTheLastUpgradeBackup(t *testing.T) {
	t.Parallel()
	dir, _, _ := olderStore(t)
	s, err := OpenInstance(t.Context(), dir, quietUpgrade())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	h := webHarness(t)
	page := func() string { return h.request(1, "GET", "/admin", nil).Body.String() }
	use := func(dir string) {
		c, err := autobackup.Load("tidings", dir, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		if h.app.config.Backups, err = autobackup.New(c, h.store.Snapshot, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}
	}
	use(t.TempDir())
	if strings.Contains(page(), "Last backup before an upgrade") {
		t.Fatal("shows a backup that was never made")
	}
	use(dir)
	if text := page(); !strings.Contains(text, "Last backup before an upgrade") || !strings.Contains(text, "before Tidings 9.9.9 (") || strings.Contains(text, dir) {
		t.Fatal("the page does not show the backup, or shows where it is")
	}
}
