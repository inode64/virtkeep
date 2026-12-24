package job

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// occupy waits for its turns, uses them for an hour and returns when it ended.
func occupy(ctx context.Context, slots *Slots, full bool) (time.Time, error) {
	err := slots.enter(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer slots.leave()

	if full {
		err = slots.enterFull(ctx)
		if err != nil {
			return time.Time{}, err
		}
		defer slots.leaveFull()
	}

	time.Sleep(time.Hour)

	return time.Now(), nil
}

// TestSlots runs three full backups and then three incremental ones.
func TestSlots(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const fullOnes = 3

		slots := NewSlots(2, 1)
		started := time.Now()
		hours := make([]int, 2*fullOnes)

		var wait sync.WaitGroup

		for index := range hours {
			wait.Go(func() {
				time.Sleep(time.Duration(index) * time.Second)

				ended, err := occupy(t.Context(), slots, index < fullOnes)
				if err != nil {
					t.Error(err)
				}

				hours[index] = int(ended.Sub(started).Hours())
			})
		}

		wait.Wait()

		// The second full one waits for the first one, and meanwhile the others use both turns.
		if !slices.Equal(hours, []int{1, 3, 4, 1, 2, 2}) {
			t.Errorf("the backups ended after %v hours", hours)
		}
	})
}

func TestSlotsEndWithTheContext(t *testing.T) {
	t.Parallel()

	slots := NewSlots(1, 1)

	err := errors.Join(slots.enter(t.Context()), slots.enterFull(t.Context()))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errFake)

	err = slots.enter(ctx)
	if !errors.Is(err, errFake) {
		t.Errorf("error = %v, want the cause", err)
	}

	slots.leave()

	err = slots.enter(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	err = slots.enterFull(ctx)
	if !errors.Is(err, errFake) {
		t.Errorf("error = %v, want the cause", err)
	}

	// The turn is still its own.
	slots.leave()
	slots.leaveFull()

	if len(slots.any) != 0 || len(slots.full) != 0 {
		t.Errorf("%d and %d turns were not returned", len(slots.any), len(slots.full))
	}
}

func TestNoSlots(t *testing.T) {
	t.Parallel()

	var slots *Slots

	err := errors.Join(slots.enter(t.Context()), slots.enterFull(t.Context()))
	if err != nil {
		t.Error(err)
	}

	slots.leaveFull()
	slots.leave()
}
