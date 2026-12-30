package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/inode64/virtkeep/internal/browse"
	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/restic"
)

const (
	browseArguments = 2
	sessionLimit    = 8 * time.Hour
)

func browseCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	return openMount(ctx, browseName, arguments, stdout, stderr, nil)
}

func openMount(
	ctx context.Context,
	name string,
	arguments []string,
	stdout, stderr io.Writer,
	ready func(browse.Session) error,
) error {
	values := newSettings(name, stderr)
	values.addSecondary()
	selection := values.addSelection()
	raw := values.flags.Bool("raw", false, "show the disks as image files, and not the files inside them")
	limit := values.flags.Duration("limit", sessionLimit,
		"end after this `time`, because no backup can be deleted from the repository meanwhile")
	fileSystems := values.addList("mount", "show only this `file system` of the machine, such as /dev/sda1, or "+
		"/dev/sda1:/boot to choose its place; it can be repeated")

	err := values.parseExactly(browseArguments, arguments)
	if err != nil {
		return err
	}

	switch {
	case *raw && len(*fileSystems) != 0:
		return fmt.Errorf("%w: -mount and -raw cannot be used together", errUsage)
	case *limit <= 0:
		return fmt.Errorf("%w: the limit must be positive", errUsage)
	}

	before, err := selection.cutoff()
	if err != nil {
		return err
	}

	// The process in the background cannot report a usage error as such.
	_, err = values.needsID(selection)
	if err != nil {
		return err
	}

	if name == mountName && ready == nil {
		return startMount(ctx, arguments, stdout, stderr)
	}

	defer values.release()

	point, err := values.recoveryPoint(ctx, before, selection)
	if err != nil {
		return err
	}

	until := time.Now().Add(*limit)

	ctx, cancel := context.WithDeadline(ctx, until)
	defer cancel()

	return values.browse(ctx, point, selection.AllowIncomplete, stderr, browse.Request{
		Machine: point.Machine, Snapshot: point.Snapshot, Directory: values.flags.Arg(1),
		Raw: *raw, Until: until,
		FileSystems: *fileSystems, Diagnostics: stderr,
		Tag: restic.Tag(catalog.RunTag, point.Run), Ready: ready, Logger: nil, Disks: nil,
	})
}

func (s *settings) browse(
	ctx context.Context, point catalog.Point, allowIncomplete bool, stderr io.Writer, request browse.Request,
) error {
	logger := slog.New(slog.NewTextHandler(stderr, nil)).With("domain", point.Machine, "snapshot", point.Snapshot)

	directory, err := filepath.Abs(request.Directory)
	if err != nil {
		return fmt.Errorf("locate the destination: %w", err)
	}

	repository, description, err := s.prepareRecovery(ctx, logger, point, allowIncomplete, nil)
	if err != nil {
		return fmt.Errorf("browse the backup: %w", err)
	}

	logger.InfoContext(ctx, "opening the backup", "time", formatTime(point.Time))

	request.Directory, request.Disks, request.Logger = directory, description.Disks, logger
	if request.Ready == nil {
		request.Ready = func(session browse.Session) error {
			logger.InfoContext(ctx, "the files are ready; press Ctrl+C to finish", "directory", session.Directory)

			return nil
		}
	}

	err = browse.Show(ctx, repository, request)
	if errors.Is(err, browse.ErrNoTool) {
		return fmt.Errorf("%w; install it, or use -raw to open the disks with another program", err)
	}

	if err != nil {
		return fmt.Errorf("browse the backup: %w", err)
	}

	return nil
}
