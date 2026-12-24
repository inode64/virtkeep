package job

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

const startingTime = 5 * settlePause

// occupiedHypervisor has the jobs of killed runs. Each one starts when the previous one ends, and takes some time.
type occupiedHypervisor struct {
	Hypervisor

	ready  time.Time
	socket string
	jobs   int
}

func (h *occupiedHypervisor) ActiveBackup(context.Context, hypervisor.Domain) (string, error) {
	if h.jobs == 0 || time.Now().Before(h.ready) {
		return "", nil
	}

	return h.socket, nil
}

func (h *occupiedHypervisor) Busy(context.Context, hypervisor.Domain) (bool, error) {
	return h.jobs != 0, nil
}

func (h *occupiedHypervisor) EndBackup(context.Context, hypervisor.Domain, string) error {
	h.jobs--
	h.ready = time.Now().Add(startingTime)

	return nil
}

func TestSettle(t *testing.T) {
	t.Parallel()

	space := &workspace{path: t.TempDir(), lock: nil}

	cases := map[string]struct {
		want   error
		socket string
		jobs   int
		wait   time.Duration
	}{
		"idle":    {want: nil, socket: "", jobs: 0, wait: 0},
		"two":     {want: nil, socket: space.socket(), jobs: 2, wait: 2*startingTime + settlePause},
		"foreign": {want: errForeignBackup, socket: "/other", jobs: 1, wait: startingTime},
		// A migration, for example.
		"other operation": {want: errOccupied, socket: "", jobs: 1, wait: settleLimit},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()

				var backup Backup

				backup.Logger = slog.New(slog.DiscardHandler)
				backup.Hypervisor = &occupiedHypervisor{
					Hypervisor: nil, ready: started.Add(startingTime), socket: test.socket, jobs: test.jobs,
				}

				err := backup.settle(t.Context(), testDomain(), space)
				if !errors.Is(err, test.want) {
					t.Errorf("error = %v, want %v", err, test.want)
				}

				if got := time.Since(started); got != test.wait {
					t.Errorf("it took %v, want %v", got, test.wait)
				}
			})
		})
	}
}
