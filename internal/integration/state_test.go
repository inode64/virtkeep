//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/restic"
)

// withState describes a machine that has more to store than its disks.
func withState() parts {
	return parts{
		attributes: " firmware='efi'", system: "", image: "", script: "", memory: 256,
		devices: "<tpm model='tpm-crb'><backend type='emulator' version='2.0'/></tpm>",
	}
}

// TestWholeMachine checks that the UEFI variables and the TPM are stored and restored with the disks.
func TestWholeMachine(t *testing.T) {
	t.Parallel()

	machine := newLabWith(t, withState())
	machine.write("vdb", 7*regionSize, block, 4)
	// The firmware changes its variables while it starts, and they are compared with the live file.
	machine.command("virsh", "suspend", machine.name)

	domain, err := machine.client.Domain(t.Context(), machine.name)
	check(t, err)

	result := machine.run(machine.backup())
	restored := filepath.Join(t.TempDir(), "restored")
	command := machine.process(buildCommand(t), "restore", configFlag, machine.localConfig(),
		"-format", recovery.FormatRaw, result.SnapshotID, restored)

	var warnings bytes.Buffer

	command.Stderr = &warnings
	check(t, command.Run())

	if !strings.Contains(warnings.String(), "virsh define") || !strings.Contains(warnings.String(), restored+"/tpm") {
		t.Errorf("missing manual TPM warning: %s", &warnings)
	}

	for disk, want := range machine.digests() {
		if fileDigest(t, filepath.Join(restored, disk+".raw")) != want {
			t.Errorf("the restored %s differs from the disk", disk)
		}
	}

	if got := readFile(t, filepath.Join(restored, "domain.original.xml")); string(got) != domain.XML {
		t.Error("the restored definition differs")
	}

	if !bytes.Equal(readFile(t, filepath.Join(restored, "nvram.fd")), readFile(t, domain.Firmware)) {
		t.Error("the restored UEFI variables differ")
	}

	const permanent = "tpm2/tpm2-00.permall"

	got := readFile(t, filepath.Join(restored, "tpm", permanent))
	if len(got) == 0 || !bytes.Equal(got, readFile(t, filepath.Join(domain.TPM, permanent))) {
		t.Error("the restored TPM differs")
	}
}

func (l *lab) killLibvirt() {
	l.t.Helper()

	pid := l.signal(filepath.Join(l.runtime, "virtqemud.pid"), syscall.SIGKILL)
	for syscall.Kill(pid, 0) == nil {
		time.Sleep(pollPeriod)
	}
}

// TestKilledLibvirt kills the daemon during the capture. QEMU keeps the backup job, so the next run has to find it.
func TestKilledLibvirt(t *testing.T) {
	t.Parallel()

	if isSystem() {
		t.Skip("the system daemon is shared with the other tests")
	}

	machine, backup := prepared(t)
	killed := *backup
	killed.Hypervisor = writingHypervisor{Hypervisor: machine.client, write: machine.killLibvirt}

	_, err := killed.Run(t.Context(), machine.request())
	if !errors.Is(err, hypervisor.ErrDisconnected) {
		t.Fatalf("error = %v, want ErrDisconnected", err)
	}

	// virsh starts the daemon again.
	machine.command("virsh", "domstate", machine.name)

	err = machine.client.Close()
	if err != nil {
		t.Logf("the old connection reported: %v", err)
	}

	machine.client = machine.dial()
	machine.write("vda", 3*regionSize, block, 3)
	requireIncremental(machine, machine.backup(), 2)
}

// TestDaemonLostAtTheEnd loses libvirt while the program closes the connection, with the backup already stored.
func TestDaemonLostAtTheEnd(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)

	var log bytes.Buffer

	process := machine.process(buildCommand(t),
		slices.Insert(machine.backupArguments(), 1, "-socket", machine.fragileSocket())...)
	process.Stderr = &log

	output, err := process.Output()
	if err != nil || !strings.Contains(string(output), kindIncremental) {
		t.Errorf("backup: %v, %q\n%s", err, output, &log)
	}

	requireIncremental(machine, backup, 0)
}

// TestDaemonLostAfterDefining loses libvirt while the program closes the connection, with the machine already defined.
func TestDaemonLostAfterDefining(t *testing.T) {
	t.Parallel()

	const failure = "the machine is not defined"

	command := buildCommand(t)
	machine := newLab(t)
	snapshot := machine.run(machine.backup()).SnapshotID
	name := machine.name + "-restored"
	restore := func(directory string, options ...string) (string, error) {
		arguments := slices.Concat([]string{"restore", configFlag, machine.localConfig(), "-define", "-name", name},
			options, []string{snapshot, filepath.Join(machine.directory, directory)})
		output, err := machine.process(command, arguments...).CombinedOutput()

		return string(output), err
	}

	output, err := restore("first", "-socket", machine.fragileSocket())
	if err != nil || strings.Contains(output, failure) || !strings.Contains(output, "level=WARN") {
		t.Errorf("restore: %v\n%s", err, output)
	}

	machine.command("virsh", "dominfo", name)
	t.Cleanup(func() { machine.command("virsh", "undefine", name) })

	// Now the definition itself is what fails, because the name is taken.
	output, err = restore("second")
	if err == nil || !strings.Contains(output, failure) {
		t.Errorf("second restore: %v\n%s", err, output)
	}
}

// fragileSocket returns a socket for one connection with the daemon, which is lost as soon as the program asks to close
// it.
func (l *lab) fragileSocket() string {
	l.t.Helper()

	var (
		network net.ListenConfig
		dialer  net.Dialer
		serving sync.WaitGroup
	)

	path := filepath.Join(l.directory, "fragile.sock")
	listener, err := network.Listen(l.t.Context(), "unix", path)
	check(l.t, err)

	daemon, err := dialer.DialContext(l.t.Context(), "unix", filepath.Join(l.runtime, "virtqemud-sock"))
	check(l.t, err)

	serving.Go(func() {
		client, err := listener.Accept()
		if err != nil {
			l.t.Errorf("accept the connection: %v", err)

			return
		}

		serving.Go(func() {
			_, copyErr := io.Copy(client, daemon)
			l.t.Logf("the daemon has nothing more to say: %v", copyErr)
		})

		err = relayRequests(client, daemon)
		l.t.Logf("the connection is lost: %v", errors.Join(err, client.Close(), daemon.Close()))
	})

	l.t.Cleanup(func() {
		check(l.t, listener.Close())
		serving.Wait()
	})

	return path
}

func relayRequests(client io.Reader, daemon io.Writer) error {
	const (
		// Every message begins with its length, the program, the version and the procedure.
		header    = 16
		procedure = 12
		closeCall = 2
	)

	for {
		var start [header]byte

		_, err := io.ReadFull(client, start[:])
		if err != nil {
			return fmt.Errorf("read a request: %w", err)
		}

		if binary.BigEndian.Uint32(start[procedure:]) == closeCall {
			return nil
		}

		rest := io.LimitReader(client, int64(binary.BigEndian.Uint32(start[:]))-header)

		_, err = io.Copy(daemon, io.MultiReader(bytes.NewReader(start[:]), rest))
		if err != nil {
			return fmt.Errorf("send the request: %w", err)
		}
	}
}

// TestLibvirtRestartsWhileWaiting restarts the daemon during a backup. The next one was already waiting for its turn,
// and must not fail too.
func TestLibvirtRestartsWhileWaiting(t *testing.T) {
	t.Parallel()

	if isSystem() {
		t.Skip("the system daemon is shared with the other tests")
	}

	machine, backup := prepared(t)
	waiting := machine.backup()
	backup.Slots = job.NewSlots(1, 1)
	client := machine.dial()
	waiting.Hypervisor, waiting.Slots = client, backup.Slots
	finished := make(chan error, 1)

	backup.Hypervisor = writingHypervisor{Hypervisor: machine.client, write: func() {
		go func() {
			_, err := waiting.Run(t.Context(), machine.request())
			finished <- err
		}()

		machine.killLibvirt()
		// virsh starts it again.
		machine.command("virsh", "domstate", machine.name)
	}}

	_, err := backup.Run(t.Context(), machine.request())
	if !errors.Is(err, hypervisor.ErrDisconnected) {
		t.Errorf("error = %v, want ErrDisconnected", err)
	}

	check(t, <-finished)
	check(t, client.Close())
	check(t, machine.client.Close())

	machine.client = machine.dial()
}

func TestScratchReserveIsCheckedBeforeStarting(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	huge := *backup
	huge.ScratchReserve = 1 << 62

	_, err := huge.Run(t.Context(), machine.request())
	if !errors.Is(err, job.ErrSpace) {
		t.Fatalf("error = %v, want ErrSpace", err)
	}

	requireIncremental(machine, backup, 1)
}

// TestCancelledBackupClosesTheJob checks that the job does not stay open while restic is still stopping.
func TestCancelledBackupClosesTheJob(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancelled := *backup
	cancelled.Repository = failingRepository{
		Repository: machine.repository,
		backup: func(context.Context, restic.BackupRequest) (restic.Summary, error) {
			cancel()
			machine.waitNoJob() //nolint:contextcheck // The context of the backup has just been cancelled.

			return restic.Summary{}, errInjected
		},
	}

	_, err := cancelled.Run(ctx, machine.request())
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}

	requireIncremental(machine, backup, 1)
}

// TestScratchFillsUp writes to the disk during the capture until a small file system runs out of its reserve. No write
// of the guest may fail: the content of the next backup proves it.
func TestScratchFillsUp(t *testing.T) {
	t.Parallel()

	if !isSystem() {
		t.Skip("only root can mount a small file system for the scratch files")
	}

	const (
		used    = 60
		total   = "size=64m,mode=711"
		reserve = 24 << 20
	)

	machine := newLab(t)
	backup := machine.backup()
	backup.ScratchReserve = reserve

	check(t, os.Mkdir(backup.Directory, 0o700))
	check(t, syscall.Mount("scratch", backup.Directory, "tmpfs", 0, total))
	t.Cleanup(func() { check(t, syscall.Unmount(backup.Directory, 0)) })

	machine.write("vda", 0, used*regionSize, 1)
	machine.run(backup)

	filling := *backup
	filling.Repository = failingRepository{
		Repository: machine.repository,
		backup: func(ctx context.Context, _ restic.BackupRequest) (restic.Summary, error) {
			for region := range used {
				machine.write("vda", region*regionSize, regionSize, 2) //nolint:contextcheck // The guest does not stop.

				if ctx.Err() != nil {
					break
				}
			}

			// The guest can write everything before the next look at the free space.
			select {
			case <-ctx.Done():
				return restic.Summary{}, context.Cause(ctx)
			case <-time.After(stopLimit):
				return restic.Summary{}, errInjected
			}
		},
	}

	_, err := filling.Run(t.Context(), machine.request())
	if !errors.Is(err, job.ErrSpace) {
		t.Fatalf("error = %v, want ErrSpace", err)
	}

	result := machine.run(backup)
	if result.Full {
		t.Error("the backup after abandoning one must be incremental")
	}

	machine.verify(t, result.SnapshotID, machine.digests())
}

func (l *lab) waitNoJob() {
	l.t.Helper()

	domain, err := l.client.Domain(l.t.Context(), l.name)
	check(l.t, err)

	for deadline := time.Now().Add(readyLimit); time.Now().Before(deadline); time.Sleep(pollPeriod) {
		socket, err := l.client.ActiveBackup(l.t.Context(), domain)
		check(l.t, err)

		if socket == "" {
			return
		}
	}

	l.t.Error("the backup job is still open")
}
