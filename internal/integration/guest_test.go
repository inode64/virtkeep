//go:build integration

package integration_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/recovery"
)

const (
	guestLimit = 90 * time.Second

	guestDevices = `<serial type='file'><source path='@directory@/console.log'/></serial>
<disk type='file' device='cdrom'><driver name='qemu' type='raw'/><source file='@directory@/seed.iso'/>
<target dev='sda' bus='sata'/><readonly/></disk>`

	// The guest writes the same sequence to both disks, always first to the system disk, and announces each step when it
	// is safely stored. A copy is a single instant only if the second disk is never ahead of the first one.
	writerScript = `#!/bin/sh
exec >/dev/ttyS0 2>&1
mkfs.ext4 -q -F /dev/vdb && mkdir -p /data /records && mount /dev/vdb /data || { echo "guest: cannot start"; exit; }
n=0
while :; do
	n=$((n+1))
	for directory in /records /data; do
		dd if=/dev/urandom of=$directory/$n.bin bs=16k count=$((n%8+1)) 2>/dev/null
		sync
		(cd $directory && sha256sum $n.bin >$n.sum)
		sync
		rm -f $directory/$((n-60)).sum
		sync
		rm -f $directory/$((n-60)).bin
	done
	echo "guest: stored $n"
done
`

	readerScript = `#!/bin/sh
exec >/dev/ttyS0 2>&1
e2fsck -p /dev/vdb; echo "guest: e2fsck $?"
mkdir -p /data && mount /dev/vdb /data || echo "guest: cannot mount"
for directory in /records /data; do
	cd $directory
	bad=0; last=0
	for sum in *.sum; do
		# A checksum is written after its file is stored, so an empty one says nothing about the file.
		[ -s $sum ] || continue
		sha256sum -c -s $sum || { bad=$((bad+1)); echo "guest: damaged $directory/$sum"; }
		[ ${sum%.sum} -gt $last ] && last=${sum%.sum}
	done
	echo "guest: checked $directory last=$last bad=$bad"
done
dmesg | grep -iE 'ext4.*error|I/O error' | sed 's/^/guest: kernel /'
echo "guest: finished"
`
)

// observingHypervisor notes how far the guest had got before and after the instant of the backup.
type observingHypervisor struct {
	job.Hypervisor

	stored        func() int
	before, after int
}

func (h *observingHypervisor) BeginBackup(
	ctx context.Context, domain hypervisor.Domain, request hypervisor.BackupRequest,
) error {
	h.before = h.stored()
	err := h.Hypervisor.BeginBackup(ctx, domain, request)
	h.after = h.stored()

	return err
}

// TestRealGuest backs up a Linux system that never stops writing, restores one of the incrementals as a machine that
// starts from its own firmware and disks, and lets that machine check its own files.
//
// VIRTKEEP_GUEST_IMAGE names a qcow2 image that starts with UEFI, has ext4 tools and runs cloud-init, such as the
// "cloudinit" images of Alpine Linux.
func TestRealGuest(t *testing.T) {
	t.Parallel()

	image := os.Getenv("VIRTKEEP_GUEST_IMAGE")
	if image == "" {
		t.Skip("VIRTKEEP_GUEST_IMAGE is not set")
	}

	machine := newLabWith(t, parts{
		attributes: " firmware='efi'", image: image, script: writerScript, memory: 512, devices: guestDevices,
		system: "<firmware><feature enabled='no' name='secure-boot'/></firmware>",
	})

	machine.waitConsole(`guest: stored 5\b`)

	backup := machine.backup()
	observer := &observingHypervisor{Hypervisor: machine.client, stored: machine.stored, before: 0, after: 0}
	backup.Hypervisor = observer

	var result job.Result

	for round := range 4 {
		result = machine.run(backup)
		if result.Full != (round == 0) {
			t.Fatalf("round %d: full = %v", round, result.Full)
		}

		t.Logf("round %d: read %d of %d files, guest between %d and %d", round, result.Read, result.Files,
			observer.before, observer.after)
		time.Sleep(time.Second)
	}

	machine.replaceWith(result.SnapshotID)
	machine.waitConsole(`guest: finished`)

	console := machine.console()
	system := lastNumber(t, console, `guest: checked /records last=(\d+)`)
	data := lastNumber(t, console, `guest: checked /data last=(\d+)`)
	t.Logf("the restored guest has %d records in its system disk and %d in the other", system, data)

	// The console can be a few records late, but it never announces one that is not stored.
	const delay = 5
	if system < observer.before || data < observer.before || system > observer.after+delay {
		t.Errorf("the last record is %d, want between %d and %d", system, observer.before, observer.after+delay)
	}

	if data > system || data < system-1 {
		t.Errorf("the disks are from different instants: %d and %d", system, data)
	}

	if got := lastNumber(t, console, `guest: e2fsck (\d+)`); got != 0 {
		t.Errorf("e2fsck ended with %d", got)
	}

	if strings.Contains(console, "guest: damaged") || strings.Contains(console, "guest: kernel") ||
		strings.Contains(console, "guest: cannot") {
		t.Errorf("the restored guest found errors:\n%s", console)
	}
}

// seed prepares the disk where cloud-init finds the script. Each call describes a new instance, so that the script runs
// although the system has already started before.
func (l *lab) seed(script string) {
	l.t.Helper()

	directory := l.t.TempDir()
	files := map[string]string{
		"user-data": script,
		"meta-data": fmt.Sprintf("instance-id: %s-%d\nlocal-hostname: guest\n", l.name, time.Now().UnixNano()),
	}

	for name, content := range files {
		check(l.t, os.WriteFile(filepath.Join(directory, name), []byte(content), 0o600))
	}

	l.command("mkisofs", "-quiet", "-V", "cidata", "-J", "-r", "-o", filepath.Join(l.directory, "seed.iso"), directory)
}

func (l *lab) console() string {
	l.t.Helper()

	return string(readFile(l.t, filepath.Join(l.directory, "console.log")))
}

func (l *lab) waitConsole(pattern string) {
	l.t.Helper()

	expression := regexp.MustCompile(pattern)
	for deadline := time.Now().Add(guestLimit); time.Now().Before(deadline); time.Sleep(10 * pollPeriod) {
		if expression.MatchString(l.console()) {
			return
		}
	}

	console := l.console()
	l.t.Fatalf("the guest did not print %q:\n%s", pattern, console[max(0, len(console)-4000):])
}

// stored returns the last record that the guest announced.
func (l *lab) stored() int {
	return lastNumber(l.t, l.console(), `guest: stored (\d+)\r?\n`)
}

func lastNumber(t *testing.T, text, pattern string) int {
	t.Helper()

	matches := regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		t.Fatalf("%q is not in:\n%s", pattern, text)
	}

	number, err := strconv.Atoi(matches[len(matches)-1][1])
	check(t, err)

	return number
}

// replaceWith removes the machine with its disks, and starts in its place the one of a snapshot.
func (l *lab) replaceWith(snapshotID string) {
	l.t.Helper()

	domain, err := l.client.Domain(l.t.Context(), l.name)
	check(l.t, err)

	l.command("virsh", "destroy", l.name)
	l.command("virsh", "undefine", l.name, "--nvram", "--checkpoints-metadata")
	check(l.t, errors.Join(os.Remove(l.image("vda")), os.Remove(l.image("vdb"))))

	restored := filepath.Join(l.directory, "restored")
	check(l.t, recovery.Machine(l.t.Context(), l.repository, snapshotID, restored))
	//nolint:gosec // QEMU can run as another user and has to reach the images.
	check(l.t, os.Chmod(restored, 0o711))

	definition := strings.NewReplacer(
		l.image("vda"), filepath.Join(restored, "vda.raw"),
		l.image("vdb"), filepath.Join(restored, "vdb.raw"),
		"type='qcow2' discard", "type='raw' discard",
		domain.Firmware, filepath.Join(restored, "nvram.fd"),
	).Replace(string(readFile(l.t, filepath.Join(restored, "domain.xml"))))
	path := filepath.Join(l.directory, "restored.xml")
	check(l.t, os.WriteFile(path, []byte(definition), 0o600))

	l.seed(readerScript)
	l.command("virsh", "define", path)
	l.command("virsh", "start", l.name)
}
