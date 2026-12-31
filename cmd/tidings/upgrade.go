package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/airencracken/comfylib/autobackup"
	"github.com/gofrs/flock"

	"github.com/airencracken/tidings/internal/reader"
)

// openInstance opens the live instance. An older database is backed up before
// it is upgraded, whichever command is the first to open it.
func openInstance(ctx context.Context, dir string, withoutBackup bool) (*reader.Store, error) {
	return reader.OpenInstance(ctx, dir, autobackup.Upgrade{
		Version: version, Command: "tidings upgrade-database --without-backup",
		WithoutBackup: withoutBackup, Logger: slog.Default(),
	})
}

// upgradeDatabase does what starting the service does to an older database,
// then exits. It is the only way to skip the backup, so that never outlasts
// one upgrade.
func upgradeDatabase(ctx context.Context, dir string, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("tidings upgrade-database", flag.ContinueOnError)
	flags.SetOutput(out)
	withoutBackup := flags.Bool("without-backup", false, "upgrade even though no backup can be made")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("upgrade-database takes only --without-backup")
	}
	if _, err := os.Stat(filepath.Join(dir, "reader.db")); err != nil {
		return fmt.Errorf("open the existing database: %w", err)
	}
	lock := flock.New(filepath.Join(dir, ".server.lock"), flock.SetPermissions(0600))
	if locked, err := lock.TryLock(); err != nil || !locked {
		return errors.Join(errors.New("stop the Tidings service before upgrading its database"), err)
	}
	defer func() { _ = lock.Close() }()
	s, err := openInstance(ctx, dir, *withoutBackup)
	if err != nil {
		return err
	}
	if err := s.Close(); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "The database is ready for Tidings "+version+".")
	return err
}
