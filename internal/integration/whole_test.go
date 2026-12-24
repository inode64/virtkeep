//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/restic"
)

// reformat turns off the machine, changes the format of a disk and starts it again. The content is the same.
func (l *lab) reformat(disk, format string, options ...string) {
	l.t.Helper()

	l.command("virsh", "destroy", l.name, "--graceful")

	converted := l.image(disk) + ".new"
	l.command("qemu-img", append(append([]string{"convert", "-O", format}, options...), l.image(disk), converted)...)
	check(l.t, os.Rename(converted, l.image(disk)))

	driver := regexp.MustCompile(
		`type='\w+'( discard='unmap'/>\s*<source file='` + regexp.QuoteMeta(l.image(disk)) + `')`,
	)
	definition := l.command("virsh", "dumpxml", l.name, "--inactive")

	if !driver.MatchString(definition) {
		l.t.Fatalf("%s is not in the definition:\n%s", disk, definition)
	}

	path := filepath.Join(l.directory, "reformatted.xml")
	check(l.t, os.WriteFile(path, []byte(driver.ReplaceAllString(definition, "type='"+format+"'$1")), 0o600))
	l.command("virsh", "define", path)
	l.command("virsh", "start", l.name)
}

// TestDiskWithoutRecord has a disk that is always read whole next to another one with incremental backups.
func TestDiskWithoutRecord(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		options []string
		// regions is how many of them use space. QEMU gives some to the beginning of the raw images that it creates.
		regions int
	}{
		"raw":       {options: []string{"raw"}, regions: 5},
		"old qcow2": {options: []string{"qcow2", "-o", "compat=0.10"}, regions: 4},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			machine := newLab(t)
			backup := machine.backup()

			machine.write("vda", 0, 4*regionSize, 1)
			machine.write("vdb", 10*regionSize, 3*regionSize, 2)
			machine.reformat("vdb", test.options[0], test.options[1:]...)
			requireFull(machine, backup)

			machine.write("vda", regionSize, block, 3)
			machine.write("vdb", 11*regionSize, block, 4)
			requireOneInstant(machine, backup)
			requireIncremental(machine, backup, 1+test.regions)

			machine.write("vdb", 11*regionSize, block, 8)

			request := machine.request()
			request.Compare = true

			// Nobody knows if the changes of that disk were recorded, so they are not a problem.
			_, err := backup.Run(t.Context(), request)
			check(t, err)

			// From now on its changes are recorded, but the checkpoint does not have it.
			machine.reformat("vdb", "qcow2")
			requireFull(machine, backup)
			machine.write("vdb", 11*regionSize, block, 9)
			requireIncremental(machine, backup, 1)

			// And back. Libvirt cannot delete the checkpoint, because one of its disks has lost its part.
			machine.reformat("vdb", test.options[0], test.options[1:]...)
			machine.write("vda", 3*regionSize, block, 10)

			result := machine.run(backup)
			if result.Full {
				t.Errorf("result = %+v, want an incremental", result)
			}

			machine.verify(t, result.SnapshotID, machine.digests())

			if got := machine.checkpoints(); len(got) != 1 {
				t.Fatalf("checkpoints after the format change = %v, want only the verified one", got)
			}

			requireIncremental(machine, backup, test.regions)
		})
	}
}

// requireOneInstant writes to both disks during an incremental backup, which must not have any of it.
func requireOneInstant(machine *lab, backup *job.Backup) {
	machine.t.Helper()

	expected := machine.digests()
	busy := *backup
	busy.Hypervisor = writingHypervisor{Hypervisor: machine.client, write: func() {
		machine.write("vda", 2*regionSize, block, 5)
		machine.write("vdb", 12*regionSize, block, 6)
		machine.write("vdb", 30*regionSize, block, 7)
	}}

	result := machine.run(&busy)
	if result.Full {
		machine.t.Errorf("result = %+v, want an incremental", result)
	}

	machine.verify(machine.t, result.SnapshotID, expected)
}

// TestMachineWithoutCheckpoints has no disk whose changes can be recorded, so all its backups are full ones.
func TestMachineWithoutCheckpoints(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	machine.reformat("vda", "raw")
	machine.reformat("vdb", "raw")

	failing := *backup
	failing.Repository = failingRepository{
		Repository: machine.repository,
		backup: func(context.Context, restic.BackupRequest) (restic.Summary, error) {
			return restic.Summary{}, errInjected
		},
	}

	_, err := failing.Run(t.Context(), machine.request())
	if !errors.Is(err, errInjected) {
		t.Errorf("error = %v, want the injected one", err)
	}

	for pattern := range byte(2) {
		machine.write("vda", regionSize, block, 20+pattern)

		result := machine.run(backup)
		if !result.Full {
			t.Errorf("result = %+v, want a full one", result)
		}

		machine.verify(t, result.SnapshotID, machine.digests())

		if left := strings.Join(machine.checkpoints(), " "); left != "" {
			t.Errorf("checkpoints = %s, want none", left)
		}
	}
}

func (l *lab) useVolume() string {
	l.t.Helper()

	l.command("virsh", "destroy", l.name, "--graceful")

	pool := l.name + "-pool"
	l.command("virsh", "pool-create-as", pool, "dir", "--target", l.directory)
	l.t.Cleanup(func() { l.command("virsh", "pool-destroy", pool) })

	path := filepath.Join(l.directory, "domain.xml")
	definition := l.command("virsh", "dumpxml", l.name, "--inactive")
	xml := strings.Replace(definition, "disk type='file'", "disk type='volume'", 1)
	xml = strings.Replace(xml, "source file='"+l.image("vda")+"'",
		"source pool='"+pool+"' volume='vda.qcow2'", 1)
	check(l.t, os.WriteFile(path, []byte(xml), 0o600))
	l.command("virsh", "define", path)
	l.command("virsh", "start", l.name)

	return pool + "/vda.qcow2"
}

func TestOldVolumeList(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	machine.reformat("vda", "qcow2", "-o", "compat=0.10")
	source := machine.useVolume()

	domain, err := machine.client.Domain(t.Context(), machine.name)
	check(t, err)

	listed, err := machine.client.Machines(t.Context(), func(string) []string { return nil })
	check(t, err)

	for _, entry := range listed {
		if entry.Name != machine.name {
			continue
		}

		for _, disk := range entry.Disks {
			if disk.Source != source {
				continue
			}

			if domain.Records(disk.Name) || !disk.Whole {
				t.Errorf("listed disk = %+v, disks read whole = %v", disk, domain.Whole)
			}

			return
		}
	}

	t.Error("the volume was not listed")
}

func TestLocalVolume(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	machine.useVolume()

	backup := machine.backup()
	machine.write("vda", 0, block, 1)
	requireFull(machine, backup)
	machine.write("vda", regionSize, block, 2)

	result := machine.run(backup)
	if result.Full {
		t.Error("the local volume was read whole again")
	}

	machine.verify(t, result.SnapshotID, machine.digests())
}
