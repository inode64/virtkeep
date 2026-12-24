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
	"github.com/inode64/virtkeep/internal/region"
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

const (
	whole  = "freeze begin thaw "
	undone = "freeze thaw begin "
)

// beginning is what happens to a machine when its backup begins.
type beginning struct {
	machine *freezingHypervisor
	policy  Freeze
	want    manifest.Consistency
	err     error
	calls   string
}

func TestBegin(t *testing.T) {
	t.Parallel()

	const (
		crash      = manifest.CrashConsistent
		filesystem = manifest.FilesystemConsistent
	)

	obeys, fails, nothing := reply{nil, 2}, reply{errFake, 0}, reply{nil, 0}

	testBeginnings(t, map[string]beginning{
		"never":  {freezing(obeys, nil), FreezeNever, crash, nil, onlyBegin},
		"frozen": {freezing(obeys, nil, obeys), FreezeRequire, filesystem, nil, whole},
		// A machine that is off has nothing to freeze, unless somebody resumes it.
		"off":           {started(true, true), FreezeRequire, manifest.PoweredOff, nil, onlyBegin},
		"resumed":       {started(true, false), FreezeRequire, crash, nil, onlyBegin},
		"failed backup": {freezing(obeys, errFake, obeys), FreezeTry, "", errFake, whole},
		"late thaw": {
			freezing(obeys, nil, fails, fails, obeys), FreezeTry, filesystem, nil, whole + strings.Repeat("thaw ", 2),
		},
		"thawed alone": {freezing(obeys, nil, nothing), FreezeTry, crash, nil, whole},
		"thawed alone, required": {
			freezing(obeys, nil, nothing), FreezeRequire, "", errThawedAlone, whole + "end delete ",
		},
	})
}

// TestBeginUnfrozen checks the guests that do not confirm the freeze. Nobody knows if they obeyed, so they have to be
// thawed before going on.
func TestBeginUnfrozen(t *testing.T) {
	t.Parallel()

	const crash = manifest.CrashConsistent

	obeys, fails, nothing := reply{nil, 2}, reply{errFake, 0}, reply{nil, 0}
	absent, refused := reply{hypervisor.ErrNoAgent, 0}, reply{hypervisor.ErrRefused, 0}

	testBeginnings(t, map[string]beginning{
		"no agent":           {freezing(absent, nil, absent), FreezeTry, crash, nil, undone},
		"no agent, required": {freezing(absent, nil, absent), FreezeRequire, "", hypervisor.ErrNoAgent, "freeze thaw "},
		"unknown orders":     {freezing(refused, nil, refused), FreezeTry, crash, nil, undone},
		"failed freeze":      {freezing(fails, nil, obeys), FreezeTry, crash, nil, undone},
		"no file systems":    {freezing(nothing, nil, obeys), FreezeRequire, "", errNothingFrozen, "freeze thaw "},
		// Libvirt stopped waiting, but the guest obeyed.
		"late freeze": {freezing(absent, nil, obeys), FreezeTry, crash, nil, undone},
		// It can be frozen while the two orders do not fail in the same way.
		"refused freeze, no agent": {
			freezing(refused, nil, absent, fails, obeys), FreezeTry, crash, nil,
			"freeze " + strings.Repeat("thaw ", 3) + onlyBegin,
		},
	})
}

func testBeginnings(t *testing.T, cases map[string]beginning) {
	t.Helper()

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

	return backup.begin(ctx, testDomain(testDisk), hypervisor.BackupRequest{
		Socket: "", ScratchDirectory: "", Checkpoint: newer, Incremental: "",
	}, policy)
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

// TestFrozenGuestIsReported checks that a full backup, which could end well, does not hide a guest that nobody thawed.
func TestFrozenGuestIsReported(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct {
		thaw   reply
		frozen bool
	}{
		"thawed":     {reply{nil, 1}, false},
		"dead agent": {reply{hypervisor.ErrNoAgent, 0}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				machine := freezing(reply{nil, 1}, hypervisor.ErrBrokenCheckpoint, test.thaw)

				_, err := begin(t.Context(), machine, FreezeTry)
				if errors.Is(err, errFrozen) != test.frozen || needsFull(err) == test.frozen {
					t.Errorf("error = %v, needs a full backup = %v", err, needsFull(err))
				}
			})
		})
	}
}

func TestFreezeInterval(t *testing.T) {
	t.Parallel()

	var (
		backup Backup
		base   parent
	)

	now := time.Unix(100, 0).UTC()
	backup.FreezeEvery = time.Hour
	base.manifest.Created = now
	base.manifest.Consistency = manifest.FilesystemConsistent

	if backup.freezePolicy(FreezeTry, &base, now) != FreezeNever ||
		backup.freezePolicy(FreezeRequire, &base, now) != FreezeRequire ||
		backup.freezePolicy(FreezeTry, nil, now) != FreezeTry {
		t.Fatal("wrong policy for a legacy parent, required freeze or full backup")
	}

	base.manifest.LastFrozen = now
	base.manifest.Consistency = manifest.CrashConsistent

	for _, test := range []struct {
		want    Freeze
		elapsed time.Duration
	}{{FreezeTry, -time.Minute}, {FreezeNever, time.Minute}, {FreezeTry, time.Hour}} {
		if got := backup.freezePolicy(FreezeTry, &base, now.Add(test.elapsed)); got != test.want {
			t.Errorf("after %v: got %s, want %s", test.elapsed, got, test.want)
		}
	}
}

func TestFrozenTimeSurvivesIntermediateBackups(t *testing.T) {
	t.Parallel()

	var (
		base    parent
		request storeRequest
	)

	frozen := time.Unix(100, 0).UTC()
	request.captured = frozen
	request.consistency = manifest.FilesystemConsistent

	for range 3 {
		var tree plan

		tree.disks = []manifest.Disk{manifest.NewDisk(testDisk, region.Layout{DiskSize: 10, RegionSize: 10}, nil)}

		err := tree.addMetadata(request, nil, frozen.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}

		data, err := tree.files[0].Content()
		if err != nil {
			t.Fatal(err)
		}

		base.manifest, err = manifest.Decode(data)
		if err != nil || !base.manifest.LastFrozen.Equal(frozen) || base.manifest.Consistency != request.consistency {
			t.Fatalf("stored %+v: %v", base.manifest, err)
		}

		request.base = &base
		request.consistency = manifest.CrashConsistent
		request.captured = request.captured.Add(time.Minute)
	}
}
