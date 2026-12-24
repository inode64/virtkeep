//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/restic"
)

// TestStagedChanges checks that a slow repository does not hold the machine: when the upload begins, the job has ended.
func TestStagedChanges(t *testing.T) {
	t.Parallel()

	const slowUpload = 5 * time.Second

	machine, backup := prepared(t)
	backup.Staging = job.StagingAlways
	expected := machine.digests()

	domain, err := machine.client.Domain(t.Context(), machine.name)
	check(t, err)

	fail := true
	write := func() { machine.write("vda", regionSize, block, 7) }
	staged := *backup
	staged.Repository = failingRepository{
		Repository: machine.repository,
		backup: func(ctx context.Context, request restic.BackupRequest) (restic.Summary, error) {
			active, activeErr := machine.client.ActiveBackup(ctx, domain)
			if activeErr != nil || active != "" {
				t.Errorf("the job is still open during the upload: %q, %v", active, activeErr)
			}

			if fail {
				return restic.Summary{}, errInjected
			}

			// It must not reach the snapshot that is being uploaded.
			write()
			time.Sleep(slowUpload)

			return machine.repository.Backup(ctx, request)
		},
	}

	_, err = staged.Run(t.Context(), machine.request())
	if !errors.Is(err, errInjected) {
		t.Fatalf("error = %v, want the injected one", err)
	}

	fail = false
	started := time.Now()
	result := machine.run(&staged)

	if result.Full || result.Read != 1+metadataFiles {
		t.Errorf("result = %+v, want an incremental of one region", result)
	}

	machine.verify(t, result.SnapshotID, expected)

	machine.requireBefore(result, started.Add(slowUpload))
	requireIncremental(machine, backup, 1)

	entries, err := os.ReadDir(backup.Directory + "/" + domain.UUID.String())
	check(t, err)

	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "staging") {
			t.Errorf("%s was left behind", entry.Name())
		}
	}
}

// requireBefore checks that the time of a snapshot is the one of its content, however long the upload takes.
func (l *lab) requireBefore(result job.Result, limit time.Time) {
	l.t.Helper()

	snapshots, err := l.repository.Snapshots(l.t.Context(), "run="+result.Run.String())
	check(l.t, err)

	if len(snapshots) != 1 || snapshots[0].Time.After(limit) {
		l.t.Errorf("the snapshot is later than %v: %+v", limit, snapshots)
	}
}
