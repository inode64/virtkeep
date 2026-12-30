//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/restic"
)

const (
	configFlag    = "-config"
	backupCommand = "backup"
)

// configuredLab runs the program with a file that selects another repository than the environment.
type configuredLab struct {
	*lab

	binary     string
	file       string
	password   string
	repository string
}

func newConfiguredLab(t *testing.T) *configuredLab {
	t.Helper()

	machine := newLab(t)
	configured := &configuredLab{
		lab: machine, binary: program(),
		file:       filepath.Join(machine.directory, "virtkeep.yaml"),
		password:   filepath.Join(machine.directory, "password"),
		repository: filepath.Join(machine.directory, "configured"),
	}

	check(t, os.WriteFile(configured.password, []byte("another"), 0o600))
	machine.command("restic", "init", "-q", "--repo", configured.repository, "--password-file", configured.password)

	return configured
}

// configure lists the machine after another one that does not exist.
func (l *configuredLab) configure(exclude ...string) {
	l.t.Helper()
	check(l.t, os.WriteFile(l.file, fmt.Appendf(nil, `
restic: {repository: %s, password_file: %s}
backup: {directory: %s, region_size: 1MiB, scratch_reserve: 1MiB}
machines:
  - {name: missing}
  - {name: %s, exclude: [%s]}
`, l.repository, l.password, filepath.Join(l.directory, "work"), l.name, strings.Join(exclude, ", ")), 0o600))
}

// backUp checks that only the missing machine fails, and returns the snapshot of the other one.
func (l *configuredLab) backUp(kind string) string {
	l.t.Helper()

	output, err := l.process(l.binary, backupCommand, configFlag, l.file).Output()
	if err == nil {
		l.t.Error("a machine that does not exist was not reported")
	}

	fields := strings.Fields(string(output))
	if len(fields) != 5 || fields[0] != l.name || fields[2] != kind {
		l.t.Fatalf("backup printed %q, want a backup of kind %s", output, kind)
	}

	return fields[1]
}

// TestConfigurationFile runs the program as a scheduler would: without names, and although one of the machines cannot
// be backed up. A raw disk can only be left out.
func TestConfigurationFile(t *testing.T) {
	t.Parallel()

	const rawDisk = "vdc"

	machine := newConfiguredLab(t)
	machine.write("vdb", 5*regionSize, block, 9)

	image := filepath.Join(machine.directory, "raw.img")
	machine.command("qemu-img", "create", "-q", "-f", "raw", image, "16M")
	machine.command("virsh", "attach-disk", machine.name, image, rawDisk, "--live",
		"--driver", "qemu", "--subdriver", "raw", "--targetbus", "virtio")
	machine.configure(rawDisk)

	report, err := machine.process(machine.binary, "doctor", "-config", machine.file).Output()
	if err == nil || !strings.Contains(string(report), "ok   machine "+machine.name+": disks vda, vdb; without") {
		t.Errorf("doctor: %v\n%s", err, report)
	}

	first := machine.backUp(kindFull)
	machine.backUp(kindIncremental)

	machine.configure(rawDisk, "vda")

	narrow := machine.backUp(kindFull)

	repository := restic.New("restic", append(slices.Clone(machine.environment),
		"RESTIC_REPOSITORY="+machine.repository, "RESTIC_PASSWORD=another"))
	requireDisks(t, repository, first, "vda", "vdb")
	requireDisks(t, repository, narrow, "vdb")

	restored := filepath.Join(t.TempDir(), "vdb.raw")
	machine.command(machine.binary, "restore", "-config", machine.file, "-disk", "vdb", first, restored)

	if fileDigest(t, restored) != machine.digests()["vdb"] {
		t.Error("the restored disk differs")
	}

	stray, err := machine.lab.repository.Snapshots(t.Context(), "virtkeep")
	check(t, err)

	if len(stray) != 0 {
		t.Errorf("the repository of the environment received %d snapshots", len(stray))
	}
}

func TestMachineStaging(t *testing.T) {
	t.Parallel()

	machine := newConfiguredLab(t)
	machine.configure()
	data := strings.Replace(string(readFile(t, machine.file)), "exclude:", "staging: always, exclude:", 1)
	check(t, os.WriteFile(machine.file, []byte(data), 0o600))

	for _, step := range []struct {
		want   string
		option []string
		staged bool
	}{
		{kindFull, nil, true},
		{kindIncremental, []string{"-staging", "never"}, false},
		{kindIncremental, nil, true},
	} {
		machine.write("vda", 0, block, 9)

		args := slices.Concat([]string{backupCommand, configFlag, machine.file}, step.option, []string{machine.name})
		output, err := machine.process(machine.binary, args...).CombinedOutput()
		check(t, err)

		if !strings.Contains(string(output), " "+step.want+" ") ||
			strings.Contains(string(output), "the changes are copied") != step.staged {
			t.Errorf("want %s with staging=%t:\n%s", step.want, step.staged, output)
		}

		if !strings.Contains(string(output), fmt.Sprintf("staged=%t temporary_bytes=", step.staged)) ||
			!strings.Contains(string(output), "since_read_start=") || !strings.Contains(string(output), "elapsed=") {
			t.Errorf("missing capture or backup timings:\n%s", output)
		}

		changed := fmt.Sprintf(" changed_bytes=%d ", block)
		if step.want == kindIncremental && !strings.Contains(string(output), changed) ||
			strings.Contains(string(output), " stored_bytes=0 ") {
			t.Errorf("wrong sizes:\n%s", output)
		}
	}
}

// requireDisks checks the disks of a snapshot, and that its manifest says that something was left out.
func requireDisks(t *testing.T, repository *restic.Repository, snapshotID string, want ...string) {
	t.Helper()

	directory := t.TempDir()
	path := filepath.Join(directory, "manifest")
	file, err := os.Create(path) //nolint:gosec // The path is inside the test directory.
	check(t, err)
	check(t, repository.Dump(t.Context(), snapshotID, "/"+manifest.Path, file))
	check(t, file.Close())

	description, err := manifest.Decode(readFile(t, path))
	check(t, err)

	names := make([]string, 0, len(description.Disks))
	for _, disk := range description.Disks {
		names = append(names, disk.Name)
	}

	if !slices.Equal(names, want) || len(description.Omitted) == 0 {
		t.Errorf("the snapshot has %v without %v, want %v", names, description.Omitted, want)
	}
}

func TestDoctorDetectsPrivateParent(t *testing.T) {
	t.Parallel()

	if !isSystem() {
		t.Skip("the system daemon runs QEMU as a different user")
	}

	machine := newLab(t)
	binary := program()
	path := machine.listMachines(machine.name)
	private := filepath.Join(machine.directory, "work")
	check(t, os.Mkdir(private, 0o700))

	output, err := machine.process(binary, "doctor", configFlag, path).CombinedOutput()
	if err == nil || !strings.Contains(string(output), "cannot traverse "+private) {
		t.Errorf("doctor missed the private parent: %v, %s", err, output)
	}
}

// TestDiskSelection changes the set of disks without changing their images.
func TestDiskSelection(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	binary := program()

	machine.write("vda", 0, block, 8)
	machine.write("vdb", 0, block, 9)

	path := machine.listMachines(machine.name + ", include: [vdb]")
	for command, want := range map[string]string{
		"list":   "the configuration does not include it",
		"doctor": "disks vdb; without the disk vda",
	} {
		output := machine.command(binary, command, configFlag, path)
		if !strings.Contains(output, want) {
			t.Errorf("%s did not show the selection: %s", command, output)
		}
	}

	first := machine.loggedBackup(binary, path)
	requireDisks(t, machine.repository, first[1], "vdb")

	machine.write("vdb", block, block, 7)
	path = machine.listMachines(machine.name + ", include: [vda, vdb], exclude: [vda]")

	second := machine.loggedBackup(binary, path)
	if second[2] != kindIncremental {
		t.Fatalf("same selection: %v", second)
	}

	requireDisks(t, machine.repository, second[1], "vdb")
	restored := filepath.Join(t.TempDir(), "vdb.raw")
	machine.command(binary, "restore", configFlag, path, "-disk", "vdb", second[1], restored)

	if fileDigest(t, restored) != machine.digests()["vdb"] {
		t.Error("the selected disk differs after the incremental")
	}

	path = machine.listMachines(machine.name + ", include: [vda]")

	preview := machine.command(binary, backupCommand, configFlag, path, "-dry-run")
	if !strings.Contains(preview, kindFull) {
		t.Errorf("different selection: %s", preview)
	}

	third := machine.loggedBackup(binary, path)
	if third[2] != kindFull {
		t.Fatalf("different selection: %v", third)
	}

	requireDisks(t, machine.repository, third[1], "vda")
}
