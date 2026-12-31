package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/restic"
)

var errNoSecondaries = errors.New("the configuration has no secondary repositories")

type replicateRow struct {
	secondary string
	machine   string
	snapshot  string
	when      string
}

// replicateCommand copies the backups that the secondary repositories do not have.
func replicateCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(config.Replicate, stderr)
	selected := values.addList("secondary", "copy only to this secondary `repository`; repeat for several")
	parallel := values.flags.Int("parallel", 1,
		"replicate to this `number` of secondary repositories at the same time")

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	if *parallel < 1 {
		return fmt.Errorf("%w: parallel must be at least 1", errUsage)
	}

	for _, name := range *selected {
		if _, found := values.Secondary(name); !found {
			return fmt.Errorf("%w: the configuration has no secondary repository called %q", errUsage, name)
		}
	}

	return values.maintain(
		ctx,
		config.Replicate,
		newLockedWriter(stderr),
		func(ctx context.Context, logger *slog.Logger) error {
			return values.replicate(ctx, logger, *selected, *parallel, stdout)
		},
	)
}

func (s *settings) replicate(
	ctx context.Context, logger *slog.Logger, selected []string, parallel int, stdout io.Writer,
) error {
	targets := s.SecondaryNames()
	if len(selected) != 0 {
		targets = selected
	}

	if len(targets) == 0 {
		return errNoSecondaries
	}

	source := openShared(s.Restic)

	groups, _, err := s.selected(ctx, source)
	if err != nil {
		return err
	}

	failures := make([]error, len(targets))
	results := make([][]replicateRow, len(targets))

	// One that is not available does not stop the others.
	runParallel(len(targets), parallel, func(index int) {
		name := targets[index]

		rows, replicateErr := s.replicateTo(ctx, name, source, groups, logger.With("secondary", name))
		results[index] = rows

		if replicateErr != nil {
			failures[index] = fmt.Errorf("secondary %s: %w", name, replicateErr)
		}
	})

	table := newTable(stdout, "SECONDARY", "MACHINE", "SNAPSHOT", "TIME")

	for _, rows := range results {
		for _, row := range rows {
			table.row(row.secondary, row.machine, row.snapshot, row.when)
		}
	}

	return errors.Join(errors.Join(failures...), table.flush())
}

func (s *settings) replicateTo(
	ctx context.Context, name string, source *restic.Repository, groups []machineBackups, logger *slog.Logger,
) ([]replicateRow, error) {
	values, _ := s.Secondary(name)
	secondary := openShared(values)

	copied, err := catalog.Points(ctx, secondary)
	if err != nil {
		return nil, fmt.Errorf("find what it already has: %w", err)
	}

	var (
		failures []error
		rows     []replicateRow
	)

	replica := catalog.IndexCopies(copied)
	for _, group := range groups {
		for _, point := range replica.Pending(group.points) {
			logger.InfoContext(ctx, "copying a backup", "domain", point.Machine, "snapshot", point.Snapshot)

			err = secondary.Fetch(ctx, source, point.Snapshot)
			if err != nil {
				failures = append(failures, fmt.Errorf("copy the snapshot %s: %w", point.Snapshot, err))

				// The next ones of this machine have to wait: a newer one there would hide that this one is missing.
				break
			}

			rows = append(rows, replicateRow{
				secondary: name, machine: point.Machine, snapshot: point.Snapshot, when: formatTime(point.Time),
			})
		}
	}

	return rows, errors.Join(failures...)
}

func runParallel(count, limit int, work func(index int)) {
	if count == 0 {
		return
	}

	slots := make(chan struct{}, max(1, min(limit, count)))

	var wait sync.WaitGroup

	for index := range count {
		slots <- struct{}{}

		wait.Go(func() {
			defer func() { <-slots }()

			work(index)
		})
	}

	wait.Wait()
}
