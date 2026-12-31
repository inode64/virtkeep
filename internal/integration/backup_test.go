//go:build integration

package integration_test

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
)

const metadataFiles = 2

// writingHypervisor writes to the disks right after the backup starts, before anything is read.
type writingHypervisor struct {
	job.Hypervisor

	write func()
}

func (h writingHypervisor) BeginBackup(
	ctx context.Context, domain hypervisor.Domain, request hypervisor.BackupRequest,
) error {
	err := h.Hypervisor.BeginBackup(ctx, domain, request)
	if err == nil {
		h.write()
	}

	return err
}

// TestContinuousBackups checks that every snapshot of a series is the exact content at the instant of its backup.
//
//nolint:tparallel // The group of restores has to end before the test deletes the snapshots.
func TestContinuousBackups(t *testing.T) {
	t.Parallel()

	const incrementals = 30

	machine := newLab(t)
	backup := machine.backup()

	machine.write("vda", 0, 9*regionSize, 1)
	machine.write("vdb", 20*regionSize, regionSize, 2)

	snapshots := make([]string, 0, incrementals+1)
	expected := make([]map[string]digest, 0, incrementals+1)

	for round := range incrementals + 1 {
		pattern := byte(10 + round)
		machine.write("vda", (round*7%60)*regionSize+block, block, pattern)
		machine.write("vdb", (round*11%60)*regionSize, 2*regionSize, pattern)

		if round%5 == 4 {
			machine.discard("vda", (round%9)*regionSize, regionSize)
		}

		expected = append(expected, machine.digests())
		backup.Hypervisor = writingHypervisor{Hypervisor: machine.client, write: func() {
			machine.write("vda", (round*7%60)*regionSize+2*block, block, pattern+100)
			machine.write("vdb", 40*regionSize+round*block, block, pattern+100)
		}}

		result := machine.run(backup)
		if result.Full != (round == 0) {
			t.Fatalf("round %d: full = %v", round, result.Full)
		}

		snapshots = append(snapshots, result.SnapshotID)
	}

	if got := machine.checkpoints(); len(got) != 1 {
		t.Errorf("checkpoints after the series = %v, want one", got)
	}

	// The restores do not depend on each other, and the captured disks do not change any more.
	t.Run("restore", func(t *testing.T) {
		for _, round := range []int{0, 1, 5, 17, incrementals} {
			t.Run(strconv.Itoa(round), func(t *testing.T) {
				t.Parallel()
				machine.verify(t, snapshots[round], expected[round])
			})
		}
	})

	// Removing the other snapshots must not affect the one that remains.
	const survivor = 17

	check(t, machine.repository.Forget(t.Context(), slices.Delete(slices.Clone(snapshots), survivor, survivor+1)...))
	machine.command("restic", "prune", "-q")
	machine.command("restic", "check", "-q", "--read-data")
	machine.verify(t, snapshots[survivor], expected[survivor])
}

func TestConflictingDomainTag(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	backup := machine.backup()

	machine.write("vda", 0, regionSize, 1)
	first := machine.run(backup)
	machine.command("restic", "tag", "--add", "vm=other", first.SnapshotID)
	machine.write("vdb", 0, block, 2)

	result := machine.run(backup)
	if !result.Full {
		t.Error("continued from a snapshot with conflicting VM identities")
	}

	machine.verify(t, result.SnapshotID, machine.digests())
}

func TestIncrementalWithoutChangesReadsNoRegions(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	backup := machine.backup()

	machine.write("vda", 0, 4*regionSize, 1)
	machine.run(backup)

	result := machine.run(backup)
	if result.Full || result.Read != metadataFiles || result.Files != 4+metadataFiles {
		t.Fatalf("result = %+v, want an incremental that only reads the metadata", result)
	}

	machine.verify(t, result.SnapshotID, machine.digests())
}
