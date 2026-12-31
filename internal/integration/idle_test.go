//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/manifest"
)

const shutOff = "shut off"

// off returns a machine that was backed up and turned off later, with changes that are not in the backup.
func off(t *testing.T) (*lab, *job.Backup, job.Request) {
	t.Helper()

	machine, backup := prepared(t)

	// A restored machine is defined from what libvirt said when it was running.
	definition := filepath.Join(machine.directory, "live.xml")
	check(t, os.WriteFile(definition, []byte(machine.command("virsh", "dumpxml", machine.name)), 0o600))
	machine.command("virsh", "destroy", machine.name, "--graceful")
	machine.command("virsh", "define", definition)

	request := machine.request()
	request.PoweredOff = job.PoweredOffStart

	return machine, backup, request
}

func (l *lab) state() string { return strings.TrimSpace(l.command("virsh", "domstate", l.name)) }

// renamedMachine simulates a name reassigned after the UUID lookup for the lock.
type renamedMachine struct{ job.Hypervisor }

func (renamedMachine) UUID(context.Context, string) (string, error) {
	return uuid.UUID{}.String(), nil
}

func TestReplacedWhileOff(t *testing.T) {
	t.Parallel()

	machine, backup, request := off(t)
	backup.Hypervisor = renamedMachine{backup.Hypervisor}

	_, err := backup.Run(t.Context(), request)
	if !errors.Is(err, hypervisor.ErrReplaced) {
		t.Errorf("backup of a replacement machine: %v", err)
	}

	if state := machine.state(); state != shutOff {
		t.Errorf("the replacement machine is %q", state)
	}
}

func TestPoweredOffMachine(t *testing.T) {
	t.Parallel()

	machine, backup, request := off(t)

	// It has no agent, and it does not need it.
	request.Freeze = job.FreezeRequire

	// The previous run died after starting the machine.
	identifier, err := machine.client.UUID(t.Context(), machine.name)
	check(t, err)

	_, err = machine.client.StartIdle(t.Context(), machine.name, identifier, hypervisor.DiskSelection{})
	check(t, err)

	for _, regions := range []int{1, 0} {
		request.Run = uuid.New()

		result, err := backup.Run(t.Context(), request)
		check(t, err)

		if result.Full || result.Read != regions+metadataFiles {
			t.Errorf("result = %+v, want an incremental of %d regions", result, regions)
		}

		machine.verify(t, result.SnapshotID, machine.digests())
		machine.requireConsistency(result.SnapshotID, manifest.PoweredOff)

		if state := machine.state(); state != shutOff {
			t.Errorf("the machine is %q after its backup", state)
		}
	}

	machine.command("virsh", "start", machine.name)
	machine.write("vda", 2*regionSize, block, 5)
	requireIncremental(machine, backup, 1)

	if state := machine.state(); state != "running" {
		t.Errorf("the machine that was running is %q after its backup", state)
	}
}

// stoppingHypervisor tells when a machine has been turned off.
type stoppingHypervisor struct {
	job.Hypervisor

	stopped func()
}

func (h stoppingHypervisor) StopIdle(ctx context.Context, domain hypervisor.Domain) (bool, error) {
	resumed, err := h.Hypervisor.StopIdle(ctx, domain)
	h.stopped()

	return resumed, err
}

// TestMachineWaitsTurnedOff makes a machine that is off wait until another one has been read whole.
func TestMachineWaitsTurnedOff(t *testing.T) {
	t.Parallel()

	machine, backup, request := off(t)
	other, otherBackup := prepared(t)
	otherRequest := other.request()

	backup.Slots = job.NewSlots(2, 1)
	otherBackup.Slots = backup.Slots
	request.Compare, otherRequest.Compare = true, true

	reading, waiting := make(chan struct{}), make(chan struct{})
	otherRequest.Started = func(context.Context, uuid.UUID) {
		close(reading)

		select {
		case <-waiting:
		case <-time.After(time.Minute):
			t.Error("the machine is not turned off while it waits")
		}
	}
	backup.Hypervisor = stoppingHypervisor{Hypervisor: machine.client, stopped: sync.OnceFunc(func() {
		if state := machine.state(); state != shutOff {
			t.Errorf("the machine is %q while it waits", state)
		}

		close(waiting)
	})}

	var wait sync.WaitGroup

	wait.Go(func() {
		_, err := otherBackup.Run(t.Context(), otherRequest)
		if err != nil {
			t.Error(err)
		}
	})

	<-reading

	result, err := backup.Run(t.Context(), request)

	wait.Wait()
	check(t, err)
	machine.verify(t, result.SnapshotID, machine.digests())
	machine.requireConsistency(result.SnapshotID, manifest.PoweredOff)

	if state := machine.state(); result.Full || state != shutOff {
		t.Errorf("full = %v, and the machine is %q after its backup", result.Full, state)
	}
}

// TestResumedMachine resumes the machine during its backup, which is what somebody who wants to use it would do.
func TestResumedMachine(t *testing.T) {
	t.Parallel()

	for name, orders := range map[string][]string{"running": {"resume"}, "paused": {"resume", "suspend"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			machine, backup, request := off(t)
			resume := func() {
				for _, order := range orders {
					machine.command("virsh", order, machine.name)
					machine.waitDiskActivity()
				}
			}
			request.Started = func(context.Context, uuid.UUID) { resume() }

			_, err := backup.Run(t.Context(), request)
			check(t, err)

			if state := machine.state(); state != name {
				t.Errorf("the machine is %q after the backup, want %q", state, name)
			}

			if strings.Contains(machine.domain().XML, "virtkeep:idle") {
				t.Error("the machine is still marked")
			}
		})
	}
}

// waitDiskActivity waits until the firmware looks for a system in the disks.
func (l *lab) waitDiskActivity() {
	l.t.Helper()
	l.command("sh", "-c", `until virsh domblkstat "$0" vda | grep -q 'rd_req [1-9]'; do sleep 0.1; done`, l.name)
}

func TestMachineThatCannotBeStarted(t *testing.T) {
	t.Parallel()

	machine, backup, request := off(t)

	fails := func(want error) {
		t.Helper()

		_, err := backup.Run(t.Context(), request)
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}

	request.PoweredOff = job.PoweredOffFail

	fails(hypervisor.ErrInactive)

	request.PoweredOff = job.PoweredOffStart

	machine.command("virsh", "start", machine.name)
	machine.command("virsh", "managedsave", machine.name)
	fails(hypervisor.ErrNotStartable)

	if information := machine.command("virsh", "dominfo", machine.name); !strings.Contains(information, shutOff) ||
		!strings.Contains(strings.Join(strings.Fields(information), " "), "Managed save: yes") {
		t.Errorf("the saved memory was lost:\n%s", information)
	}
}
