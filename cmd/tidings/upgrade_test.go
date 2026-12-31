package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"github.com/airencracken/tidings/internal/reader"
)

// olderInstance is an instance with an owner, as schema 35 left it.
func olderInstance(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	s, err := reader.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateOwner(t.Context(), "host", "quiet mornings and books"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("DROP TABLE followed_names; DROP TABLE story_splits; PRAGMA user_version=35"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func schemaVersion(t *testing.T, dir string) (n int) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "reader.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRow("PRAGMA user_version").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func upgradeBackups(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "backups", "tidings-before-*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func runCommand(t *testing.T, dir string, args ...string) error {
	t.Helper()
	t.Setenv("TIDINGS_DATA_DIR", dir)
	old := os.Args
	defer func() { os.Args = old }()
	os.Args = append([]string{"tidings"}, args...)
	return run()
}

// Whichever command opens the database first, the backup comes first.
func TestEveryCommandBacksUpAnOlderDatabase(t *testing.T) {
	password := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(password, []byte("quiet mornings and tea"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TIDINGS_BACKUP_INTERVAL", "0") // Daily backups being off does not turn this one off.
	t.Setenv("TIDINGS_BASE_URL", "")
	t.Setenv("TIDINGS_SECURE_COOKIES", "")
	t.Setenv("TIDINGS_ADDR", "0.0.0.0:8085") // Stops serve after the database opens.
	for name, c := range map[string]struct {
		args []string
		fail string
	}{
		"serve":            {[]string{"serve"}, "beyond loopback"},
		"set-password":     {[]string{"set-password", "--username", "host", "--password-file", password}, ""},
		"backup":           {[]string{"backup", "--destination", filepath.Join(t.TempDir(), "manual")}, ""},
		"upgrade-database": {[]string{"upgrade-database"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := olderInstance(t)
			if err := runCommand(t, dir, c.args...); c.fail == "" && err != nil || c.fail != "" && (err == nil || !strings.Contains(err.Error(), c.fail)) {
				t.Fatal(err)
			}
			found := upgradeBackups(t, dir)
			if len(found) != 1 || schemaVersion(t, dir) <= 35 {
				t.Fatal(found, schemaVersion(t, dir))
			}
			restored := filepath.Join(t.TempDir(), "restored")
			if err := runCommand(t, dir, "restore", "--archive", found[0], "--destination", restored); err != nil {
				t.Fatal(err)
			}
			if n := schemaVersion(t, restored); n != 35 {
				t.Fatalf("the restored database has schema %d", n)
			}
			if err := runCommand(t, dir, "rehearse-restore", "--archive", found[0], "--scratch-dir", t.TempDir()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUpgradeDatabaseCommand(t *testing.T) {
	dir := olderInstance(t)
	// Something that is not a private directory stands where backups go.
	if err := os.WriteFile(filepath.Join(dir, "backups"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"serve"}, {"upgrade-database"}} {
		err := runCommand(t, dir, args...)
		if err == nil || !strings.Contains(err.Error(), "the database was not changed") || !strings.Contains(err.Error(), `run "tidings upgrade-database --without-backup" once`) {
			t.Fatal(args, err)
		}
	}
	for _, args := range [][]string{{"upgrade-database", "now"}, {"upgrade-database", "--no-backup"}} {
		if err := runCommand(t, dir, args...); err == nil {
			t.Fatal("accepted", args)
		}
	}
	server := flock.New(filepath.Join(dir, ".server.lock"), flock.SetPermissions(0o600))
	if ok, err := server.TryLock(); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := runCommand(t, dir, "upgrade-database", "--without-backup"); err == nil || !strings.Contains(err.Error(), "stop the Tidings service") {
		t.Fatal(err)
	}
	if n := schemaVersion(t, dir); n != 35 {
		t.Fatalf("schema %d after refusing", n)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if err := runCommand(t, dir, "upgrade-database", "--without-backup"); err != nil {
		t.Fatal(err)
	}
	if n := schemaVersion(t, dir); n <= 35 {
		t.Fatalf("schema %d after upgrading", n)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if err := runCommand(t, missing, "upgrade-database"); err == nil {
		t.Fatal("upgraded an instance that does not exist")
	}
	if _, err := os.Stat(filepath.Join(missing, "reader.db")); !os.IsNotExist(err) {
		t.Fatal("created an instance", err)
	}
}

// Docker counts failed health checks only after the start period, so a long
// backup before an upgrade must fit in it.
func TestContainerWaitsForAnUpgradeBackup(t *testing.T) {
	period := regexp.MustCompile(`--start-period=(\S+)`)
	for _, name := range []string{"Dockerfile", "Dockerfile.release"} {
		text, err := os.ReadFile(filepath.Join("..", "..", name)) // #nosec G304 -- fixed names
		if err != nil {
			t.Fatal(err)
		}
		found := period.FindSubmatch(bytes.TrimSpace(text))
		if found == nil {
			t.Fatal(name, "has no start period")
		}
		if d, err := time.ParseDuration(string(found[1])); err != nil || d < 10*time.Minute {
			t.Errorf("%s waits only %s", name, found[1])
		}
	}
}
