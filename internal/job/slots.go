package job

import (
	"context"
	"fmt"
)

// Slots limits how many backups run at the same time. Full ones have their own limit, because they read whole disks and
// after a power failure every machine needs one.
type Slots struct {
	any  chan struct{}
	full chan struct{}
}

// NewSlots returns the limits for all the backups, and for the full ones among them.
func NewSlots(total, full int) *Slots {
	return &Slots{any: make(chan struct{}, total), full: make(chan struct{}, full)}
}

// enter waits for a turn.
func (s *Slots) enter(ctx context.Context) error {
	if s == nil {
		return nil
	}

	return take(ctx, s.any)
}

func (s *Slots) leave() {
	if s != nil {
		<-s.any
	}
}

// enterFull is called with a turn, which another machine uses while this one waits for the one of a full backup. When
// it fails, the caller still has a turn.
func (s *Slots) enterFull(ctx context.Context) error {
	if s == nil {
		return nil
	}

	s.leave()

	err := take(ctx, s.full)
	// It does not wait for the context: the others end with it, and the caller will leave this turn.
	s.any <- struct{}{}

	return err
}

func (s *Slots) leaveFull() {
	if s != nil {
		<-s.full
	}
}

func take(ctx context.Context, turns chan struct{}) error {
	select {
	case turns <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for the other backups: %w", context.Cause(ctx))
	}
}
