//go:build integration

package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestConsolidation deletes backups with the real program, from a computer that has only the repository. What is left
// must be complete and the series must go on.
func TestConsolidation(t *testing.T) {
	t.Parallel()

	const backups = 4

	binary := buildCommand(t)
	machine, backup := prepared(t)
	digests := machine.digests()

	for round := range backups - 1 {
		machine.write("vda", round*2*regionSize, block, byte(30+round))
		machine.run(backup)

		digests = machine.digests()
	}

	partial := machine.partialSnapshot()
	path := filepath.Join(machine.directory, "retention.yaml")
	check(t, os.WriteFile(path, []byte("libvirt: {socket: /nonexistent}\nretention: {last: 2}\n"), 0o600))

	simulated := machine.command(binary, "consolidate", "-config", path, "-dry-run")
	if !strings.Contains(simulated, partial) || strings.Count(simulated, "\n") != backups {
		t.Errorf("it would delete:\n%s", simulated)
	}

	deleted := machine.command(binary, "consolidate", "-config", path)
	if deleted != simulated {
		t.Errorf("deleted:\n%s\nbut the simulation said:\n%s", deleted, simulated)
	}

	machine.command("restic", "check", "--read-data")

	snapshots, err := machine.repository.Snapshots(t.Context(), "virtkeep")
	check(t, err)

	if len(snapshots) != 2 {
		t.Fatalf("%d snapshots are left, want 2", len(snapshots))
	}

	machine.verify(t, snapshots[1].ID, digests)
	machine.write("vda", 0, block, 50)
	requireIncremental(machine, backup, 1)
}

// partialSnapshot stores a snapshot that announces more files than it has, and returns its identifier.
func (l *lab) partialSnapshot() string {
	l.t.Helper()

	snapshots, err := l.repository.Snapshots(l.t.Context(), "virtkeep")
	check(l.t, err)

	last := snapshots[len(snapshots)-1]
	directory := l.t.TempDir()
	check(l.t, os.WriteFile(filepath.Join(directory, "file"), []byte("data"), 0o600))

	l.command("restic", "backup", "--host", last.Host, "--tag", strings.Join(last.Tags, ","), directory)

	snapshots, err = l.repository.Snapshots(l.t.Context(), "virtkeep")
	check(l.t, err)

	return snapshots[len(snapshots)-1].ID
}
