//go:build integration

package integration_test

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/inode64/virtkeep/internal/config"
)

// Only the repository at slot is reachable through the configuration. The system tests
// mount each repository in turn. Unprivileged tests swap directories on the same mount.
type rotationLab struct {
	*lab

	mount   string
	slot    string
	file    string
	ids     []string
	mounted bool
}

func newRotationLab(t *testing.T, media string) *rotationLab {
	t.Helper()

	//nolint:usetesting // TempDir need not be on this mount, shared by the test and its subprocesses.
	directory, err := os.MkdirTemp("/dev/shm", "virtkeep-")
	check(t, err)
	t.Cleanup(func() { check(t, os.RemoveAll(directory)) })
	machine := newLab(t)
	rotation := &rotationLab{
		lab:     machine,
		mount:   "/dev/shm",
		slot:    filepath.Join(directory, "connected"),
		file:    filepath.Join(machine.directory, "rotation.yaml"),
		ids:     nil,
		mounted: false,
	}

	if isSystem() {
		rotation.mount = rotation.slot
		check(t, os.Mkdir(rotation.slot, 0o700))
		t.Cleanup(func() {
			if rotation.mounted {
				check(t, syscall.Unmount(rotation.slot, 0))
			}
		})
	}

	for name := range strings.SplitSeq(media, "") {
		path := rotation.slot + name
		machine.command("restic", "init", "-q", "--repo", path)

		var repository struct {
			ID string `json:"id"`
		}
		check(
			t,
			json.Unmarshal([]byte(machine.command("restic", "--repo", path, "cat", "config")), &repository),
		)
		rotation.ids = append(rotation.ids, repository.ID)
	}

	rotation.configureRotation()

	return rotation
}

func (l *rotationLab) configureRotation(retire ...string) {
	l.t.Helper()
	data := fmt.Appendf(nil, `
restic:
  repository: %s
  rotation: {mount: %s, ids: [%s], retire: [%s]}
backup: {directory: %s, region_size: 1MiB, scratch_reserve: 1MiB, freeze: never}
machines: [{name: %s}]
retention: {last: 1}
`, l.slot, l.mount, strings.Join(l.ids, ", "), strings.Join(retire, ", "), filepath.Join(l.directory, "work"), l.name)
	check(l.t, os.WriteFile(l.file, data, 0o600))
}

func (l *rotationLab) connectMedium(name string) {
	l.t.Helper()

	if isSystem() {
		check(l.t, syscall.Mount(l.slot+name, l.slot, "", syscall.MS_BIND, ""))
		l.mounted = true

		return
	}

	check(l.t, os.Rename(l.slot+name, l.slot))
}

func (l *rotationLab) disconnect(name string) {
	l.t.Helper()

	if isSystem() {
		check(l.t, syscall.Unmount(l.slot, 0))
		l.mounted = false

		return
	}

	check(l.t, os.Rename(l.slot, l.slot+name))
}

func (l *rotationLab) invoke(command string, arguments ...string) string {
	l.t.Helper()

	return l.command(program(), append([]string{command, configFlag, l.file}, arguments...)...)
}

func (l *rotationLab) capture(want string) string {
	l.t.Helper()

	report := strings.Fields(l.invoke(backupCommand))
	if len(report) != 5 || report[2] != want {
		l.t.Fatalf("backup returned %q, want %s", report, want)
	}

	return report[3]
}

func (l *rotationLab) restoreLatest() {
	l.t.Helper()
	destination := filepath.Join(l.t.TempDir(), "restored")
	l.invoke("restore", "-latest", "-disk", "vda", "-disk", "vdb", l.name, destination)

	for name, want := range l.digests() {
		path := filepath.Join(destination, name+".raw")
		if fileDigest(l.t, path) != want {
			l.t.Fatalf("the restored %s differs", name)
		}

		check(l.t, os.Remove(path))
	}
}

func TestRotatingRepositories(t *testing.T) {
	t.Parallel()

	machine := newRotationLab(t, "ABCDE")
	last := make(map[string]int)

	machine.write("vda", 0, 16*regionSize, 1)
	machine.write("vdb", 0, regionSize, 2)

	for round, name := range strings.Split("ABAABCADECBAD", "") {
		machine.connectMedium(name)
		machine.write("vda", round*regionSize+block, block, byte(10+round))

		previous, found := last[name]
		if found {
			got := machine.capture(kindIncremental)
			if want := fmt.Sprintf("read=%d", round-previous+metadataFiles); got != want {
				t.Fatalf("round %d on %s: %s, want %s", round, name, got, want)
			}
		} else {
			machine.capture(kindFull)
		}

		last[name] = round
		if current := machine.checkpoints(); len(current) != len(last) {
			t.Fatalf("round %d has %v, want one checkpoint per medium", round, current)
		}

		if round == 3 {
			machine.invoke("consolidate")
			machine.command("virsh", "destroy", machine.name, "--graceful")
			machine.command("virsh", "start", machine.name)
		}

		machine.restoreLatest()
		machine.disconnect(name)
	}
}

func TestUnavailableMedium(t *testing.T) {
	t.Parallel()
	machine := newRotationLab(t, "AB")
	machine.connectMedium("A")
	machine.write("vda", 0, regionSize, 1)
	machine.capture(kindFull)
	before := machine.checkpoints()
	machine.disconnect("A")

	diagnostics, err := machine.process(program(), backupCommand, configFlag, machine.file).CombinedOutput()
	if err == nil || isSystem() && !strings.Contains(string(diagnostics), "not a mount point") {
		t.Fatalf("unexpected result with no drive: %v %s", err, diagnostics)
	}

	machine.ids = machine.ids[:1]
	machine.configureRotation()
	machine.connectMedium("B")

	for _, command := range []string{backupCommand, "consolidate", config.Verify, "snapshots"} {
		output, runErr := machine.process(program(), command, configFlag, machine.file).CombinedOutput()
		if runErr == nil || !strings.Contains(string(output), "unauthorized") {
			t.Fatalf("unexpected %s result: %v %s", command, runErr, output)
		}
	}

	machine.disconnect("B")
	machine.connectMedium("A")
	checkPreview(t, machine.invoke(backupCommand, "-dry-run"), kindIncremental, machine.ids[0])

	if !slices.Equal(machine.checkpoints(), before) {
		t.Fatal("unavailable media or preview altered the checkpoint")
	}

	machine.write("vda", block, block, 2)
	machine.capture(kindIncremental)
	machine.invoke(config.Verify)
	machine.restoreLatest()
}

// B is between A and C. Removing it must preserve the changes that only A still needs.
func TestRetireMedium(t *testing.T) {
	t.Parallel()
	machine := newRotationLab(t, "ABC")

	for index, name := range []string{"A", "B", "C"} {
		machine.connectMedium(name)
		machine.write("vda", index*regionSize, block, byte(1+index))
		machine.capture(kindFull)
		machine.disconnect(name)
	}

	before := machine.checkpoints()
	previous := machine.ids
	machine.ids = []string{previous[0], previous[2]}
	machine.configureRotation(previous[1])
	machine.connectMedium("C")
	checkPreview(t, machine.invoke(backupCommand, "-dry-run"), kindIncremental, previous[1])

	if !slices.Equal(machine.checkpoints(), before) {
		t.Fatal("preview retired a checkpoint")
	}

	machine.write("vdb", 0, block, 9)
	machine.capture(kindIncremental)
	machine.disconnect("C")

	if remaining := machine.checkpoints(); len(remaining) != 2 ||
		strings.Contains(strings.Join(remaining, " "), previous[1]) {
		t.Fatalf("unexpected checkpoints after retirement: %v", remaining)
	}

	machine.connectMedium("A")
	machine.capture(kindIncremental)
	machine.restoreLatest()
	machine.disconnect("A")

	machine.ids = previous
	machine.configureRotation()
	machine.connectMedium("B")
	checkPreview(t, machine.invoke(backupCommand, "-dry-run"), kindFull)
	machine.capture(kindFull)
	machine.restoreLatest()
}

// Lose access to the authorized directory between the start of capture and the upload.
// Neither the failed backup nor its planned retirement can consume a checkpoint.
func TestRotationFailure(t *testing.T) {
	t.Parallel()
	machine := newRotationLab(t, "AB")
	machine.connectMedium("A")
	machine.write("vda", 0, 3*regionSize, 1)
	machine.capture(kindFull)
	machine.disconnect("A")
	machine.connectMedium("B")
	machine.write("vda", block, block, 2)
	machine.capture(kindFull)
	machine.disconnect("B")
	machine.connectMedium("A")
	machine.write("vda", regionSize, block, 3)
	before := machine.checkpoints()

	machine.setEnvironment("RESTIC_REPOSITORY", machine.slot)
	medium, err := machine.repository.Pin(t.Context(), machine.mount, machine.ids)
	check(t, err)
	machine.repository.UseMedium(&medium)
	backup := machine.backup()
	backup.RepositoryID = medium.ID
	backup.Retire = machine.ids[1:]
	interrupted := false
	backup.Hypervisor = writingHypervisor{Hypervisor: machine.client, write: func() {
		machine.write("vda", 2*regionSize, block, 4)
		check(t, medium.Close())

		interrupted = true
	}}

	_, err = backup.Run(t.Context(), machine.request())
	if !interrupted || err == nil || !slices.Equal(before, machine.checkpoints()) {
		t.Fatalf("failure changed the rotation: %v, %v", err, machine.checkpoints())
	}

	for _, name := range []string{"A", "B"} {
		if name == "B" {
			machine.connectMedium(name)
		}

		machine.capture(kindIncremental)
		machine.restoreLatest()
		machine.disconnect(name)
	}
}

func TestRotationPowerLoss(t *testing.T) {
	t.Parallel()

	machine := newRotationLab(t, "AB")
	for _, name := range []string{"A", "B"} {
		machine.connectMedium(name)
		machine.write("vda", 0, block, 1)
		machine.capture(kindFull)
		machine.disconnect(name)
	}

	machine.killQEMU()
	machine.command("virsh", "start", machine.name)

	for index, name := range []string{"B", "B", "A", "B", "A"} {
		machine.connectMedium(name)
		machine.write("vda", index*regionSize, block, byte(2+index))

		if index == 0 || index == 2 {
			machine.capture(kindFull)
		} else {
			machine.capture(kindIncremental)
		}

		machine.restoreLatest()
		machine.disconnect(name)
	}

	if remaining := machine.checkpoints(); len(remaining) != 2 {
		t.Fatalf("unreconciled checkpoints after recovery: %v", remaining)
	}
}
