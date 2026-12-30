package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/inode64/virtkeep/internal/browse"
)

func mountsCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet(mountsName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	asJSON := flags.Bool("json", false, "print JSON")

	err := flags.Parse(arguments)
	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	if flags.NArg() != 0 {
		return fmt.Errorf("%w: mounts needs no arguments", errUsage)
	}

	sessions, err := browse.Sessions(ctx)
	if err != nil && !errors.Is(err, browse.ErrNoAnswer) {
		return err
	}

	if *asJSON {
		return errors.Join(err, writeJSON(stdout, sessions))
	}

	table := newTable(stdout, "DIRECTORY", "MACHINE", "SNAPSHOT", "MODE", "UNTIL")

	for _, session := range sessions {
		mode := "files"
		if session.Raw {
			mode = "raw"
		}

		table.row(session.Directory, session.Machine, session.Snapshot, mode, formatTime(session.Until))
	}

	return errors.Join(err, table.flush())
}

func unmountCommand(ctx context.Context, arguments []string, _, stderr io.Writer) error {
	flags := flag.NewFlagSet(unmountName, flag.ContinueOnError)
	flags.SetOutput(stderr)

	err := flags.Parse(arguments)
	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	if flags.NArg() != 1 || flags.Arg(0) == "" {
		return fmt.Errorf("%w: unmount needs a directory", errUsage)
	}

	return browse.Unmount(ctx, flags.Arg(0))
}
