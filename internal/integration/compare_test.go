//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/job"
)

// TestComparison changes a block behind the back of QEMU, which is what a failure of the record would look like.
func TestComparison(t *testing.T) {
	t.Parallel()

	const offset = 5 * regionSize

	machine, backup := prepared(t)
	machine.write("vda", offset, block, 7)
	requireIncremental(machine, backup, 2)

	// Nothing is wrong yet, so the comparison only finds the change that was recorded.
	machine.write("vda", 2*regionSize, block, 3)

	request := machine.request()
	request.Compare = true

	result, err := backup.Run(t.Context(), request)
	check(t, err)

	if result.Full || result.Read != result.Files {
		t.Errorf("result = %+v, want an incremental that reads every file", result)
	}

	machine.command("virsh", "destroy", machine.name, "--graceful")
	machine.overwrite("vda", offset, bytes.Repeat([]byte{9}, block))
	machine.command("virsh", "start", machine.name)

	backup.CompareEvery = time.Hour

	result = machine.run(backup)
	if result.Read != metadataFiles {
		t.Errorf("result = %+v, but the machine was compared less than an hour ago", result)
	}

	backup.CompareEvery = time.Nanosecond

	result, err = backup.Run(t.Context(), machine.request())
	if !errors.Is(err, job.ErrUnrecorded) {
		t.Fatalf("error = %v, want ErrUnrecorded", err)
	}

	machine.verify(t, result.SnapshotID, machine.digests())

	backup.CompareEvery = 0

	requireIncremental(machine, backup, 0)
}

// TestComparisonOfEmptyRegion changes a region that no backup has, because it was empty.
func TestComparisonOfEmptyRegion(t *testing.T) {
	t.Parallel()

	const offset = 5 * regionSize

	machine := newLab(t)
	backup := machine.backup()

	// The blocks have a place in the image, but the file system keeps nothing in them.
	machine.command("virsh", "destroy", machine.name, "--graceful")
	machine.command("qemu-img", "create", "-q", "-f", "qcow2", "-o", "preallocation=metadata", machine.image("vda"),
		strconv.Itoa(diskSize))
	machine.command("virsh", "start", machine.name)
	machine.run(backup)

	machine.command("virsh", "destroy", machine.name, "--graceful")
	machine.overwrite("vda", offset, make([]byte, block))
	machine.command("virsh", "start", machine.name)

	backup.CompareEvery = time.Nanosecond

	// It is still empty.
	machine.run(backup)

	machine.command("virsh", "destroy", machine.name, "--graceful")
	machine.overwrite("vda", offset+regionSize, bytes.Repeat([]byte{9}, block))
	machine.command("virsh", "start", machine.name)

	result, err := backup.Run(t.Context(), machine.request())
	if !errors.Is(err, job.ErrUnrecorded) {
		t.Fatalf("error = %v, want ErrUnrecorded", err)
	}

	machine.verify(t, result.SnapshotID, machine.digests())
}

// overwrite changes the image of a machine that is off, without the help of QEMU.
func (l *lab) overwrite(disk string, offset int64, data []byte) {
	l.t.Helper()

	var extents []struct {
		Offset *int64 `json:"offset"`
		Start  int64  `json:"start"`
		Length int64  `json:"length"`
	}

	check(l.t, json.Unmarshal([]byte(l.command("qemu-img", "map", "--output=json", l.image(disk))), &extents))

	for _, extent := range extents {
		if extent.Offset == nil || offset < extent.Start || offset >= extent.Start+extent.Length {
			continue
		}

		image, err := os.OpenFile(l.image(disk), os.O_WRONLY, 0)
		check(l.t, err)

		_, err = image.WriteAt(data, *extent.Offset+offset-extent.Start)
		check(l.t, errors.Join(err, image.Close()))
		copy(l.disks[disk][offset:], data)

		return
	}

	l.t.Fatalf("no data at %d of %s", offset, disk)
}
