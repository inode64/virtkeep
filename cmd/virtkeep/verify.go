package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/restic"
)

type verification struct {
	snapshot       string
	parallel       int
	all            bool
	allSecondaries bool
	restore        bool
}

type verifyRow struct {
	machine  string
	snapshot string
	when     string
	size     string
	duration string
}

// verifyCommand looks for problems before somebody needs a backup.
func verifyCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(config.Verify, stderr)
	values.addSecondary()
	subset := values.addText("read",
		"also read this `part` of the data of the repository, such as 5%, 10G or 1/7, which takes longer")

	selection := verification{snapshot: "", parallel: 1, all: false, allSecondaries: false, restore: false}

	values.flags.BoolVar(&selection.restore, "restore", false,
		"also restore each selected backup in a temporary directory, one at a time")
	values.flags.BoolVar(&selection.all, "all", false, "inspect every complete backup of the selected machines")
	values.flags.BoolVar(&selection.allSecondaries, "all-secondaries", false,
		"verify every configured secondary repository")
	values.flags.IntVar(&selection.parallel, "parallel", 1,
		"verify this `number` of secondary repositories at the same time")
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

	err = validateVerifyOptions(values.secondary, values.flags.NArg(), selection)
	if err != nil {
		return err
	}

	if selection.allSecondaries {
		// Secondary repositories cannot use rotation, and -all-secondaries never accesses the primary.
		values.Restic.Rotation = nil
	}

	return values.maintain(
		ctx,
		config.Verify,
		newLockedWriter(stderr),
		func(ctx context.Context, logger *slog.Logger) error {
			if selection.allSecondaries {
				return values.verifySecondaries(ctx, logger, *subset, selection, stdout)
			}

			return values.verify(ctx, logger, *subset, selection, stdout)
		},
	)
}

func validateVerifyOptions(secondary string, machineCount int, selection verification) error {
	switch {
	case selection.parallel < 1:
		return fmt.Errorf("%w: parallel must be at least 1", errUsage)
	case selection.snapshot != "" && (selection.all || machineCount != 0):
		return fmt.Errorf("%w: -snapshot cannot be combined with -all or machine names", errUsage)
	case selection.allSecondaries && secondary != "":
		return fmt.Errorf("%w: -all-secondaries cannot be combined with -secondary", errUsage)
	case selection.allSecondaries && selection.snapshot != "":
		return fmt.Errorf("%w: -all-secondaries cannot be combined with -snapshot", errUsage)
	default:
		return nil
	}
}

func (s *settings) verify(
	ctx context.Context, logger *slog.Logger, subset string, selection verification, stdout io.Writer,
) error {
	rows, failure := s.verifyRepository(ctx, logger, subset, selection, s.Backup.Directory)

	table := newTable(stdout, "MACHINE", "SNAPSHOT", "TIME", "RESTORED", "DURATION")
	for _, row := range rows {
		table.row(row.machine, row.snapshot, row.when, row.size, row.duration)
	}

	return errors.Join(failure, table.flush())
}

func (s *settings) verifySecondaries(
	ctx context.Context, logger *slog.Logger, subset string, selection verification, stdout io.Writer,
) error {
	names := s.SecondaryNames()
	if len(names) == 0 {
		return errNoSecondaries
	}

	failures := make([]error, len(names))
	results := make([][]verifyRow, len(names))

	runParallel(len(names), selection.parallel, func(index int) {
		name := names[index]

		target, err := s.querySettings(repositoryInput{Secondary: &name})
		if err != nil {
			failures[index] = fmt.Errorf("secondary %s: %w", name, err)

			return
		}

		// Isolate concurrent trial restores per secondary under a path derived safely from the name.
		trialDirectory := secondaryTrialDirectory(s.Backup.Directory, name)

		rows, verifyErr := target.verifyRepository(
			ctx,
			logger.With("secondary", name),
			subset,
			selection,
			trialDirectory,
		)
		results[index] = rows

		if verifyErr != nil {
			failures[index] = fmt.Errorf("secondary %s: %w", name, verifyErr)
		}
	})

	table := newTable(stdout, "SECONDARY", "MACHINE", "SNAPSHOT", "TIME", "RESTORED", "DURATION")

	for index, rows := range results {
		for _, row := range rows {
			table.row(names[index], row.machine, row.snapshot, row.when, row.size, row.duration)
		}
	}

	return errors.Join(errors.Join(failures...), table.flush())
}

func (s *settings) verifyRepository(
	ctx context.Context, logger *slog.Logger, subset string, selection verification, trialBase string,
) ([]verifyRow, error) {
	repository, err := s.unlock(ctx)
	if err != nil {
		return nil, err
	}

	warnInUse(ctx, repository, logger)
	logger.InfoContext(ctx, "checking the repository", "read", subset)

	// The backups can be good although something else in the repository is not.
	failure := repository.Verify(ctx, subset)
	if failure != nil {
		failure = fmt.Errorf("check the repository: %w", failure)
	}

	groups, machines, err := s.verificationGroups(ctx, repository, selection.snapshot)
	if err != nil {
		return nil, errors.Join(failure, err)
	}

	if selection.snapshot == "" && s.flags.NArg() == 0 && len(machines) != 0 {
		if absent := absentMachines(machines, groups); len(absent) != 0 {
			failure = errors.Join(failure, fmt.Errorf("%w: %q", errNoBackups, absent))
		}
	}

	var rows []verifyRow

	for _, group := range groups {
		err = verifyMachine(ctx, group.points, selection.all, func(point catalog.Point) error {
			row, pointErr := s.verifyPoint(ctx, repository, point, selection.restore, trialBase)
			if pointErr != nil {
				return pointErr
			}

			rows = append(rows, row)

			return nil
		})
		if err != nil {
			failure = errors.Join(failure, fmt.Errorf("%s: %w", group.name, err))
		}
	}

	return rows, failure
}

func secondaryTrialDirectory(base, name string) string {
	sum := sha256.Sum256([]byte(name))

	return filepath.Join(base, "trial-secondaries", hex.EncodeToString(sum[:8]))
}

func (s *settings) verificationGroups(
	ctx context.Context, repository catalog.Repository, snapshot string,
) ([]machineBackups, []config.Machine, error) {
	if snapshot == "" {
		return s.selected(ctx, repository)
	}

	points, err := catalog.Points(ctx, repository)
	if err != nil {
		return nil, nil, err
	}

	point, err := catalog.FindSnapshot(points, snapshot)
	if err != nil {
		return nil, nil, err
	}

	return []machineBackups{{name: point.Machine, local: "", points: []catalog.Point{point}}}, nil, nil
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
	ctx context.Context, repository *restic.Repository, point catalog.Point, restore bool, trialBase string,
) (verifyRow, error) {
	// A backup that restore and browse would refuse is not good.
	report, err := assess(ctx, repository, point)

	err = errors.Join(err, report.Problem)
	if err != nil {
		return verifyRow{}, fmt.Errorf("inspect the snapshot %s: %w", point.Snapshot, err)
	}

	size, duration := noValue, noValue

	if restore {
		started := time.Now()

		written, err := recovery.Trial(
			ctx, repository, point.Snapshot, trialBase, uint64(s.Backup.ScratchReserve),
		)
		if err != nil {
			return verifyRow{}, fmt.Errorf("restore the snapshot %s: %w", point.Snapshot, err)
		}

		size, duration = config.Size(written).String(), time.Since(started).Round(time.Second).String()
	}

	return verifyRow{
		machine:  point.Machine,
		snapshot: point.Snapshot,
		when:     formatTime(point.Time),
		size:     size,
		duration: duration,
	}, nil
}
