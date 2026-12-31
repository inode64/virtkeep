package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/hypervisor"
)

var errNoDiscovered = errors.New("no local machine matches the discovery filters")

func (s *settings) backupMachines(ctx context.Context) ([]config.Machine, error) {
	switch {
	case s.flags.NArg() != 0:
		return s.BackupMachines(s.flags.Args()), nil
	case s.Discover != nil:
		machines, _, err := s.resolveMachines(ctx)
		if err != nil {
			return nil, err
		}

		if len(machines) == 0 {
			return nil, errNoDiscovered
		}

		return machines, nil
	case len(s.Machines) == 0:
		return nil, fmt.Errorf("%w: name a machine, or list them in the configuration file", errUsage)
	default:
		return s.Machines, nil
	}
}

func (s *settings) doctorMachines(ctx context.Context) []config.Machine {
	if s.Discover == nil {
		return s.Machines
	}

	discovered, _, err := s.resolveMachines(ctx)
	if err != nil {
		return s.Machines
	}

	return discovered
}

// resolveMachines returns configured machines plus any matching discovered domains when discovery is enabled.
func (s *settings) resolveMachines(ctx context.Context) ([]config.Machine, map[string]string, error) {
	if s.Discover == nil {
		return s.Machines, nil, nil
	}

	client, err := s.connect()
	if err != nil {
		return nil, nil, err
	}

	discovered, err := client.Discover(ctx)

	err = errors.Join(err, client.Close())
	if err != nil {
		return nil, nil, fmt.Errorf("discover local machines: %w", err)
	}

	identifiers := make(map[string]string, len(discovered))
	for _, domain := range discovered {
		identifiers[domain.Name] = domain.UUID.String()
	}

	return s.MergeDiscovered(discovered), identifiers, nil
}

// expected associates the current configuration with the entire history of each local domain.
func (s *settings) expected(
	machines []config.Machine, points []catalog.Point, host string, identifiers map[string]string,
) ([]catalog.Expected, error) {
	expected := make([]catalog.Expected, 0, len(machines))

	var missing []string

	for _, machine := range machines {
		identifier := identifiers[machine.Name]
		switch {
		case identifier != "":
		case len(machines) == 1:
			var err error

			identifier, err = catalog.Resolve(points, machine.Name, host)
			if err != nil {
				return nil, err
			}
		default:
			missing = append(missing, machine.Name)
		}

		expected = append(expected, catalog.Expected{
			Name: machine.Name, UUID: identifier, Host: host, MaxAge: cmp.Or(machine.MaxAge, s.Backup.MaxAge),
		})
	}

	if len(missing) > 0 {
		resolved, err := catalog.ResolveNames(points, missing, host)
		if err != nil {
			return nil, err
		}

		for index, machine := range expected {
			if machine.UUID == "" {
				expected[index].UUID = resolved[machine.Name]
			}
		}
	}

	return expected, nil
}

// The local UUID recognizes a rename before the next backup. Maintenance also works without a daemon.
func (s *settings) domainIDs(ctx context.Context, warnings io.Writer) (map[string]string, error) {
	if len(s.Machines) == 0 {
		return map[string]string{}, nil
	}

	client, err := s.connect()
	if err != nil {
		return nil, errors.Join(context.Cause(ctx), warnInventory(warnings, err))
	}

	var identifiers map[string]string

	if warnings != nil {
		identifiers, err = s.inventory(ctx, client, warnings)
	}

	if identifiers == nil {
		identifiers = make(map[string]string, len(s.Machines))
	}

	// Maintenance needs only the configured UUIDs. A restricted listing may also omit a known domain.
	for _, machine := range s.Machines {
		if identifiers[machine.Name] != "" {
			continue
		}

		identifier, lookupErr := client.UUID(ctx, machine.Name)
		if lookupErr == nil {
			identifiers[machine.Name] = identifier
		}
	}

	return identifiers, errors.Join(err, context.Cause(ctx), client.Close())
}

func warnInventory(output io.Writer, cause error) error {
	if output == nil {
		return nil
	}

	return write(output, "WARN cannot check for unlisted machines: %v\n", cause)
}

func (s *settings) inventory(
	ctx context.Context, client *hypervisor.Client, output io.Writer,
) (map[string]string, error) {
	ids, err := client.DomainIDs(ctx)
	if err != nil {
		return nil, warnInventory(output, err)
	}

	if s.Discover != nil {
		return ids, nil
	}

	for _, name := range slices.Sorted(maps.Keys(ids)) {
		if !s.Configured(name) && !slices.Contains(s.ExcludeMachines, name) {
			err = errors.Join(err, write(output, "WARN local machine %q is missing from machines\n", name))
		}
	}

	return ids, err
}
