package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/job"
)

// preview stays outside the backup reporters: a simulation must not count as a successful scheduled run.
func (s *settings) preview(ctx context.Context, machines []config.Machine, stdout io.Writer) error {
	table := newTable(stdout, "MACHINE", "EXPECTED", "REASON")

	var failures []error

	for _, machine := range machines {
		forecast, err := s.previewMachine(ctx, machine)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", machine.Name, err))

			continue
		}

		table.row(machine.Name, readKind(forecast.Full), forecast.Reason)
	}

	return errors.Join(errors.Join(failures...), table.flush())
}

func (s *settings) previewMachine(ctx context.Context, machine config.Machine) (job.Forecast, error) {
	client, err := s.connect()
	if err != nil {
		return job.Forecast{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, s.Backup.Timeout)
	defer cancel()

	domain, off, err := s.inspectMachine(ctx, client, machine)

	var forecast job.Forecast

	if err == nil {
		backup := s.newBackup(client, "", machine, nil, slog.New(slog.DiscardHandler))
		forecast, err = backup.Preview(ctx, domain, s.compare)

		if backup.RepositoryID != "" {
			forecast.Reason += ", repository=" + backup.RepositoryID
		}

		if len(backup.Retire) != 0 {
			forecast.Reason += ", retire if present after verification=" + strings.Join(backup.Retire, ",")
		}

		if off {
			forecast.Reason += ", machine off (would start paused)"
		}

		if hooks := backup.Hooks.Summary(); hooks != "" {
			forecast.Reason += ", hooks=" + hooks
		}

		forecast.Reason += fmt.Sprintf(", region=%s staging=%s", config.Size(backup.RegionSize),
			s.stagingDescription(machine, backup))
	}

	return forecast, errors.Join(err, client.Close())
}
