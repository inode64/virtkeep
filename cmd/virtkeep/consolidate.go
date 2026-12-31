package main

import (
	"cmp"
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
	"github.com/inode64/virtkeep/internal/retention"
)

var (
	errNoRetention = errors.New("the configuration does not say how many backups to keep")
	errNoBackups   = errors.New("the repository has no backups of these machines")
	errSameName    = errors.New("use the UUID instead of the name")
	errDuplicateVM = errors.New("configure each machine only once")
)

// consolidateCommand deletes the backups that the retention does not keep.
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
		err = values.pin(ctx)
		if err != nil {
			return err
		}
		defer values.release()

		excess, excessErr := values.excess(ctx, openUnlocked, slog.New(slog.DiscardHandler))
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

	excess, err := s.excess(ctx, openShared, logger)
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

	// The backups are already deleted, so their space is freed even if nobody can read the list.
	err = writePoints(stdout, excess)
	if !prune {
		return err
	}

	return errors.Join(err, pruneRepository(ctx, repository, logger))
}

// pruneCommand frees unused space in the repository after deferred deletions.
func pruneCommand(ctx context.Context, arguments []string, _, stderr io.Writer) error {
	values := newSettings(config.Prune, stderr)
	values.addSecondary()

	err := values.parseExactly(0, arguments)
	if err != nil {
		return err
	}

	return values.maintain(ctx, config.Prune, stderr, func(ctx context.Context, logger *slog.Logger) error {
		repository, unlockErr := values.unlock(ctx)
		if unlockErr != nil {
			return unlockErr
		}

		return pruneRepository(ctx, repository, logger)
	})
}

func pruneRepository(ctx context.Context, repository *restic.Repository, logger *slog.Logger) error {
	warnInUse(ctx, repository, logger)
	logger.InfoContext(ctx, "freeing the space")

	err := repository.Prune(ctx)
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

// warnInUse precedes a command that needs the whole repository for itself. Restic does not tell that it waits for the
// others to end.
func warnInUse(ctx context.Context, repository *restic.Repository, logger *slog.Logger) {
	// If this fails, the next command fails too and tells the reason.
	locks, err := repository.Locks(ctx)
	if err == nil && len(locks) != 0 {
		logger.WarnContext(ctx, "waiting for the repository, which other programs are using", "limit", lockLimit,
			"locks", len(locks))
	}
}

// excess returns the backups to delete. The function opens the repositories.
func (s *settings) excess(
	ctx context.Context, open func(config.Restic) *restic.Repository, logger *slog.Logger,
) ([]catalog.Point, error) {
	groups, _, err := s.selected(ctx, open(s.Restic))
	if err != nil {
		return nil, err
	}

	pending, err := s.pending(ctx, open, groups)
	if err != nil {
		return nil, err
	}

	var partial, excess []catalog.Point

	now := time.Now()

	for _, group := range groups {
		current := group.latest()

		policy, own := s.retentionOf(group.local)
		if own && policy.IsZero() {
			logger.InfoContext(ctx, "keeping every backup", "domain", group.name, "uuid", current.UUID)

			continue
		}

		if policy.IsZero() {
			return nil, fmt.Errorf("%w: %s", errNoRetention, group.name)
		}

		unwanted := policy.Excess(group.points, now)
		candidates := len(unwanted)

		unwanted = slices.DeleteFunc(unwanted, func(point catalog.Point) bool {
			return pending[point.Snapshot]
		})
		for _, point := range unwanted {
			if point.Partial {
				partial = append(partial, point)
			} else {
				excess = append(excess, point)
			}
		}

		logger.InfoContext(ctx, "applying the retention", "domain", group.name, "uuid", current.UUID,
			"kept", len(group.points)-len(unwanted), "deleted", len(unwanted), "pending", candidates-len(unwanted))
	}

	return append(partial, excess...), nil
}

// retentionOf returns the policy of a machine, and whether it is its own one instead of the general one.
func (s *settings) retentionOf(local string) (retention.Policy, bool) {
	if own := s.Machine(local).Retention; own != nil {
		return *own, true
	}

	return s.Retention, false
}

// pending protects the same points that replicate would copy. A secondary can have a shorter retention.
func (s *settings) pending(
	ctx context.Context, open func(config.Restic) *restic.Repository, groups []machineBackups,
) (map[string]bool, error) {
	pending := make(map[string]bool)
	if s.secondary != "" {
		return pending, nil
	}

	for _, name := range s.SecondaryNames() {
		if !s.Secondaries[name].ProtectsPending() {
			continue
		}

		values, _ := s.Secondary(name)

		copied, err := catalog.Points(ctx, open(values))
		if err != nil {
			return nil, fmt.Errorf("check pending backups for secondary %s: %w", name, err)
		}

		replica := catalog.IndexCopies(copied)
		for _, group := range groups {
			for _, point := range replica.Pending(group.points) {
				pending[point.Snapshot] = true
			}
		}
	}

	return pending, nil
}

// selected returns the backups of each machine in the arguments, of each configured/discovered machine of this host
// or, without any of them, of all the machines. It also returns the resolved local machine list.
func (s *settings) selected(
	ctx context.Context, repository catalog.Repository,
) ([]machineBackups, []config.Machine, error) {
	points, err := catalog.Points(ctx, repository)
	if err != nil {
		return nil, nil, fmt.Errorf("find the backups: %w", err)
	}

	host, err := hostName()
	if err != nil {
		return nil, nil, err
	}

	machines := s.Machines

	var identifiers map[string]string

	if s.Discover != nil && s.flags.NArg() == 0 {
		machines, identifiers, err = s.resolveMachines(ctx)
		if err == nil && len(machines) == 0 {
			// Never silently widen maintenance to every machine in the repository when discovery matched nothing.
			return nil, nil, errNoDiscovered
		}
	} else {
		identifiers, err = s.domainIDs(ctx, nil)
	}

	if err != nil {
		return nil, nil, err
	}

	expected, err := s.expected(machines, points, host, identifiers)
	if err != nil {
		return nil, nil, err
	}

	groups, err := selectMachines(catalog.Machines(points), expected, host, s.flags.Args())
	if err != nil {
		return nil, nil, err
	}

	if len(groups) == 0 && s.flags.NArg() == 0 && len(machines) != 0 {
		// If it did nothing without a complaint, a computer with another name would seem to work.
		return nil, nil, fmt.Errorf("%w made by this host: %q", errNoBackups, absentMachines(machines, nil))
	}

	return groups, machines, nil
}

// selectMachines uses local names for configured domains. Explicit arguments can also select other hosts.
func selectMachines(
	histories [][]catalog.Point, expected []catalog.Expected, host string, arguments []string,
) ([]machineBackups, error) {
	names, err := localNames(expected)
	if err != nil {
		return nil, err
	}

	matches := make(map[string][]string, len(arguments))
	for _, name := range arguments {
		matches[name] = nil
	}

	var groups []machineBackups

	for _, history := range histories {
		last := history[len(history)-1]

		var local string
		if last.Host == host {
			local = names[last.UUID]
		}

		group := machineBackups{name: cmp.Or(local, last.Machine), local: local, points: history}
		if len(arguments) != 0 {
			if !group.recordMatches(matches) {
				continue
			}
		} else if len(expected) != 0 && local == "" {
			continue
		}

		groups = append(groups, group)
	}

	err = requireNames(matches, arguments)
	if err != nil {
		return nil, err
	}

	return groups, nil
}

// localNames returns the name of each configured machine by its UUID.
func localNames(expected []catalog.Expected) (map[string]string, error) {
	names := make(map[string]string, len(expected))

	for _, machine := range expected {
		if machine.UUID == "" {
			continue
		}

		if other := names[machine.UUID]; other != "" {
			return nil, fmt.Errorf("%w: %s and %s both refer to %s", errDuplicateVM, other, machine.Name, machine.UUID)
		}

		names[machine.UUID] = machine.Name
	}

	return names, nil
}

// requireNames demands one machine for each name. Several hosts can use the same repository and have different
// machines with the same name.
func requireNames(matches map[string][]string, names []string) error {
	var absent []string

	for _, name := range names {
		found := matches[name]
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

// machineBackups has a local policy only if the host and UUID match the configuration.
type machineBackups struct {
	name   string
	local  string
	points []catalog.Point
}

func (m machineBackups) latest() catalog.Point { return m.points[len(m.points)-1] }

func (m machineBackups) recordMatches(matches map[string][]string) bool {
	last := m.latest()
	matched := false

	for _, name := range [...]string{m.name, last.Machine, last.UUID} {
		found, requested := matches[name]
		if !requested {
			continue
		}

		// The configured name, the recorded name and the UUID can coincide within one history.
		if len(found) == 0 || found[len(found)-1] != last.UUID {
			matches[name] = append(found, last.UUID)
		}

		matched = true
	}

	return matched
}

func writePoints(output io.Writer, points []catalog.Point) error {
	table := newTable(output, "SNAPSHOT", "TIME", "MACHINE", "HOST", "STATE")

	for _, point := range points {
		table.row(point.Snapshot, formatTime(point.Time), point.Machine, point.Host, stateName(point.Complete))
	}

	return table.flush()
}
