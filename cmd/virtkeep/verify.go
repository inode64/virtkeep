package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/restic"
)

// verifyCommand looks for problems before somebody needs a backup. It only uses the repository, so any computer that
// has access to it can do it.
func verifyCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(config.Verify, stderr)
	values.addSecondary()
	subset := values.flags.String("read", "",
		"also read this `part` of the data of the repository, such as 5%, 10G or 1/7, which takes longer")
	restore := values.flags.Bool("restore", false,
		"also restore the last backup of each machine in a temporary directory, which needs room for its data")
	values.flags.StringVar(&values.Backup.Directory, "directory", values.Backup.Directory,
		"working `directory`, where the machines are restored")

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	return values.maintain(ctx, config.Verify, stderr, func(ctx context.Context, logger *slog.Logger) error {
		return values.verify(ctx, logger, *subset, *restore, stdout)
	})
}

func (s *settings) verify(
	ctx context.Context, logger *slog.Logger, subset string, restore bool, stdout io.Writer,
) error {
	repository := s.repository()
	repository.WaitForLock(lockLimit)

	err := repository.Unlock(ctx)
	if err != nil {
		return fmt.Errorf("remove the old locks: %w", err)
	}

	logger.InfoContext(ctx, "checking the repository", "read", subset)

	// The backups can be good although something else in the repository is not.
	failure := repository.Verify(ctx, subset)
	if failure != nil {
		failure = fmt.Errorf("check the repository: %w", failure)
	}

	groups, err := s.selected(ctx, repository)
	if err != nil {
		return errors.Join(failure, err)
	}

	if s.flags.NArg() == 0 {
		failure = errors.Join(failure, s.missing(groups))
	}

	table := newTable(stdout, "MACHINE", "SNAPSHOT", "TIME", "RESTORED", "DURATION")

	for _, group := range groups {
		machine := group[len(group)-1].Machine

		err = s.verifyMachine(ctx, repository, group, restore, table)
		if err != nil {
			failure = errors.Join(failure, fmt.Errorf("%s: %w", machine, err))
		}
	}

	return errors.Join(failure, table.flush())
}

// missing complains about the configured machines without backups, because otherwise nobody would check them.
func (s *settings) missing(groups [][]catalog.Point) error {
	var absent []string

	for _, machine := range s.Machines {
		if !slices.ContainsFunc(groups, func(group []catalog.Point) bool {
			return group[len(group)-1].Machine == machine.Name
		}) {
			absent = append(absent, machine.Name)
		}
	}

	if len(absent) == 0 {
		return nil
	}

	return fmt.Errorf("%w: %q", errNoBackups, absent)
}

// verifyMachine checks the last backup that could be restored.
func (s *settings) verifyMachine(
	ctx context.Context, repository *restic.Repository, points []catalog.Point, restore bool, table *table,
) error {
	point, err := catalog.Find(points, points[0].UUID, time.Time{})
	if err != nil {
		return fmt.Errorf("find its last backup: %w", err)
	}

	err = recovery.Inspect(ctx, repository, point.Snapshot)
	if err != nil {
		return fmt.Errorf("inspect the snapshot %s: %w", point.Snapshot, err)
	}

	size, duration := noValue, noValue

	if restore {
		started := time.Now()

		written, err := recovery.Trial(
			ctx, repository, point.Snapshot, s.Backup.Directory, uint64(s.Backup.ScratchReserve),
		)
		if err != nil {
			return fmt.Errorf("restore the snapshot %s: %w", point.Snapshot, err)
		}

		size, duration = config.Size(written).String(), time.Since(started).Round(time.Second).String()
	}

	table.row(point.Machine, point.Snapshot, formatTime(point.Time), size, duration)

	return nil
}
