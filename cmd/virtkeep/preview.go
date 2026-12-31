package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/workdir"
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
		if err == nil {
			forecast.Reason = s.enrichForecast(forecast, machine, backup, off)
		}
	}

	return forecast, errors.Join(err, client.Close())
}

func (s *settings) enrichForecast(
	forecast job.Forecast, machine config.Machine, backup *job.Backup, off bool,
) string {
	reason := forecast.Reason

	if backup.RepositoryID != "" {
		reason += ", repository=" + backup.RepositoryID
	}

	if len(backup.Retire) != 0 {
		reason += ", retire if present after verification=" + strings.Join(backup.Retire, ",")
	}

	if off {
		reason += ", machine off (would start paused)"
	}

	if hooks := backup.Hooks.Summary(); hooks != "" {
		reason += ", hooks=" + hooks
	}

	if forecast.DiskBytes != 0 {
		reason += ", disks=" + config.Size(forecast.DiskBytes).String()
		if forecast.WholeBytes != 0 {
			reason += " whole=" + config.Size(forecast.WholeBytes).String()
		}
	}

	_, free, err := workdir.Inspect(s.Backup.Directory)
	if err == nil {
		reason += fmt.Sprintf(", workdir_free=%s reserve=%s", config.Size(free), s.Backup.ScratchReserve)
		if free < uint64(s.Backup.ScratchReserve) {
			reason += " (insufficient space)"
		}
	}

	return reason + fmt.Sprintf(", region=%s staging=%s", config.Size(backup.RegionSize),
		s.stagingDescription(machine, backup))
}

func (s *settings) previewRestore(
	ctx context.Context,
	point catalog.Point,
	destination, format string,
	disks []string,
	metaOnly, allowIncomplete bool,
	stdout io.Writer,
) error {
	report, err := assess(ctx, openUnlocked(s.Restic), point)
	if err == nil && allowIncomplete {
		err = s.salvage(point, report, disks)
	} else {
		err = errors.Join(err, report.Problem)
	}

	if err != nil {
		return fmt.Errorf("check snapshot %s: %w", point.Snapshot, err)
	}

	mode, formatLabel, estimate, err := estimateRestore(report.Manifest, disks, format, metaOnly)
	if err != nil {
		return fmt.Errorf("estimate restore %s: %w", point.Snapshot, err)
	}

	absDest, err := filepath.Abs(destination)
	if err != nil {
		return fmt.Errorf("resolve destination %s: %w", destination, err)
	}

	exists, err := destinationExists(absDest)
	if err != nil {
		return err
	}

	mountPoint, free, err := workdir.Inspect(filepath.Dir(absDest))
	if err != nil {
		return fmt.Errorf("inspect destination %s: %w", destination, err)
	}

	return writeRestorePreview(stdout, point, mode, formatLabel, estimate, destination, mountPoint, free, exists)
}

func estimateRestore(
	description manifest.Manifest, disks []string, format string, metaOnly bool,
) (string, string, recovery.EstimateResult, error) {
	switch {
	case metaOnly:
		return "metadata", "none", recovery.EstimateResult{}, nil
	case len(disks) != 0:
		chosen := cmp.Or(format, recovery.FormatRaw)
		estimate, err := recovery.Estimate(description, disks, chosen)

		return "disks", chosen, estimate, err
	default:
		chosen := cmp.Or(format, recovery.FormatQCOW2)
		estimate, err := recovery.Estimate(description, nil, chosen)

		return "machine", chosen, estimate, err
	}
}

func destinationExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}

	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	return false, fmt.Errorf("inspect destination %s: %w", path, err)
}

func writeRestorePreview(
	stdout io.Writer,
	point catalog.Point,
	mode, formatLabel string,
	estimate recovery.EstimateResult,
	destination, mountPoint string,
	free uint64,
	exists bool,
) error {
	diskText := "none"
	if len(estimate.Disks) != 0 {
		diskText = strings.Join(estimate.Disks, ", ")
	}

	destStatus := "new"
	if exists {
		destStatus = "exists"
	}

	fits := yesValue
	if free < estimate.PeakBytes {
		fits = "no"
	}

	return write(
		stdout,
		"snapshot: %s (%s)\nmode: %s (format=%s)\ndisks: %s\n"+
			"virtual_size: %s\ndata_size: %s\npeak_size: %s\n"+
			"destination: %s (status=%s, mount=%s, free=%s, fits=%s)\n",
		point.Snapshot, point.Machine, mode, formatLabel, diskText,
		config.Size(estimate.VirtualBytes), config.Size(estimate.DataBytes), config.Size(estimate.PeakBytes),
		destination, destStatus, mountPoint, config.Size(free), fits,
	)
}
