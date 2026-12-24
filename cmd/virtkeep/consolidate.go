package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/restic"
)

var (
	errNoRetention = errors.New("the configuration does not say how many backups to keep")
	errNoBackups   = errors.New("the repository has no backups of these machines")
	errSameName    = errors.New("use the UUID instead of the name")
)

// consolidateCommand deletes the backups that the retention does not keep. It only uses the repository, so any computer
// that has access to it can do it.
func consolidateCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(config.Consolidate, stderr)
	values.addSecondary()
	simulate := values.flags.Bool("dry-run", false, "show what would be deleted, without deleting it")
	prune := values.flags.Bool("prune", true, "free the space of the deleted backups, which locks the repository")

	err := values.parse(arguments)
	if err != nil {
		return err
	}

	if *simulate {
		excess, excessErr := values.excess(ctx, values.repository(), slog.New(slog.DiscardHandler))
		if excessErr != nil {
			return excessErr
		}

		return writePoints(stdout, excess)
	}

	return values.maintain(ctx, config.Consolidate, stderr, func(ctx context.Context, logger *slog.Logger) error {
		return values.consolidate(ctx, logger, *prune, stdout)
	})
}

func (s *settings) consolidate(ctx context.Context, logger *slog.Logger, prune bool, stdout io.Writer) error {
	repository, err := s.unlock(ctx)
	if err != nil {
		return err
	}

	excess, err := s.excess(ctx, repository, logger)
	if err != nil {
		return err
	}

	identifiers := make([]string, 0, len(excess))
	for _, point := range excess {
		identifiers = append(identifiers, point.Snapshot)
	}

	err = repository.Forget(ctx, identifiers...)
	if err != nil {
		return fmt.Errorf("delete the backups: %w", err)
	}

	err = writePoints(stdout, excess)
	if err != nil || !prune {
		return err
	}

	logger.InfoContext(ctx, "freeing the space")

	err = repository.Prune(ctx)
	if err != nil {
		return fmt.Errorf("free the space: %w", err)
	}

	return nil
}

// unlock returns the repository without the locks of the programs that no longer exist.
func (s *settings) unlock(ctx context.Context) (*restic.Repository, error) {
	repository := openShared(s.Restic)

	err := repository.Unlock(ctx)
	if err != nil {
		return nil, fmt.Errorf("remove the old locks: %w", err)
	}

	return repository, nil
}

// excess returns the backups to delete.
func (s *settings) excess(
	ctx context.Context, repository catalog.Repository, logger *slog.Logger,
) ([]catalog.Point, error) {
	groups, err := s.selected(ctx, repository)
	if err != nil {
		return nil, err
	}

	pending, err := s.pending(ctx, groups)
	if err != nil {
		return nil, err
	}

	var excess []catalog.Point

	for _, group := range groups {
		current := newest(group)

		policy := s.Retention
		if own := s.Machine(current.Machine).Retention; own != nil {
			policy = *own

			if policy.IsZero() {
				logger.InfoContext(ctx, "keeping every backup", "domain", current.Machine, "uuid", current.UUID)

				continue
			}
		}

		if policy.IsZero() {
			return nil, fmt.Errorf("%w: %s", errNoRetention, current.Machine)
		}

		//nolint:gosmopolitan // The days of the retention are the ones of the administrator.
		unwanted := policy.Excess(group, time.Local)
		candidates := len(unwanted)
		unwanted = slices.DeleteFunc(unwanted, func(point catalog.Point) bool {
			return pending[point.Snapshot]
		})
		excess = append(excess, unwanted...)

		logger.InfoContext(ctx, "applying the retention", "domain", current.Machine, "uuid", current.UUID,
			"kept", len(group)-len(unwanted), "deleted", len(unwanted), "pending", candidates-len(unwanted))
	}

	return excess, nil
}

// pending protects the same points that replicate would copy. A secondary can have a shorter retention.
func (s *settings) pending(ctx context.Context, groups [][]catalog.Point) (map[string]bool, error) {
	pending := make(map[string]bool)
	if s.secondary != "" {
		return pending, nil
	}

	for _, name := range s.SecondaryNames() {
		values, _ := s.Secondary(name)

		copied, err := catalog.Points(ctx, openShared(values))
		if err != nil {
			return nil, fmt.Errorf("check pending backups for secondary %s: %w", name, err)
		}

		for _, group := range groups {
			for _, point := range catalog.Pending(group, copied) {
				pending[point.Snapshot] = true
			}
		}
	}

	return pending, nil
}

// selected returns the backups of each machine in the arguments, of each configured machine of this host or, without
// any of them, of all the machines.
func (s *settings) selected(ctx context.Context, repository catalog.Repository) ([][]catalog.Point, error) {
	points, err := catalog.Points(ctx, repository)
	if err != nil {
		return nil, fmt.Errorf("find the backups: %w", err)
	}

	host, err := hostName()
	if err != nil {
		return nil, err
	}

	groups := slices.DeleteFunc(catalog.Machines(points), func(group []catalog.Point) bool {
		return !s.includes(newest(group), host)
	})

	if len(groups) == 0 && s.flags.NArg() == 0 && len(s.Machines) != 0 {
		// If it did nothing without a complaint, a computer with another name would seem to work.
		return nil, fmt.Errorf("%w made by this host: %q", errNoBackups, s.absent(nil))
	}

	err = requireNames(groups, s.flags.Args())
	if err != nil {
		return nil, err
	}

	return groups, nil
}

// requireNames demands one machine for each name. Several hosts can use the same repository and have different
// machines with the same name.
func requireNames(groups [][]catalog.Point, names []string) error {
	var absent []string

	for _, name := range names {
		var found []string

		for _, group := range groups {
			if newest(group).Matches(name) {
				found = append(found, newest(group).UUID)
			}
		}

		switch len(found) {
		case 0:
			absent = append(absent, name)
		case 1:
		default:
			return fmt.Errorf("%w: %s are called %s", errSameName, strings.Join(found, " and "), name)
		}
	}

	if len(absent) != 0 {
		return fmt.Errorf("%w: %q", errNoBackups, absent)
	}

	return nil
}

// newest returns the last backup of a machine, which has its current name.
func newest(group []catalog.Point) catalog.Point { return group[len(group)-1] }

func (s *settings) includes(last catalog.Point, host string) bool {
	switch {
	case s.flags.NArg() != 0:
		return slices.ContainsFunc(s.flags.Args(), last.Matches)
	case len(s.Machines) != 0:
		// Another host can use the same repository with another retention.
		return s.Configured(last.Machine) && last.Host == host
	default:
		return true
	}
}

func writePoints(output io.Writer, points []catalog.Point) error {
	table := newTable(output, "SNAPSHOT", "TIME", "MACHINE", "HOST", "STATE")

	for _, point := range points {
		table.row(point.Snapshot, formatTime(point.Time), point.Machine, point.Host, stateName(point.Complete))
	}

	return table.flush()
}
