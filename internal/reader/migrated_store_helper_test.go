package reader

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"
)

func migratedTestOpen(t *testing.T, open func(string) (*Store, error), dir string) *sql.DB {
	t.Helper()
	s, err := open(dir)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s.DB
}

func migratedTestColumn(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer func() { _ = rows.Close() }() // read-only; rows.Err reports failures
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// A copy is the instance OpenStore makes from nothing: the same schema and
// version, the same rows in every table, seeded categories included, and
// the pragmas OpenStore sets.
func TestMigratedCopyMatchesAFreshlyMigratedInstance(t *testing.T) {
	dir := t.TempDir()
	started := time.Now().Unix()
	fresh := migratedTestOpen(t, OpenStore, filepath.Join(dir, "fresh"))
	copied := migratedTestOpen(t, openMigratedStore, filepath.Join(dir, "copy"))

	for _, query := range []string{
		`SELECT type || ' ' || name || ' ' || tbl_name || ' ' || coalesce(sql, '') FROM sqlite_schema ORDER BY type, name`,
		`PRAGMA user_version`, `PRAGMA journal_mode`, `PRAGMA foreign_keys`, `PRAGMA busy_timeout`,
	} {
		want, got := migratedTestColumn(t, fresh, query), migratedTestColumn(t, copied, query)
		if len(want) == 0 || !reflect.DeepEqual(got, want) {
			t.Errorf("%s differs:\n got %q\nwant %q", query, got, want)
		}
	}
	if got := migratedTestColumn(t, copied, `PRAGMA user_version`); len(got) != 1 || got[0] != strconv.Itoa(currentSchema) {
		t.Errorf("copy is at schema %q, want %d", got, currentSchema)
	}
	seeded := false
	for _, table := range migratedTestColumn(t, fresh, `SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`) {
		if table == "comfy_analytics_meta" {
			continue // started holds the time each was made
		}
		count := `SELECT count(*) FROM "` + table + `"`
		want, got := migratedTestColumn(t, fresh, count), migratedTestColumn(t, copied, count)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s holds %v rows in the copy, %v when fresh", table, got, want)
		}
		seeded = seeded || len(want) == 1 && want[0] != "0"
	}
	if !seeded {
		t.Error("a fresh instance seeds rows, but no table holds any")
	}
	began := migratedTestColumn(t, copied, `SELECT started FROM comfy_analytics_meta`)
	if len(began) != 1 {
		t.Fatalf("analytics meta rows = %q", began)
	}
	if at, err := strconv.ParseInt(began[0], 10, 64); err != nil || at < started {
		t.Fatalf("analytics started at %q, before the test began at %d", began[0], started)
	}
}

// Copies share nothing: a write to one is invisible in another.
func TestMigratedCopiesAreIndependent(t *testing.T) {
	dir := t.TempDir()
	first := migratedTestOpen(t, openMigratedStore, filepath.Join(dir, "first"))
	second := migratedTestOpen(t, openMigratedStore, filepath.Join(dir, "second"))
	if _, err := first.Exec(`CREATE TABLE only_here (x)`); err != nil {
		t.Fatal(err)
	}
	if got := migratedTestColumn(t, second, `SELECT name FROM sqlite_schema WHERE name = 'only_here'`); len(got) != 0 {
		t.Fatalf("a table made in one copy appears in another: %q", got)
	}
}

// openMigratedStore never overwrites a database that is already there, and
// reports a directory it cannot use.
func TestMigratedOpenRefusesExistingAndUnusableDirectories(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing")
	if err := os.Mkdir(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(existing, "reader.db")
	if err := os.WriteFile(database, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"existing database": existing,
		"a file":            file,
		"under a file":      filepath.Join(file, "data"),
	} {
		t.Run(name, func(t *testing.T) {
			if s, err := openMigratedStore(path); err == nil {
				_ = s.Close()
				t.Fatal("openMigratedStore succeeded")
			}
		})
	}
	if data, err := os.ReadFile(database); err != nil || string(data) != "keep me" {
		t.Fatalf("existing database changed to %q, %v", data, err)
	}
	if _, err := openMigratedStore(existing); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("existing database error = %v, want fs.ErrExist", err)
	}
}

// Concurrent callers share one template safely; the race detector checks it.
func TestMigratedConcurrentOpens(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Go(func() {
			s, err := openMigratedStore(filepath.Join(dir, strconv.Itoa(i)))
			if err == nil {
				err = errors.Join(s.DB.Ping(), s.Close())
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}
