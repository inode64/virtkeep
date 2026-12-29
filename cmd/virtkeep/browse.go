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
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/restic"
)

const browseArguments = 2

var errMoment = errors.New("the date must be like 2026-01-31, 2026-01-31 18:30 or 2026-01-31 18:30:05")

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
	const session = 8 * time.Hour

	values := newSettings(name, stderr)
	values.addSecondary()
	moment := values.flags.String("at", "",
		"show the last backup made before this `date`, such as 2026-01-31 or \"2026-01-31 18:30\"")
	raw := values.flags.Bool("raw", false, "show the disks as image files, and not the files inside them")
	limit := values.flags.Duration("limit", session,
		"end after this `time`, because no backup can be deleted from the repository meanwhile")
	fileSystems := values.addList("mount", "show only this `file system` of the machine, such as /dev/sda1, or "+
		"/dev/sda1:/boot to choose its place; it can be repeated")

	err := values.parseExactly(browseArguments, arguments)
	if err != nil {
		return err
	}

	if *raw && len(*fileSystems) != 0 {
		return fmt.Errorf("%w: -mount and -raw cannot be used together", errUsage)
	}

	if *limit <= 0 {
		return fmt.Errorf("%w: the limit must be positive", errUsage)
	}

	before, err := parseMoment(*moment)
	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	if name == mountName && ready == nil {
		return startMount(ctx, arguments, stdout)
	}

	point, err := values.mountPoint(ctx, before)
	if err != nil {
		return fmt.Errorf("find the backup: %w", err)
	}

	until := time.Now().Add(*limit)

	ctx, cancel := context.WithDeadline(ctx, until)
	defer cancel()

	return values.browse(ctx, point, stderr, browse.Request{
		Machine: point.Machine, Snapshot: point.Snapshot, Directory: values.flags.Arg(1),
		Raw: *raw, Until: until,
		FileSystems: *fileSystems, Diagnostics: stderr,
		Tag: restic.Tag(catalog.RunTag, point.Run), Ready: ready, Logger: nil, Disks: nil,
	})
}

func (s *settings) mountPoint(ctx context.Context, before time.Time) (catalog.Point, error) {
	points, err := s.points(ctx)
	if err != nil {
		return catalog.Point{}, err
	}

	return catalog.Find(points, s.flags.Arg(0), before)
}

func (s *settings) browse(
	ctx context.Context, point catalog.Point, stderr io.Writer, request browse.Request,
) error {
	logger := slog.New(slog.NewTextHandler(stderr, nil)).With("domain", point.Machine, "snapshot", point.Snapshot)

	directory, err := filepath.Abs(request.Directory)
	if err != nil {
		return fmt.Errorf("locate the destination: %w", err)
	}

	repository, err := s.awaitRepository(ctx, logger)
	if err != nil {
		return err
	}

	description, err := manifest.Read(ctx, repository, point.Snapshot)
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

// parseMoment understands local times. A day means its end.
func parseMoment(text string) (time.Time, error) {
	if text == "" {
		return time.Time{}, nil
	}

	for _, layout := range []string{time.DateTime, "2006-01-02 15:04", time.RFC3339} {
		//nolint:gosmopolitan // The administrator thinks in local time.
		moment, err := time.ParseInLocation(layout, text, time.Local)
		if err == nil {
			return moment, nil
		}
	}

	//nolint:gosmopolitan // The administrator thinks in local time.
	day, err := time.ParseInLocation(time.DateOnly, text, time.Local)
	if err != nil {
		return time.Time{}, errMoment
	}

	return day.AddDate(0, 0, 1).Add(-time.Nanosecond), nil
}
