//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"
)

// TestScatteredWrites changes one block of every two, so the list of changes is as long as it can be.
func TestScatteredWrites(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	machine.run(backup)

	orders := make([]string, 0, diskSize/(2*block))

	for offset := 0; offset < diskSize; offset += 2 * block {
		orders = append(orders, fmt.Sprintf(
			"qemu-monitor-command %s --hmp 'qemu-io -d /machine/peripheral/virtio-disk1/virtio-backend \"write -P 5 %d %d\"'",
			machine.name,
			offset,
			block,
		))

		for index := range block {
			machine.disks["vdb"][offset+index] = 5
		}
	}

	if output := strings.TrimSpace(machine.command("virsh", "-q", strings.Join(orders, "; "))); output != "" {
		t.Fatal(output)
	}

	result := machine.run(backup)
	if result.Full || result.Read != diskSize/regionSize+metadataFiles {
		t.Errorf("result = %+v, want an incremental of one whole disk", result)
	}

	machine.verify(t, result.SnapshotID, machine.digests())

	// The allocated blocks are as scattered as the changes.
	machine.command("virsh", "checkpoint-delete", machine.name, machine.checkpoints()[0])

	result = machine.run(backup)
	if !result.Full {
		t.Errorf("result = %+v, want a full one", result)
	}

	machine.verify(t, result.SnapshotID, machine.digests())
}

// TestDiskAttachedWhileWaiting adds a disk when the machine is already waiting for its turn.
func TestDiskAttachedWhileWaiting(t *testing.T) {
	t.Parallel()

	for name, previous := range map[string]bool{"full": false, "incremental": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			machine := newLab(t)
			backup, request := machine.backup(), machine.request()

			if previous {
				machine.run(backup)
			}

			// The incremental one waits twice, because it turns out to be impossible.
			attach := sync.OnceFunc(func() { machine.attach("vdc") })
			request.Started = func(context.Context, uuid.UUID) { attach() }

			result, err := backup.Run(t.Context(), request)
			check(t, err)
			machine.verify(t, result.SnapshotID, machine.digests())
		})
	}
}

// attach adds a disk with some data to the running machine.
func (l *lab) attach(disk string) {
	l.t.Helper()

	l.command("qemu-img", "create", "-q", "-f", "qcow2", l.image(disk), "3M")
	l.command("virsh", "attach-disk", l.name, l.image(disk), disk, "--subdriver", "qcow2", "--live")

	l.disks[disk] = make([]byte, 3<<20)
}

// TestScratchOfAnotherBoot leaves the files that a computer that lost its power would leave. Libvirt does not replace
// them.
func TestScratchOfAnotherBoot(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	left := filepath.Join(backup.Directory, machine.identifier().String(), "scratch", "vda.qcow2")
	check(t, os.WriteFile(left, []byte("old"), 0o600))
	requireIncremental(machine, backup, 1)
}

func (l *lab) identifier() uuid.UUID {
	l.t.Helper()

	domain, err := l.client.Domain(l.t.Context(), l.name)
	check(l.t, err)

	return domain.UUID
}

// TestForeignBackupSurvives closes the backup of virtkeep when another program has already started its own.
func TestForeignBackupSurvives(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	definition := filepath.Join(machine.directory, "foreign.xml")
	// QEMU can write there.
	socket := filepath.Join(backup.Directory, machine.identifier().String(), "nbd", "foreign.sock")

	check(t, os.WriteFile(definition, fmt.Appendf(nil,
		"<domainbackup mode='pull'><server transport='unix' socket='%s'/></domainbackup>", socket), 0o600))
	machine.command("virsh", "backup-begin", machine.name, definition)

	domain, err := machine.client.Domain(t.Context(), machine.name)
	check(t, err)
	check(t, machine.client.EndBackup(t.Context(), domain, "/ours"))

	active, err := machine.client.ActiveBackup(t.Context(), domain)
	if err != nil || active != socket {
		t.Errorf("active backup = %q, %v, want the foreign one", active, err)
	}

	_, err = backup.Run(t.Context(), machine.request())
	if err == nil || !strings.Contains(err.Error(), "another program") {
		t.Errorf("error = %v, want a refusal", err)
	}

	check(t, machine.client.EndBackup(t.Context(), domain, socket))
	requireIncremental(machine, backup, 1)
}

// TestForeignNetworkBackup has a backup of another program that is not served in a socket of this computer.
func TestForeignNetworkBackup(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	definition := filepath.Join(machine.directory, "foreign.xml")

	var network net.ListenConfig

	free, err := network.Listen(t.Context(), "tcp", "127.0.0.1:0")
	check(t, err)

	_, port, err := net.SplitHostPort(free.Addr().String())
	check(t, err)
	check(t, free.Close())

	check(t, os.WriteFile(definition, fmt.Appendf(nil,
		"<domainbackup mode='pull'><server transport='tcp' name='127.0.0.1' port='%s'/></domainbackup>", port), 0o600))
	machine.command("virsh", "backup-begin", machine.name, definition)

	started := time.Now()

	_, err = backup.Run(t.Context(), machine.request())
	if err == nil || !strings.Contains(err.Error(), "another program") {
		t.Errorf("error = %v after %v, want a refusal", err, time.Since(started))
	}

	machine.command("virsh", "domjobabort", machine.name)
	requireIncremental(machine, backup, 1)
}

// TestReplacedDisk keeps even the bitmap of the original, but the new image has different data in a clean region.
func TestReplacedDisk(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	backup := machine.backup()
	machine.write("vdb", 0, 4*regionSize, 1)
	requireFull(machine, backup)
	machine.command("virsh", "destroy", machine.name, "--graceful")
	image := machine.image("vdb")
	check(t, os.Rename(image, image+".old"))
	machine.command("cp", image+".old", image)
	machine.overwrite("vdb", 2*regionSize, bytes.Repeat([]byte{9}, block))
	machine.command("virsh", "start", machine.name)

	requireFull(machine, backup)
	requireIncremental(machine, backup, 0)
}

func TestExternalSnapshotAndCommit(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	machine.command("virsh", "snapshot-create-as", machine.name, "--disk-only", "--no-metadata", "--atomic",
		"--diskspec", "vda,snapshot=external,file="+machine.image("overlay"), "--diskspec", "vdb,snapshot=no")
	machine.write("vda", 2*regionSize, block, 3)
	requireFull(machine, backup)
	requireIncremental(machine, backup, 0)

	machine.command("virsh", "blockcommit", machine.name, "vda", "--active", "--pivot")
	machine.write("vda", 3*regionSize, block, 4)
	requireFull(machine, backup)
	requireIncremental(machine, backup, 0)
}
