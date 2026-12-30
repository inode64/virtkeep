package job

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

type closingHypervisor struct {
	Hypervisor

	closed int
}

func (h *closingHypervisor) EndBackup(ctx context.Context, _ hypervisor.Domain, _ string) error {
	h.closed++

	return ctx.Err() //nolint:wrapcheck // It only proves that the context is still valid.
}

func scratchSpace(t *testing.T) *workspace {
	t.Helper()

	space := &workspace{path: t.TempDir(), lock: nil}

	err := os.Mkdir(space.scratch(), privateMode)
	if err != nil {
		t.Fatal(err)
	}

	return space
}

func TestGuard(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		cause   error
		reserve uint64
		closed  int
		cancel  bool
	}{
		"normal end": {cause: nil, reserve: 0, closed: 0, cancel: false},
		"cancelled":  {cause: context.Canceled, reserve: 0, closed: 1, cancel: true},
		"no space":   {cause: ErrSpace, reserve: 1 << 62, closed: 1, cancel: false},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			space := scratchSpace(t)

			synctest.Test(t, func(t *testing.T) {
				backup, _ := testBackup(nil, nil)
				machine := &closingHypervisor{Hypervisor: nil, closed: 0}
				backup.Hypervisor, backup.ScratchReserve = machine, test.reserve

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				guarded, release := backup.guard(ctx, testDomain(testDisk), space)

				if test.cancel {
					cancel()
				}

				synctest.Sleep(2 * scratchPoll)

				got := context.Cause(guarded)
				if !errors.Is(got, test.cause) {
					t.Errorf("cause = %v, want %v", got, test.cause)
				}

				release()

				if machine.closed != test.closed {
					t.Errorf("the job was closed %d times, want %d", machine.closed, test.closed)
				}
			})
		})
	}
}

type refreshedMachine struct {
	Hypervisor

	domain hypervisor.Domain
}

func (h refreshedMachine) Domain(context.Context, string, hypervisor.DiskSelection) (hypervisor.Domain, error) {
	return h.domain, nil
}

func (refreshedMachine) Reconnect(context.Context) error { return nil }

func (refreshedMachine) Idle(context.Context, hypervisor.Domain) (bool, error) {
	return false, errFake
}

func TestRefreshedOwner(t *testing.T) {
	t.Parallel()

	backup, _ := testBackup(nil, nil)
	domain := testDomain(testDisk)

	space, err := openWorkspace(t.TempDir(), domain.UUID.String())
	if err != nil {
		t.Fatal(err)
	}
	defer space.close(t.Context(), backup.Logger)

	var request Request

	for _, owner := range []*hypervisor.Owner{{UID: os.Geteuid(), GID: os.Getegid()}, nil} {
		current := domain
		current.Owner = owner
		backup.Hypervisor = refreshedMachine{Hypervisor: nil, domain: current}

		_, _, err = backup.attempt(t.Context(), request, domain, space, history{})
		if !errors.Is(err, errFake) {
			t.Fatalf("attempt: %v", err)
		}

		want := os.FileMode(privateMode)
		if owner != nil {
			want = groupMode
		}

		for _, path := range []string{space.path, space.scratch()} {
			info, statErr := os.Stat(path)
			if statErr != nil {
				t.Fatal(statErr)
			}

			if info.Mode().Perm() != want {
				t.Errorf("mode of %s = %o, want %o", path, info.Mode().Perm(), want)
			}
		}

		domain = current
	}
}
