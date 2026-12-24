//go:build integration

package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/restic"
	"github.com/inode64/virtkeep/internal/retention"
)

// TestClockRollback puts the first snapshot ahead of both the clock and its files, without changing the host clock.
func TestClockRollback(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	backup := machine.backup()
	first := *backup
	first.Repository = failingRepository{
		Repository: machine.repository,
		backup: func(ctx context.Context, request restic.BackupRequest) (restic.Summary, error) {
			request.Time = time.Now().Add(5 * time.Minute)

			return machine.repository.Backup(ctx, request)
		},
	}

	machine.write("vda", 0, 3*regionSize, 1)
	previous := machine.run(&first)

	for index, mode := range []job.Staging{job.StagingNever, job.StagingAlways} {
		backup.Staging = mode

		machine.write("vda", regionSize, block, byte(2+index))

		current := machine.run(backup)
		if current.Full {
			t.Fatal("expected to continue the previous backup")
		}

		machine.verify(t, current.SnapshotID, machine.digests())

		points, err := catalog.Points(t.Context(), machine.repository)
		check(t, err)
		last, err := catalog.Find(points, machine.name, time.Time{})
		check(t, err)

		var policy retention.Policy

		policy.Last = 1
		excess := policy.Excess(points, time.UTC)
		status := catalog.Check(points, catalog.Everything(points, time.Hour), time.Now())

		if len(status) != 1 || len(excess) != index+1 {
			t.Fatalf("unexpected status or retention: %v, %v", status, excess)
		}

		if last.Snapshot != current.SnapshotID || status[0].Snapshot != current.SnapshotID ||
			excess[0].Snapshot != previous.SnapshotID || !last.Time.After(points[len(points)-2].Time) {
			t.Errorf(
				"%s: last = %s, expected %s, deleting %s",
				mode,
				last.Snapshot,
				current.SnapshotID,
				excess[0].Snapshot,
			)
		}

		previous = current
	}
}
