//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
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

	var started, captured time.Time

	fail := true
	write := func() { machine.write("vda", regionSize, block, 7) }
	staged := *backup
	staged.Hypervisor = writingHypervisor{Hypervisor: machine.client, write: func() { started = time.Now() }}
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

			captured = request.Time
			if captured.Before(started) || captured.After(time.Now()) {
				t.Errorf("capture time %v outside the backup job started at %v", captured, started)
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
	result := machine.run(&staged)

	if result.Full || result.Read != 1+metadataFiles {
		t.Errorf("result = %+v, want an incremental of one region", result)
	}

	machine.verify(t, result.SnapshotID, expected)

	machine.requireCaptureTime(result, captured)
	requireIncremental(machine, backup, 1)

	requireNoStagingFiles(t, backup.Directory+"/"+domain.UUID.String())
}

// TestStagedEmptyState stores a state file without content through the local copy, as without it.
func TestStagedEmptyState(t *testing.T) {
	t.Parallel()

	const empty = "tpm2/empty"

	machine := newLabWith(t, withState())

	domain, err := machine.client.Domain(t.Context(), machine.name)
	check(t, err)
	check(t, os.WriteFile(filepath.Join(domain.TPM, empty), nil, 0o600))

	for _, staging := range []job.Staging{job.StagingNever, job.StagingAlways} {
		backup := machine.backup()
		backup.Staging = staging

		var stored bytes.Buffer

		check(t, machine.repository.Dump(t.Context(), machine.run(backup).SnapshotID, "/meta/tpm/"+empty, &stored))

		if stored.Len() != 0 {
			t.Errorf("%v: the empty file has %d bytes", staging, stored.Len())
		}
	}
}

func requireNoStagingFiles(t *testing.T, directory string) {
	t.Helper()

	entries, err := os.ReadDir(directory)
	check(t, err)

	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "staging") {
			t.Errorf("%s was left behind", entry.Name())
		}
	}
}

// The capture time rounds up to a whole second for Restic. Reconciliation and upload can both take longer.
func (l *lab) requireCaptureTime(result job.Result, captured time.Time) {
	l.t.Helper()

	snapshots, err := l.repository.Snapshots(l.t.Context(), "run="+result.Run.String())
	check(l.t, err)

	if len(snapshots) != 1 {
		l.t.Fatalf("found %d snapshots for the run, want one", len(snapshots))
	}

	delay := snapshots[0].Time.Sub(captured)
	if delay < 0 || delay >= time.Second {
		l.t.Errorf("snapshot time %v does not match the capture at %v", snapshots[0].Time, captured)
	}
}
