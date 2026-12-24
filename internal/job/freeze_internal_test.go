package job

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/manifest"
)

const onlyBegin = "begin "

// reply is what the guest answers to an order.
type reply struct {
	err   error
	count int
}

// freezingHypervisor notes the calls in order. The last reply to a thaw is repeated.
type freezingHypervisor struct {
	Hypervisor

	// idle are the answers for a machine that was started for the backup.
	idle   []bool
	begin  error
	freeze reply
	calls  string
	thaws  []reply
}

func freezing(freeze reply, begin error, thaws ...reply) *freezingHypervisor {
	return &freezingHypervisor{Hypervisor: nil, begin: begin, freeze: freeze, calls: "", thaws: thaws, idle: nil}
}

func started(idle ...bool) *freezingHypervisor {
	machine := freezing(reply{errFake, 0}, nil)
	machine.idle = idle

	return machine
}

func (h *freezingHypervisor) Idle(context.Context, hypervisor.Domain) (bool, error) {
	if len(h.idle) == 0 {
		return false, nil
	}

	next := h.idle[0]
	h.idle = h.idle[1:]

	return next, nil
}

func (h *freezingHypervisor) Freeze(context.Context, hypervisor.Domain) (int, error) {
	h.calls += "freeze "

	return h.freeze.count, h.freeze.err
}

func (h *freezingHypervisor) Thaw(ctx context.Context, _ hypervisor.Domain) (int, error) {
	h.calls += "thaw "

	if ctx.Err() != nil {
		return 0, ctx.Err() //nolint:wrapcheck // The fake returns the error as it is.
	}

	next := h.thaws[0]
	if len(h.thaws) > 1 {
		h.thaws = h.thaws[1:]
	}

	return next.count, next.err
}

func (h *freezingHypervisor) BeginBackup(
	context.Context, hypervisor.Domain, hypervisor.BackupRequest,
) error {
	h.calls += onlyBegin

	return h.begin
}

func (h *freezingHypervisor) EndBackup(context.Context, hypervisor.Domain, string) error {
	h.calls += "end "

	return nil
}

func (h *freezingHypervisor) DeleteCheckpoint(context.Context, hypervisor.Domain, string) error {
	h.calls += "delete "

	return nil
}

func TestBegin(t *testing.T) {
	t.Parallel()

	const (
		none       = manifest.Consistency("")
		crash      = manifest.CrashConsistent
		filesystem = manifest.FilesystemConsistent
		whole      = "freeze begin thaw "
	)

	obeys, fails, nothing := reply{nil, 2}, reply{errFake, 0}, reply{nil, 0}
	absent := reply{hypervisor.ErrNoAgent, 0}
	cases := map[string]struct {
		machine *freezingHypervisor
		policy  Freeze
		want    manifest.Consistency
		err     error
		calls   string
	}{
		"never":              {freezing(obeys, nil), FreezeNever, crash, nil, onlyBegin},
		"frozen":             {freezing(obeys, nil, obeys), FreezeRequire, filesystem, nil, whole},
		"no agent":           {freezing(absent, nil), FreezeTry, crash, nil, "freeze begin "},
		"no agent, required": {freezing(absent, nil), FreezeRequire, none, hypervisor.ErrNoAgent, "freeze "},
		// A machine that is off has nothing to freeze, unless somebody resumes it.
		"off":     {started(true, true), FreezeRequire, manifest.PoweredOff, nil, onlyBegin},
		"resumed": {started(true, false), FreezeRequire, crash, nil, onlyBegin},
		// Nobody knows if the guest obeyed, so it has to be thawed before going on.
		"failed freeze":   {freezing(fails, nil, obeys), FreezeTry, crash, nil, "freeze thaw begin "},
		"no file systems": {freezing(nothing, nil, obeys), FreezeRequire, none, errNothingFrozen, "freeze thaw "},
		"failed backup":   {freezing(obeys, errFake, obeys), FreezeTry, none, errFake, whole},
		"late thaw": {
			freezing(obeys, nil, fails, fails, obeys), FreezeTry, filesystem, nil, whole + strings.Repeat("thaw ", 2),
		},
		"thawed alone": {freezing(obeys, nil, nothing), FreezeTry, crash, nil, whole},
		"thawed alone, required": {
			freezing(obeys, nil, nothing), FreezeRequire, none, errThawedAlone, whole + "end delete ",
		},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				got, err := begin(t.Context(), test.machine, test.policy)
				if !errors.Is(err, test.err) || (err == nil) != (test.err == nil) || got != test.want {
					t.Errorf("consistency = %q, error = %v", got, err)
				}

				if test.machine.calls != test.calls {
					t.Errorf("calls = %q, want %q", test.machine.calls, test.calls)
				}
			})
		})
	}
}

func begin(ctx context.Context, machine Hypervisor, policy Freeze) (manifest.Consistency, error) {
	backup, _ := testBackup(nil, nil)
	backup.Hypervisor = machine

	return backup.begin(ctx, testDomain(testDisk), hypervisor.BackupRequest{}, policy)
}

// TestStoppedWhileFrozen checks that the guest does not stay frozen when the program has to end.
func TestStoppedWhileFrozen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		stop()

		machine := freezing(reply{errFake, 0}, nil, reply{errFake, 0})
		started := time.Now()

		_, err := begin(ctx, machine, FreezeTry)
		if !errors.Is(err, errFrozen) || strings.Contains(machine.calls, "begin") {
			t.Errorf("error = %v, calls = %q", err, machine.calls)
		}

		if waited := time.Since(started); waited < thawLimit || strings.Count(machine.calls, "thaw") < 10 {
			t.Errorf("gave up after %v and %q", waited, machine.calls)
		}
	})
}
