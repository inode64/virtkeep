package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/notify"
	"github.com/inode64/virtkeep/internal/post"
)

// All the attempts of every channel fit in it.
const warnLimit = 2 * time.Minute

const (
	eventFailed = "backup_failed"
	eventLate   = "backup_late"
	eventTest   = "test"
)

// failure is a machine without a new backup, and the reason.
type failure struct {
	err     error
	machine string
}

// warnFailures tells the administrator which backups failed. The ones that were skipped are not a failure: if the
// other backup takes too long, the machine becomes late.
func (s *settings) warnFailures(ctx context.Context, failures []failure) error {
	var lines []string

	for _, failed := range failures {
		if !errors.Is(failed.err, job.ErrBusy) {
			lines = append(lines, failed.machine+": "+failed.err.Error())
		}
	}

	if len(lines) == 0 {
		return nil
	}

	return s.warn(ctx, eventFailed, fmt.Sprintf("%d failed backups", len(lines)), strings.Join(lines, "\n\n"))
}

// warnLate tells the administrator which machines do not have a recent backup, or that nobody knows.
func (s *settings) warnLate(ctx context.Context, statuses []catalog.Status, failure error) error {
	if failure != nil {
		return s.warn(ctx, eventLate, "the age of the backups is unknown", failure.Error())
	}

	var lines []string

	for _, status := range statuses {
		switch status.State {
		case catalog.StateRecent:
		case catalog.StateNever:
			lines = append(lines, status.Machine+": it has no backup")
		case catalog.StateLate:
			lines = append(lines, fmt.Sprintf("%s: the last backup is from %s, %s ago",
				status.Machine, formatTime(status.Last), time.Duration(status.AgeSeconds)*time.Second))
		}
	}

	if len(lines) == 0 {
		return nil
	}

	return s.warn(ctx, eventLate, fmt.Sprintf("%d machines without a recent backup", len(lines)),
		strings.Join(lines, "\n"))
}

func (s *settings) warn(ctx context.Context, event, subject, text string) error {
	if len(s.Notifiers) == 0 {
		return nil
	}

	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("get the host name: %w", err)
	}

	// A warning matters most when the program is being stopped.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), warnLimit)
	defer cancel()

	err = notify.Send(ctx, s.Notifiers, post.Sender{Transport: nil}, notify.Message{
		Event: event, Host: host, Subject: "virtkeep on " + host + ": " + subject, Text: text,
	})
	if err != nil {
		return fmt.Errorf("warn the administrator: %w", err)
	}

	return nil
}
