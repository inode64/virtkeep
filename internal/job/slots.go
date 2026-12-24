package job

import (
	"context"
	"fmt"
	"sync"
)

// Slots limits how many backups run at the same time. Full ones have their own limit, because they read whole disks and
// after a power failure every machine needs one.
type Slots struct {
	any  chan struct{}
	full chan struct{}
	// copying is the space that the staging files being written can still need. The other backups cannot use it.
	copying uint64
	mutex   sync.Mutex
}

// NewSlots returns the limits for all the backups, and for the full ones among them.
func NewSlots(total, full int) *Slots {
	return &Slots{
		any: make(chan struct{}, total), full: make(chan struct{}, full), copying: 0, mutex: sync.Mutex{},
	}
}

// enter waits for a turn.
func (s *Slots) enter(ctx context.Context) error { return take(ctx, s.any) }

func (s *Slots) leave() { <-s.any }

// tryFull is like enterFull, but it gives up when there is somebody else.
func (s *Slots) tryFull() bool {
	select {
	case s.full <- struct{}{}:
		return true
	default:
		return false
	}
}

// enterFull is called with a turn, which another machine uses while this one waits for the one of a full backup. When
// it fails, the caller still has a turn.
func (s *Slots) enterFull(ctx context.Context) error {
	s.leave()

	err := take(ctx, s.full)
	// It does not wait for the context: the others end with it, and the caller will leave this turn.
	s.any <- struct{}{}

	return err
}

func (s *Slots) leaveFull() { <-s.full }

func take(ctx context.Context, turns chan struct{}) error {
	select {
	case turns <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for the other backups: %w", context.Cause(ctx))
	}
}
