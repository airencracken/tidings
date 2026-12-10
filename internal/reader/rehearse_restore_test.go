package reader

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/airencracken/comfylib/autobackup"
)

func TestRestoreRehearsalCleansUpAndLeavesBackupAlone(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := t.Context()
	feed := testSource(t, s, 2, "rehearsal", false)
	if err := s.SetState(ctx, 2, entryID(t, s, feed), "saved", true); err != nil {
		t.Fatal(err)
	}
	// Preserve a fixture from before the new layout preference migration.
	if _, err := s.DB.Exec("DROP TABLE reader_layouts; DROP TABLE source_keeps; PRAGMA user_version=15"); err != nil {
		t.Fatal(err)
	}
	config, err := autobackup.Load("tidings", t.TempDir(), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	backup, err := s.ManualBackup(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(backup, "manifest.json")
	original, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	if err := RehearseRestore(ctx, backup, scratch, 10<<20); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(meta); err != nil || !bytes.Equal(original, after) {
		t.Fatal("original backup changed", err)
	}
	if err := os.WriteFile(meta, bytes.Replace(original, []byte(`"sha256":"`), []byte(`"sha256":"bad`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RehearseRestore(ctx, backup, scratch, 10<<20); err == nil {
		t.Fatal("corrupted archive accepted")
	}
	if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 {
		t.Fatal("temporary restore was not cleaned up", files, err)
	}
}
