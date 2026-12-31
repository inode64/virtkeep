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

type verification struct {
	snapshot string
	all      bool
	restore  bool
}

// verifyCommand looks for problems before somebody needs a backup.
func verifyCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(config.Verify, stderr)
	values.addSecondary()
	subset := values.addText("read",
		"also read this `part` of the data of the repository, such as 5%, 10G or 1/7, which takes longer")

	var selection verification

	values.flags.BoolVar(&selection.restore, "restore", false,
		"also restore each selected backup in a temporary directory, one at a time")
	values.flags.BoolVar(&selection.all, "all", false, "inspect every complete backup of the selected machines")
	values.flags.Func(
		"snapshot",
		"inspect just this snapshot (at least eight characters of its ID)",
		func(identifier string) error {
			if len(identifier) < catalog.MinIdentifier {
				return fmt.Errorf(
					"%w: specify at least %d characters of the snapshot ID",
					errUsage,
					catalog.MinIdentifier,
				)
			}

			selection.snapshot = identifier

			return nil
		},
	)
	values.flags.StringVar(&values.Backup.Directory, "directory", values.Backup.Directory,
		"working `directory`, where the machines are restored")

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	if selection.snapshot != "" && (selection.all || values.flags.NArg() != 0) {
		return fmt.Errorf("%w: -snapshot cannot be combined with -all or machine names", errUsage)
	}

	return values.maintain(ctx, config.Verify, stderr, func(ctx context.Context, logger *slog.Logger) error {
		return values.verify(ctx, logger, *subset, selection, stdout)
	})
}

func (s *settings) verify(
	ctx context.Context, logger *slog.Logger, subset string, selection verification, stdout io.Writer,
) error {
	repository, err := s.unlock(ctx)
	if err != nil {
		return err
	}

	warnInUse(ctx, repository, logger)
	logger.InfoContext(ctx, "checking the repository", "read", subset)

	// The backups can be good although something else in the repository is not.
	failure := repository.Verify(ctx, subset)
	if failure != nil {
		failure = fmt.Errorf("check the repository: %w", failure)
	}

	groups, err := s.verificationGroups(ctx, repository, selection.snapshot)
	if err != nil {
		return errors.Join(failure, err)
	}

	if selection.snapshot == "" && s.flags.NArg() == 0 && len(s.Machines) != 0 {
		if absent := absentMachines(s.Machines, groups); len(absent) != 0 {
			failure = errors.Join(failure, fmt.Errorf("%w: %q", errNoBackups, absent))
		}
	}

	table := newTable(stdout, "MACHINE", "SNAPSHOT", "TIME", "RESTORED", "DURATION")

	for _, group := range groups {
		err = verifyMachine(ctx, group.points, selection.all, func(point catalog.Point) error {
			return s.verifyPoint(ctx, repository, point, selection.restore, table)
		})
		if err != nil {
			failure = errors.Join(failure, fmt.Errorf("%s: %w", group.name, err))
		}
	}

	return errors.Join(failure, table.flush())
}

func (s *settings) verificationGroups(
	ctx context.Context, repository catalog.Repository, snapshot string,
) ([]machineBackups, error) {
	if snapshot == "" {
		return s.selected(ctx, repository)
	}

	points, err := catalog.Points(ctx, repository)
	if err != nil {
		return nil, err
	}

	point, err := catalog.FindSnapshot(points, snapshot)
	if err != nil {
		return nil, err
	}

	return []machineBackups{{name: point.Machine, local: "", points: []catalog.Point{point}}}, nil
}

// absentMachines returns the machines that have no backups in groups.
func absentMachines(machines []config.Machine, groups []machineBackups) []string {
	present := make(map[string]bool, len(groups))
	for _, group := range groups {
		present[group.name] = true
	}

	var absent []string

	for _, machine := range machines {
		if !present[machine.Name] {
			absent = append(absent, machine.Name)
		}
	}

	return absent
}

// verifyMachine keeps checking older backups even when a more recent one is damaged.
func verifyMachine(ctx context.Context, points []catalog.Point, all bool, verify func(catalog.Point) error) error {
	var (
		failures []error
		checked  bool
	)

	for _, point := range slices.Backward(points) {
		if !point.Complete {
			continue
		}

		checked = true

		err := verify(point)
		if err != nil {
			failures = append(failures, err)
		}

		// After an interruption that no backup has noticed yet, the next one fails: it must not look inspected.
		if !all || err != nil && ctx.Err() != nil {
			break
		}
	}

	if !checked {
		return fmt.Errorf("%w: no complete snapshot", errNoBackups)
	}

	return errors.Join(failures...)
}

func (s *settings) verifyPoint(
	ctx context.Context, repository *restic.Repository, point catalog.Point, restore bool, table *table,
) error {
	// A backup that restore and browse would refuse is not good.
	report, err := assess(ctx, repository, point)

	err = errors.Join(err, report.Problem)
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
