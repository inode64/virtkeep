package main

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/recovery"
)

// Only the recovery report crosses the worker or MCP boundary, never diagnostics from external tools.
type recoveryOutput struct {
	io.Writer

	report recoveryReport
}

type recoveryReport struct {
	Skipped  []catalog.Point `json:"skipped"`
	Warnings []string        `json:"warnings"`
	Selected catalog.Point   `json:"selected"`
}

func (report recoveryReport) send(output io.Writer) error {
	if sink, ok := output.(*recoveryOutput); ok {
		sink.report = report

		return nil
	}

	for _, warning := range report.Warnings {
		err := write(output, "WARNING: %s\n", warning)
		if err != nil {
			return err
		}
	}

	return nil
}

// tellAssistant adds a warning that the command has logged, because an assistant does not see the log.
func (s *settings) tellAssistant(warning string) {
	if sink, ok := s.flags.Output().(*recoveryOutput); ok {
		sink.report.Warnings = append(sink.report.Warnings, warning)
	}
}

func selectionReport(
	points []catalog.Point,
	selected catalog.Point,
	reference string,
	before time.Time,
) recoveryReport {
	report := recoveryReport{Selected: selected, Skipped: nil, Warnings: nil}

	report.Skipped = selected.Skipped(points, reference, before)
	for _, point := range report.Skipped {
		report.Warnings = append(report.Warnings, fmt.Sprintf(
			"skipped %q snapshot %q (%s, %s); using %s (%s)",
			point.Machine,
			point.Snapshot,
			formatTime(point.Time),
			point.Result,
			selected.Snapshot,
			formatTime(selected.Time),
		))
	}

	return report
}

var errDiskDamage = errors.New("cannot salvage the requested disk")

func (s *settings) salvage(point catalog.Point, assessment recovery.Assessment, disks []string) error {
	warning := fmt.Sprintf("salvage of %s (catalog: %s); unavailable or invalid regions return I/O errors",
		point.Snapshot, point.Result)
	if assessment.Problem != nil {
		warning += ": " + assessment.Problem.Error()

		if point.Complete {
			point.Complete, point.Result = false, catalog.ResultFailed
		}
	}

	report := recoveryReport{Selected: point, Skipped: nil, Warnings: []string{warning}}

	err := report.send(s.flags.Output())
	if err != nil {
		return err
	}

	for _, name := range disks {
		if !assessment.Disks[name].Recoverable {
			return fmt.Errorf("%w: disk %q is missing or damaged; inspect with -allow-incomplete", errDiskDamage, name)
		}
	}

	return nil
}
