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

	steps := []struct {
		staging job.Staging
		full    bool
	}{
		{job.StagingNever, false},
		{job.StagingAlways, false},
		{job.StagingNever, true},
		{job.StagingAlways, true},
	}

	for index, step := range steps {
		backup.Staging = step.staging

		switch index {
		case 2:
			backup.Hypervisor = brokenParent{Hypervisor: machine.client}
		case 3:
			backup.Hypervisor = machine.client
			backup.RegionSize *= 2
		}

		machine.write("vda", regionSize, block, byte(2+index))

		current := machine.run(backup)
		if current.Full != step.full {
			t.Fatalf("step %d: full = %t, want %t", index, current.Full, step.full)
		}

		machine.verify(t, current.SnapshotID, machine.digests())

		machine.requireLatest(index, previous.SnapshotID, current.SnapshotID)
		previous = current
	}
}

func (l *lab) requireLatest(index int, previous, current string) {
	t := l.t
	t.Helper()

	points, err := catalog.Points(t.Context(), l.repository)
	check(t, err)
	last, err := catalog.Find(points, l.name, time.Time{})
	check(t, err)

	var policy retention.Policy

	policy.Last = 1
	excess := policy.Excess(points, time.Now().UTC())
	status := catalog.Check(points, catalog.Everything(points, time.Hour), time.Now())

	if len(status) != 1 || len(excess) != index+1 {
		t.Fatalf("unexpected status or retention: %v, %v", status, excess)
	}

	if last.Snapshot != current || status[0].Snapshot != current ||
		excess[0].Snapshot != previous || !last.Time.After(points[len(points)-2].Time) {
		t.Errorf(
			"step %d: last = %s, expected %s, deleting %s",
			index,
			last.Snapshot,
			current,
			excess[0].Snapshot,
		)
	}
}
