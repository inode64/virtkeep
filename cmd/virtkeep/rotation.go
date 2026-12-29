package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/inode64/virtkeep/internal/config"
)

// MCP requests share the configuration but can encounter different drives.
func (s *settings) pin(ctx context.Context) error {
	if s.Restic.Rotation == nil {
		return nil
	}

	rotation := *s.Restic.Rotation
	s.Restic.Rotation = &rotation

	ctx, cancel := context.WithTimeout(ctx, repositoryLimit)
	defer cancel()

	medium, err := s.repository().Pin(ctx, rotation.Mount, rotation.IDs)
	if err != nil {
		return fmt.Errorf("check the rotating repository: %w", err)
	}

	rotation.Medium = medium

	return nil
}

func (s *settings) release() {
	if s.Restic.Rotation == nil {
		return
	}

	err := s.Restic.Rotation.Medium.Close()
	if err != nil {
		slog.Warn("could not release the mounted repository", "error", err)
	}
}

func (s *settings) repositoryID() string {
	if s.Restic.Rotation == nil {
		return ""
	}

	return s.Restic.Rotation.Medium.ID
}

func (s *settings) reportMissingMedium(
	ctx context.Context,
	machines []config.Machine,
	stderr io.Writer,
	cause error,
) error {
	failures := make([]error, len(machines))
	for index, machine := range machines {
		report := newReporter(machine.Healthchecks, stderr, slog.String("domain", machine.Name))
		failures[index] = report.finish(ctx, cause)
	}

	return errors.Join(cause, s.summarize(ctx, machines, failures))
}
