//go:build integration

package integration_test

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/recovery"
)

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
