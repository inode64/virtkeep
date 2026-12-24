package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/restic"
)

var errNoSecondaries = errors.New("the configuration has no secondary repositories")

// replicateCommand copies the backups that the secondary repositories do not have. It only uses the repositories, so
// any computer that has access to them can do it.
func replicateCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(config.Replicate, stderr)

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	return values.maintain(ctx, config.Replicate, stderr, func(ctx context.Context, logger *slog.Logger) error {
		return values.replicate(ctx, logger, stdout)
	})
}

func (s *settings) replicate(ctx context.Context, logger *slog.Logger, stdout io.Writer) error {
	if len(s.Secondaries) == 0 {
		return errNoSecondaries
	}

	source := s.repository()
	source.WaitForLock(lockLimit)

	groups, err := s.selected(ctx, source)
	if err != nil {
		return err
	}

	var failures []error

	table := newTable(stdout, "SECONDARY", "MACHINE", "SNAPSHOT", "TIME")

	// One that is not available does not stop the others.
	for _, name := range slices.Sorted(maps.Keys(s.Secondaries)) {
		err = s.replicateTo(ctx, name, source, groups, logger.With("secondary", name), table)
		if err != nil {
			failures = append(failures, fmt.Errorf("secondary %s: %w", name, err))
		}
	}

	return errors.Join(errors.Join(failures...), table.flush())
}

func (s *settings) replicateTo(
	ctx context.Context, name string, source *restic.Repository, groups [][]catalog.Point, logger *slog.Logger,
	table *table,
) error {
	values, _ := s.Secondary(name)
	secondary := openRepository(values)
	secondary.WaitForLock(lockLimit)

	copied, err := catalog.Points(ctx, secondary)
	if err != nil {
		return fmt.Errorf("find what it already has: %w", err)
	}

	var failures []error

	for _, group := range groups {
		for _, point := range catalog.Pending(group, copied) {
			logger.InfoContext(ctx, "copying a backup", "domain", point.Machine, "snapshot", point.Snapshot)

			err = secondary.Fetch(ctx, source, point.Snapshot)
			if err != nil {
				failures = append(failures, fmt.Errorf("copy the snapshot %s: %w", point.Snapshot, err))

				// The next ones of this machine have to wait: a newer one there would hide that this one is missing.
				break
			}

			table.row(name, point.Machine, point.Snapshot, formatTime(point.Time))
		}
	}

	return errors.Join(failures...)
}
