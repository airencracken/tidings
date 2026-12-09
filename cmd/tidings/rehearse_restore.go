package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/airencracken/tidings/internal/reader"
)

func rehearseRestore(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("tidings rehearse-restore", flag.ContinueOnError)
	flags.SetOutput(out)
	archive := flags.String("archive", "", "Tidings backup directory")
	scratch := flags.String("scratch-dir", "", "parent for the disposable restore directory (defaults to the system temp directory)")
	limit := flags.Int64("max-bytes", 5<<30, "maximum compressed and expanded snapshot size")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *archive == "" || *limit < 1024 || *limit > 1<<50 || flags.NArg() != 0 {
		return errors.New("provide --archive and a snapshot limit between 1024 bytes and 1 PiB")
	}
	if err := reader.RehearseRestore(ctx, *archive, *scratch, *limit); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out, "Tidings restore, migrations and database checks passed.")
	return err
}
