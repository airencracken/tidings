package reader

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// RehearseRestore tests the native restore and upgrade path in a new, private
// directory, then closes and removes the restored database.
func RehearseRestore(ctx context.Context, archive, scratch string, limit int64) (err error) {
	dir, err := os.MkdirTemp(scratch, "tidings-rehearsal-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err := RestoreInstance(ctx, archive, dir, limit); err != nil {
		return fmt.Errorf("restore snapshot: %w", err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		return fmt.Errorf("migrate restored snapshot: %w", err)
	}
	if err := s.Close(); err != nil {
		return err
	}
	if err := verifyDatabase(ctx, filepath.Join(dir, "reader.db")); err != nil {
		return fmt.Errorf("read migrated snapshot: %w", err)
	}
	return nil
}
