package reader

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// Creating and migrating a schema is about a third of the reader tests'
// time under the race detector. openMigratedStore migrates one template per
// test binary with OpenStore, keeps its bytes, and writes a copy into each
// caller's data directory before opening it with OpenStore again. That
// second OpenStore finds the schema current, so the caller gets what
// OpenStore returns when an empty, current instance restarts, including the
// catalog categories seeded when the template was new. Tests of migrations
// themselves keep calling OpenStore on an empty or older database.
var migratedTemplate struct {
	once  sync.Once
	bytes []byte
	err   error
}

// openMigratedStore writes a migrated copy of an empty instance into dir,
// which must not hold a database yet, and opens it with OpenStore.
func openMigratedStore(dir string) (*Store, error) {
	migratedTemplate.once.Do(func() { migratedTemplate.bytes, migratedTemplate.err = buildMigratedTemplate() })
	if migratedTemplate.err != nil {
		return nil, migratedTemplate.err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, "reader.db"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = file.Write(migratedTemplate.bytes)
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	return OpenStore(dir)
}

// buildMigratedTemplate migrates an instance in a scratch directory and
// returns its database bytes, with the write-ahead log folded in, then
// removes the directory.
func buildMigratedTemplate() (_ []byte, err error) {
	dir, err := os.MkdirTemp("", "tidings-migrated-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	data := filepath.Join(dir, "data")
	s, err := OpenStore(data)
	if err != nil {
		return nil, err
	}
	// OpenStore records when analytics began; forget it so each copy's own
	// OpenStore records its own time, as for a new instance.
	_, err = s.DB.Exec("DELETE FROM comfy_analytics_meta")
	if err == nil {
		_, err = s.DB.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	}
	if err = errors.Join(err, s.Close()); err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(data, "reader.db"))
}
