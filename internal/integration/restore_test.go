//go:build integration

package integration_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/recovery"
)

const (
	// Restic needs a moment to open the repository and find the lock.
	unlockTime  = 5 * time.Second
	waitMessage = "waiting for the repository"
)

// lockRepository leaves the lock of a check that was killed, and returns the function that removes it.
func (l *lab) lockRepository() func() {
	l.t.Helper()

	checking := l.process("restic", "check")
	check(l.t, checking.Start())

	locks := filepath.Join(l.directory, "repository", "locks")

	for deadline := time.Now().Add(readyLimit); time.Now().Before(deadline); time.Sleep(pollPeriod) {
		found, err := filepath.Glob(filepath.Join(locks, "*[0-9a-f]"))
		check(l.t, err)

		// Restic writes it with another name, which has a suffix, and waits before it goes on.
		if len(found) == 1 && !strings.Contains(found[0], "-tmp-") {
			check(l.t, checking.Process.Kill())
			l.t.Logf("the check ended: %v", checking.Wait())

			return func() { check(l.t, os.Remove(found[0])) }
		}
	}

	l.t.Fatal("restic check did not lock the repository")

	return nil
}

// TestReadAfterWaiting reads a file when the repository was locked at first. Restic says that it waits in the same
// place where it writes the content.
func TestReadAfterWaiting(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	snapshot := machine.run(machine.backup()).SnapshotID
	release := machine.lockRepository()

	machine.repository.WaitForLock(time.Minute)
	time.AfterFunc(unlockTime, release)

	_, err := manifest.Read(t.Context(), machine.repository, snapshot)
	check(t, err)
}

// TestLockedRepository runs the commands that only read while another program has the repository for itself, and then
// the ones that wait for it.
func TestLockedRepository(t *testing.T) {
	t.Parallel()

	binary := buildCommand(t)
	machine := newLab(t)
	backup := machine.backup()
	first, last := machine.run(backup).SnapshotID, machine.run(backup).SnapshotID
	path := filepath.Join(machine.directory, "locked.yaml")
	check(t, os.WriteFile(path, []byte("libvirt: {socket: /nonexistent}\nretention: {last: 1}\n"), 0o600))

	release := machine.lockRepository()

	for command, want := range map[string]string{"status": last, "snapshots": last, "consolidate -dry-run": first} {
		arguments := strings.Fields(command)

		output := machine.command(binary, slices.Insert(arguments, 1, configFlag, path)...)
		if !strings.Contains(output, want) {
			t.Errorf("%s:\n%s", command, output)
		}
	}

	if output := machine.command(binary, "inspect", configFlag, path, last); !strings.Contains(output, "vda") {
		t.Errorf("inspect:\n%s", output)
	}

	// There is no libvirt.
	report, err := machine.process(binary, "doctor", configFlag, path).Output()
	if err == nil || !strings.Contains(string(report), "ok   repository: ") {
		t.Errorf("doctor: %v\n%s", err, report)
	}

	time.AfterFunc(unlockTime, release)

	image := filepath.Join(t.TempDir(), "vda.raw")

	output, err := machine.process(binary, "restore", configFlag, path, "-disk", "vda", last, image).CombinedOutput()
	if err != nil || !strings.Contains(string(output), waitMessage) {
		t.Fatalf("restore: %v\n%s", err, output)
	}

	if fileDigest(t, image) != machine.digests()["vda"] {
		t.Error("the restored disk differs")
	}

	time.AfterFunc(unlockTime, machine.lockRepository())

	opened := machine.browse("-raw", last)
	if !strings.Contains(strings.Join(opened.log, "\n"), waitMessage) {
		t.Errorf("browse: %q", opened.log)
	}

	opened.end(syscall.SIGINT)
}

// TestRestoredCopy runs a copy next to the original machine, which must not notice it.
func TestRestoredCopy(t *testing.T) {
	t.Parallel()

	original := newLabWith(t, withState())
	original.write("vda", 3*regionSize, block, 5)

	result := original.run(original.backup())
	directory := filepath.Join(original.directory, "copy")

	restored, err := recovery.Machine(t.Context(), original.repository, recovery.MachineRequest{
		Snapshot: result.SnapshotID, Directory: directory, Format: recovery.FormatQCOW2, Name: original.name + "-copy",
	})
	check(t, err)

	if len(restored.Missing) != 0 {
		t.Errorf("missing = %q", restored.Missing)
	}

	// Libvirt rejects this one, and the administrator tries again after correcting it.
	wrong := strings.Replace(restored.Definition, "<devices>", "<devices><emulator>/nonexistent</emulator>", 1)
	if original.client.Define(t.Context(), wrong, restored.TPM) == nil {
		t.Fatal("libvirt accepted a wrong definition")
	}

	check(t, original.client.Define(t.Context(), restored.Definition, restored.TPM))

	// It shares everything but the machine: the disks of the copy have the same content.
	machine := *original
	machine.name += "-copy"
	machine.directory = directory
	// The daemon is still needed to stop the original.
	t.Cleanup(func() { machine.command("sh", "-c", "virsh destroy "+machine.name+" || true") })
	machine.command("virsh", "start", machine.name)

	domain, err := machine.client.Domain(t.Context(), machine.name)
	check(t, err)

	const permanent = "tpm2/tpm2-00.permall"

	want := readFile(t, filepath.Join(directory, "tpm", permanent))
	if len(want) == 0 || !bytes.Equal(readFile(t, filepath.Join(domain.TPM, permanent)), want) {
		t.Error("the copy did not start with the restored TPM")
	}

	copied := machine.run(machine.backup())
	if !copied.Full {
		t.Error("the first backup of the copy is not a full one")
	}

	machine.verify(t, copied.SnapshotID, machine.digests())

	err = original.client.Define(t.Context(), restored.Definition, restored.TPM)
	if !errors.Is(err, hypervisor.ErrExists) {
		t.Errorf("error = %v, want one that protects the existing machine", err)
	}

	if original.run(original.backup()).Full {
		t.Error("the original machine lost its checkpoint")
	}
}
