package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"uuid"

	"github.com/inode64/virtkeep/internal/healthchecks"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/post"
)

// reporter writes a log and tells a check of Healthchecks how the work went.
type reporter struct {
	check   *healthchecks.Check
	base    *slog.Logger
	logger  *slog.Logger
	subject *slog.Logger
	run     uuid.UUID
}

func newReporter(address string, stderr io.Writer, subject slog.Attr) *reporter {
	check := healthchecks.New(address, post.Sender{Transport: nil})
	// The check goes first: the terminal can be closed, and the second one does not receive what the first one rejects.
	base := slog.New(slog.NewTextHandler(io.MultiWriter(check, stderr), nil))
	labeled := base.With(subject)
	run := uuid.New()

	return &reporter{
		check:   check,
		base:    base,
		logger:  labeled.With("run", run),
		subject: labeled,
		run:     run,
	}
}

func (r *reporter) start(ctx context.Context, run uuid.UUID) {
	if run != r.run {
		r.run = run
		r.logger = r.subject.With("run", run)
	}

	err := r.check.Start(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Healthchecks does not know that this has started", "error", err)
	}
}

// finish adds to the result the failure to report it, because the check will raise a false alarm.
func (r *reporter) finish(ctx context.Context, result error) error {
	// The report is needed most when the program is being stopped.
	ctx = context.WithoutCancel(ctx)

	var err error

	switch {
	case result == nil:
		err = r.check.Succeed(ctx)
	case errors.Is(result, job.ErrBusy):
		// The backup that is running will send its own report.
		r.logger.WarnContext(ctx, "the backup was skipped", "error", result)

		err = r.check.Skip(ctx)
	default:
		r.logger.ErrorContext(ctx, "it failed", "error", result)

		err = r.check.Fail(ctx)
	}

	if err != nil {
		r.logger.ErrorContext(ctx, "Healthchecks does not know the result", "error", err)
	}

	return errors.Join(result, err)
}

// maintain does a work that is not about a single machine, and tells the administrator if it fails.
func (s *settings) maintain(
	ctx context.Context, command string, stderr io.Writer, work func(context.Context, *slog.Logger) error,
) error {
	reports := newReporter(s.Healthchecks[command], stderr, slog.String("command", command))
	reports.start(ctx, reports.run)

	err := s.pin(ctx)
	if err == nil {
		err = work(ctx, reports.logger)

		s.release()
	}

	err = reports.finish(ctx, err)
	if err != nil {
		return errors.Join(err, s.warn(ctx, command+"_failed", command+" failed", err.Error()))
	}

	return nil
}
