package main

import (
	"cmp"
	"context"
	"errors"
	"io"
	"slices"

	"github.com/inode64/virtkeep/internal/catalog"
)

// expected associates the current configuration with the entire history of each local domain.
func (s *settings) expected(ctx context.Context, points []catalog.Point, host string) ([]catalog.Expected, error) {
	if len(s.Machines) == 0 {
		return nil, nil
	}

	identifiers, err := s.domainIDs(ctx)
	if err != nil {
		return nil, err
	}

	expected := make([]catalog.Expected, 0, len(s.Machines))

	for _, machine := range s.Machines {
		identifier := identifiers[machine.Name]
		if identifier == "" {
			identifier, err = catalog.Resolve(points, machine.Name, host)
			if err != nil {
				return nil, err
			}
		}

		expected = append(expected, catalog.Expected{
			Name: machine.Name, UUID: identifier, Host: host, MaxAge: cmp.Or(machine.MaxAge, s.Backup.MaxAge),
		})
	}

	return expected, nil
}

// domainIDs can recognize a rename before the next backup. Maintenance also works without a local daemon.
func (s *settings) domainIDs(ctx context.Context) (map[string]string, error) {
	identifiers := make(map[string]string, len(s.Machines))

	var closeErr error

	client, err := s.connect()
	if err == nil {
		for _, machine := range s.Machines {
			identifier, lookupErr := client.UUID(ctx, machine.Name)
			if lookupErr == nil {
				identifiers[machine.Name] = identifier
			}
		}

		closeErr = client.Close()
	}

	return identifiers, errors.Join(context.Cause(ctx), closeErr)
}

func (s *settings) warnUnlisted(ctx context.Context, output io.Writer) error {
	// Repository-only hosts have no local inventory to check.
	if len(s.Machines) == 0 {
		return nil
	}

	client, err := s.connect()
	if err != nil {
		// Status also works offline. Doctor reports connection errors separately.
		return write(output, "WARN cannot check for unlisted machines: %v\n", err)
	}

	names, err := client.Names(ctx)

	err = errors.Join(err, client.Close())
	if err != nil {
		return write(output, "WARN cannot check for unlisted machines: %v\n", err)
	}

	for _, name := range names {
		if !s.Configured(name) && !slices.Contains(s.ExcludeMachines, name) {
			err = errors.Join(err, write(output, "WARN local machine %q is missing from machines\n", name))
		}
	}

	return err
}
