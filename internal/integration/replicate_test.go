//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/restic"
)

const (
	copyName     = "usb"
	copyPassword = "different"
)

// TestReplication copies the backups to a repository while another one is not available, and recovers a disk from the
// copy when the main repository is lost.
func TestReplication(t *testing.T) {
	t.Parallel()

	machine := newConfiguredLab(t)
	secondary := machine.addSecondaries()
	machine.setEnvironment("RESTIC_FROM_REPOSITORY_FILE", filepath.Join(machine.directory, "stale"))
	machine.setEnvironment("RESTIC_FROM_PASSWORD", "obsolete")

	machine.write("vda", 0, block, 1)

	first := machine.backUp(kindFull)
	digests := machine.digests()

	machine.write("vda", regionSize, block, 2)
	machine.replicate(first, machine.backUp(kindIncremental))
	machine.replicate()

	if points := machine.onCopy("snapshots"); strings.Count(points, " complete") != 2 ||
		strings.Count(points, " "+kindIncremental+" ") != 1 {
		t.Fatalf("the copies are:\n%s", points)
	}

	machine.onCopy("verify", machine.name)
	check(t, os.Rename(machine.repository, machine.repository+".lost"))

	repository := restic.New("restic", append(slices.Clone(machine.environment),
		"RESTIC_REPOSITORY="+secondary, "RESTIC_PASSWORD="+copyPassword))

	snapshots, err := repository.Snapshots(t.Context(), "virtkeep")
	check(t, err)

	path := filepath.Join(t.TempDir(), "vda.raw")
	machine.onCopy("restore", "-disk", "vda", snapshots[0].ID, path)

	if fileDigest(t, path) != digests["vda"] {
		t.Error("the disk restored from the copy differs")
	}

	check(t, os.Rename(machine.repository+".lost", machine.repository))

	// The retention deletes the first backup there, which must not be copied again.
	if deleted := machine.onCopy("consolidate", machine.name); !strings.Contains(deleted, snapshots[0].ID) {
		t.Errorf("the retention deleted:\n%s", deleted)
	}

	machine.replicate()
	machine.replicate(machine.backUp(kindIncremental))
}

// addSecondaries configures a new repository, which it returns, and another one that does not exist.
func (l *configuredLab) addSecondaries() string {
	l.t.Helper()

	repository, password := filepath.Join(l.directory, copyName), filepath.Join(l.directory, "copy-password")

	check(l.t, os.WriteFile(password, []byte(copyPassword), 0o600))
	l.command("restic", "init", "-q", "--repo", repository, "--password-file", password,
		"--from-repo", l.repository, "--from-password-file", l.password, "--copy-chunker-params")
	l.configure()

	check(l.t, os.WriteFile(l.file, fmt.Appendf(readFile(l.t, l.file), `
retention: {last: 1}
secondaries:
  gone: {repository: %s}
  %s: {repository: %s, password_file: %s}
`, filepath.Join(l.directory, "gone"), copyName, repository, password), 0o600))

	return repository
}

// onCopy runs a command of the program on the secondary repository.
func (l *configuredLab) onCopy(name string, arguments ...string) string {
	l.t.Helper()

	return l.command(l.binary, slices.Concat([]string{name, configFlag, l.file, "-secondary", copyName}, arguments)...)
}

// replicate checks which backups are copied, and that only the repository that does not exist fails.
func (l *configuredLab) replicate(want ...string) {
	l.t.Helper()

	var diagnostics strings.Builder

	process := l.process(l.binary, "replicate", configFlag, l.file)
	process.Stderr = &diagnostics

	output, err := process.Output()
	if err == nil || !strings.Contains(diagnostics.String(), "secondary gone") ||
		strings.Contains(diagnostics.String(), "secondary "+copyName) {
		l.t.Errorf("replicate: %v\n%s", err, diagnostics.String())
	}

	if strings.Count(string(output), copyName) != len(want) {
		l.t.Errorf("it copied:\n%swant %q", output, want)
	}

	for _, snapshot := range want {
		if !strings.Contains(string(output), snapshot) {
			l.t.Errorf("it did not copy %s:\n%s", snapshot, output)
		}
	}
}

func TestConsolidateBeforeReplication(t *testing.T) {
	t.Parallel()

	machine := newConfiguredLab(t)
	machine.addSecondaries()
	first := machine.backUp(kindFull)
	second := machine.backUp(kindIncremental)
	arguments := []string{"consolidate", configFlag, machine.file, "-prune=false"}

	output, err := machine.process(machine.binary, arguments...).CombinedOutput()
	if err == nil || !strings.Contains(string(output), "secondary gone") {
		t.Fatalf("consolidation with an unavailable secondary: %v\n%s", err, output)
	}

	// One secondary has both backups, the other is now reachable but still empty.
	machine.replicate(first, second)

	original := readFile(t, machine.file)
	offline := strings.Replace(string(original), "gone: {", "gone: {protect_pending: false, ", 1)
	check(t, os.WriteFile(machine.file, []byte(offline), 0o600))

	dryRun := []string{"-dry-run"}
	preview := machine.command(machine.binary, slices.Concat(arguments, dryRun)...)

	if !strings.Contains(preview, first) {
		t.Errorf("offline retention: %s", preview)
	}

	check(t, os.WriteFile(machine.file, original, 0o600))
	machine.command("restic", "init", "-q", "--repo", filepath.Join(machine.directory, "gone"),
		"--password-file", machine.password)

	for _, extra := range [][]string{dryRun, nil} {
		deleted := machine.command(machine.binary, slices.Concat(arguments, extra)...)
		if strings.Contains(deleted, first) {
			t.Fatalf("a pending snapshot would be deleted:\n%s", deleted)
		}
	}

	copied := machine.command(machine.binary, "replicate", configFlag, machine.file)
	if !strings.Contains(copied, first) || !strings.Contains(copied, second) {
		t.Fatalf("replicated:\n%s", copied)
	}

	deleted := machine.command(machine.binary, arguments...)
	if !strings.Contains(deleted, first) || strings.Contains(deleted, second) {
		t.Errorf("after replication, deleted:\n%s", deleted)
	}
}
