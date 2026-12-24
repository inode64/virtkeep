package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"time"

	"github.com/inode64/virtkeep/internal/browse"
	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/recovery"
)

const browseArguments = 2

var errMoment = errors.New("the date must be like 2026-01-31, 2026-01-31 18:30 or 2026-01-31 18:30:05")

func browseCommand(ctx context.Context, arguments []string, _, stderr io.Writer) error {
	const session = 8 * time.Hour

	values := newSettings("browse", stderr)
	values.addSecondary()
	moment := values.flags.String("at", "",
		"show the last backup made before this `date`, such as 2026-01-31 or \"2026-01-31 18:30\"")
	raw := values.flags.Bool("raw", false, "show the disks as image files, and not the files inside them")
	limit := values.flags.Duration("limit", session,
		"end after this `time`, because no backup can be deleted from the repository meanwhile")

	var fileSystems []string

	values.flags.Func("mount", "show only this `file system` of the machine, such as /dev/sda1, or /dev/sda1:/boot "+
		"to choose its place; it can be repeated", func(value string) error {
		// The options are read twice, before and after the configuration file.
		if !slices.Contains(fileSystems, value) {
			fileSystems = append(fileSystems, value)
		}

		return nil
	})

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	err = values.needArguments(browseArguments)
	if err != nil {
		return err
	}

	before, err := parseMoment(*moment)
	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	points, err := values.points(ctx)
	if err != nil {
		return err
	}

	point, err := catalog.Find(points, values.flags.Arg(0), before)
	if err != nil {
		return fmt.Errorf("find the backup: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, *limit)
	defer cancel()

	return values.browse(ctx, point, stderr, browse.Request{
		FileSystems: fileSystems, Raw: *raw, Directory: values.flags.Arg(1), Diagnostics: stderr,
		Snapshot: point.Snapshot, Tag: catalog.RunTag + "=" + point.Run, Ready: nil, Logger: nil, Disks: nil,
	})
}

func (s *settings) browse(
	ctx context.Context, point catalog.Point, stderr io.Writer, request browse.Request,
) error {
	logger := slog.New(slog.NewTextHandler(stderr, nil)).With("domain", point.Machine, "snapshot", point.Snapshot)
	repository := s.repository()

	directory, err := filepath.Abs(request.Directory)
	if err != nil {
		return fmt.Errorf("locate the destination: %w", err)
	}

	description, err := recovery.Describe(ctx, repository, point.Snapshot)
	if err != nil {
		return fmt.Errorf("browse the backup: %w", err)
	}

	logger.InfoContext(ctx, "opening the backup", "time", formatTime(point.Time))

	request.Directory, request.Disks, request.Logger = directory, description.Disks, logger
	request.Ready = func() {
		logger.InfoContext(ctx, "the files are ready; press Ctrl+C to finish", "directory", directory)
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
