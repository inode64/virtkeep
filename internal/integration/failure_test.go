//go:build integration

package integration_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/restic"
)

var errInjected = errors.New("injected failure")

type failingRepository struct {
	job.Repository

	backup func(ctx context.Context, request restic.BackupRequest) (restic.Summary, error)
}

func (r failingRepository) Backup(ctx context.Context, request restic.BackupRequest) (restic.Summary, error) {
	return r.backup(ctx, request)
}

// forgetfulHypervisor fails to delete checkpoints, as if the process had been killed before that step.
type forgetfulHypervisor struct{ job.Hypervisor }

func (forgetfulHypervisor) DiscardCheckpoint(context.Context, hypervisor.Domain, string) error {
	return errInjected
}

type failedMerge struct{ job.Hypervisor }

func (failedMerge) DeleteCheckpoint(context.Context, hypervisor.Domain, string) error {
	return errInjected
}

func prepared(t *testing.T) (*lab, *job.Backup) {
	t.Helper()

	machine := newLab(t)
	backup := machine.backup()

	machine.write("vda", 0, 4*regionSize, 1)

	if result := machine.run(backup); !result.Full {
		t.Fatal("the first backup must be full")
	}

	machine.write("vda", regionSize, block, 2)

	return machine, backup
}

func requireIncremental(machine *lab, backup *job.Backup, regions int) {
	machine.t.Helper()

	result := machine.run(backup)
	if result.Full || result.Read != regions+metadataFiles {
		machine.t.Errorf("result = %+v, want an incremental of %d regions", result, regions)
	}

	machine.verify(machine.t, result.SnapshotID, machine.digests())

	if got := machine.checkpoints(); len(got) != 1 {
		machine.t.Errorf("checkpoints = %v, want one", got)
	}
}

func TestFailedUploadLosesNoChanges(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	failing := *backup
	failing.Repository = failingRepository{
		Repository: machine.repository,
		backup: func(context.Context, restic.BackupRequest) (restic.Summary, error) {
			return restic.Summary{}, errInjected
		},
	}

	_, err := failing.Run(t.Context(), machine.request())
	if !errors.Is(err, errInjected) {
		t.Fatalf("error = %v, want the injected one", err)
	}

	machine.write("vda", 3*regionSize, block, 3)
	requireIncremental(machine, backup, 2)
}

// TestIgnoredParentForcesFull makes Restic read everything. The attempt must fail instead of storing zeros.
func TestIgnoredParentForcesFull(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)

	var log strings.Builder

	ignoring := *backup
	ignoring.Logger = slog.New(slog.NewTextHandler(&log, nil))
	ignoring.Repository = failingRepository{
		Repository: machine.repository,
		backup: func(ctx context.Context, request restic.BackupRequest) (restic.Summary, error) {
			request.Parent = ""

			return machine.repository.Backup(ctx, request)
		},
	}

	requireFull(machine, &ignoring)

	run := strings.TrimPrefix(machine.checkpoints()[0], hypervisor.CheckpointPrefix)
	records := 0

	for line := range strings.Lines(log.String()) {
		if !strings.Contains(line, "full=true") && !strings.Contains(line, "the backup is stored") {
			continue
		}

		records++

		if strings.Count(line, " run=") != 1 || !strings.Contains(line, " run="+run+" ") {
			t.Errorf("the replacement should log run %s: %s", run, line)
		}
	}

	if records != 2 {
		t.Errorf("found %d log entries for the full backup, want 2", records)
	}

	snapshots, err := machine.repository.Snapshots(t.Context(), "virtkeep")
	check(t, err)

	if len(snapshots) != 2 {
		t.Errorf("snapshots = %d, want only the two valid ones", len(snapshots))
	}

	machine.write("vda", regionSize, block, 3)
	requireIncremental(machine, backup, 1)
}

// requireFull checks that the backup is right although it cannot continue the previous one.
func requireFull(machine *lab, backup *job.Backup) {
	machine.t.Helper()

	result := machine.run(backup)
	if !result.Full {
		machine.t.Errorf("result = %+v, want a full one", result)
	}

	machine.verify(machine.t, result.SnapshotID, machine.digests())

	if got := machine.checkpoints(); len(got) != 1 {
		machine.t.Errorf("checkpoints = %v, want one", got)
	}
}

// TestDamagedParent loses a file of the repository, and the administrator repairs it as the manual of restic says.
func TestDamagedParent(t *testing.T) {
	t.Parallel()

	const largest, everything, index = "ls -S $PWD/*/* | head -n 1", "echo $PWD", "index"

	for name, test := range map[string]struct {
		lost    string
		repairs []string
	}{
		"lost regions":      {largest, []string{index}},
		"shortened regions": {largest, []string{index, "snapshots --forget"}},
		"lost everything":   {everything, []string{index}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			machine, _ := prepared(t)
			// The largest file will be the one with these regions, and the next backup only replaces one of them.
			machine.setEnvironment("RESTIC_COMPRESSION", "off")

			backup := machine.backup()

			machine.write("vda", 0, 4*regionSize, 3)
			requireIncremental(machine, backup, 4)

			lost := machine.command("sh", "-c", `cd "$RESTIC_REPOSITORY/data" && `+test.lost)

			machine.write("vda", regionSize, block, 4)
			requireIncremental(machine, backup, 1)

			// Without its cache, restic cannot find there what it has lost.
			machine.command("rm", "-rf", strings.TrimSpace(lost), filepath.Join(machine.directory, "cache", "restic"))

			for _, repair := range test.repairs {
				machine.command("restic", append([]string{"-q", "repair"}, strings.Fields(repair)...)...)
			}

			machine.write("vda", regionSize, block, 5)
			requireFull(machine, backup)
			machine.write("vda", 2*regionSize, block, 6)
			requireIncremental(machine, backup, 1)
		})
	}
}

func TestKilledBeforeConfirming(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	killed := *backup
	killed.Hypervisor = forgetfulHypervisor{Hypervisor: machine.client}
	machine.run(&killed)

	if got := machine.checkpoints(); len(got) != 2 {
		t.Fatalf("checkpoints = %v, want both", got)
	}

	machine.write("vda", 2*regionSize, block, 3)
	requireIncremental(machine, backup, 1)
}

// TestKilledDuringTheCapture leaves a job running and another one that libvirt starts as soon as the first one ends.
func TestKilledDuringTheCapture(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)

	domain, err := machine.client.Domain(t.Context(), machine.name)
	check(t, err)

	work := filepath.Join(backup.Directory, domain.UUID.String())
	order := hypervisor.BackupRequest{
		Socket: work + "/nbd/nbd.sock", ScratchDirectory: work + "/scratch",
		Checkpoint: hypervisor.CheckpointPrefix + "interrupted", Incremental: machine.checkpoints()[0],
	}
	check(t, machine.client.BeginBackup(t.Context(), domain, order))

	var waiting sync.WaitGroup

	other := machine.dial()
	order.Checkpoint += "-again"

	waiting.Go(func() {
		beginErr := other.BeginBackup(t.Context(), domain, order)
		if beginErr != nil {
			t.Errorf("the second job did not wait for the first one: %v", beginErr)
		}
	})
	defer waiting.Wait()

	machine.write("vda", 2*regionSize, block, 3)
	requireIncremental(machine, backup, 2)
}

func TestUnavailableRepositoryTouchesNothing(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	before := machine.checkpoints()
	offline := *backup
	offline.Repository = restic.New("restic", append(machine.environment, "RESTIC_REPOSITORY=/nonexistent"))

	_, err := offline.Run(t.Context(), machine.request())
	if err == nil {
		t.Fatal("the backup succeeded without a repository")
	}

	if got := machine.checkpoints(); !slices.Equal(got, before) {
		t.Errorf("checkpoints = %v, want %v", got, before)
	}

	requireIncremental(machine, backup, 1)
}

func TestKilledQEMUForcesFull(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	machine.killQEMU()
	machine.command("virsh", "start", machine.name)

	result := machine.run(backup)
	if !result.Full {
		t.Error("the backup after losing the bitmap must be full")
	}

	machine.verify(t, result.SnapshotID, machine.digests())
	machine.write("vda", 2*regionSize, block, 3)
	requireIncremental(machine, backup, 1)
}

func TestCleanRestartKeepsTheSeries(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	machine.command("virsh", "destroy", machine.name, "--graceful")

	_, err := backup.Run(t.Context(), machine.request())
	if !errors.Is(err, hypervisor.ErrInactive) {
		t.Errorf("error = %v, want ErrInactive", err)
	}

	machine.command("virsh", "start", machine.name)
	requireIncremental(machine, backup, 1)
}

func TestForeignCheckpointSurvives(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	machine.command("virsh", "checkpoint-create-as", machine.name, "other")
	machine.write("vda", 2*regionSize, block, 3)

	result := machine.run(backup)
	if result.Full || result.Read != 2+metadataFiles {
		t.Errorf("result = %+v, want an incremental of 2 regions", result)
	}

	machine.verify(t, result.SnapshotID, machine.digests())

	if got := machine.checkpoints(); !slices.Contains(got, "other") || len(got) != 2 {
		t.Errorf("checkpoints = %v, want the foreign one and ours", got)
	}
}

func TestConcurrentRunIsRefused(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	first := *backup
	first.Hypervisor = writingHypervisor{Hypervisor: machine.client, write: func() {
		_, err := backup.Run(t.Context(), machine.request())
		if !errors.Is(err, job.ErrBusy) {
			t.Errorf("error = %v, want ErrBusy", err)
		}
	}}

	machine.run(&first)
}

func TestResizedDiskForcesFull(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	output := machine.command("sh", "-c", "virsh blockresize "+machine.name+" vda 80M 2>&1 || true")

	if strings.Contains(output, "error") {
		t.Skipf("libvirt refuses to resize a disk with checkpoints: %s", strings.TrimSpace(output))
	}

	machine.disks["vda"] = append(machine.disks["vda"], make([]byte, 16<<20)...)

	result := machine.run(backup)
	if !result.Full {
		t.Error("the backup after resizing a disk must be full")
	}

	machine.verify(t, result.SnapshotID, machine.digests())
}

// TestPausedDomain backs up a powered-off machine by starting it without running its processors.
func TestPausedDomain(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	machine.command("virsh", "destroy", machine.name, "--graceful")
	machine.command("virsh", "start", machine.name, "--paused")
	requireIncremental(machine, backup, 1)

	machine.command("virsh", "destroy", machine.name, "--graceful")
	machine.command("virsh", "start", machine.name)
	machine.write("vda", 2*regionSize, block, 5)
	requireIncremental(machine, backup, 1)
}

func (l *lab) redefineChild(pattern, replacement string) string {
	l.t.Helper()

	child := hypervisor.CheckpointPrefix + "interrupted"
	l.command("virsh", "checkpoint-create-as", l.name, child)
	description := l.command("virsh", "checkpoint-dumpxml", l.name, child)
	modified := regexp.MustCompile(pattern).ReplaceAllString(description, replacement)
	path := filepath.Join(l.directory, "child.xml")
	check(l.t, os.WriteFile(path, []byte(modified), 0o600))
	l.command("virsh", "checkpoint-create", l.name, path, "--redefine")

	return child
}

func TestDisconnectedCheckpoints(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	machine.redefineChild(`(?s)<parent>.*?</parent>`, "")
	machine.write("vda", 2*regionSize, block, 8)
	checkFailedFull(t, machine, backup)
	requireFull(machine, backup)
}

func TestCheckpointClockRollback(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	parent := machine.checkpoints()[0]
	child := machine.redefineChild(`<creationTime>\d+</creationTime>`, "<creationTime>1</creationTime>")

	domain, err := machine.client.Domain(t.Context(), machine.name)
	check(t, err)

	got, linked, err := machine.client.Checkpoints(t.Context(), domain)
	check(t, err)

	if !linked || !slices.Equal(got, []string{parent, child}) {
		t.Errorf("checkpoints = %v, want the parent before its child", got)
	}

	machine.write("vda", 2*regionSize, block, 8)
	requireIncremental(machine, backup, 2)
}

// TestInterruptedCheckpointWithoutBitmap loses the bitmap of one disk while the other can still use the old parent.
func TestInterruptedCheckpointWithoutBitmap(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	checkpoint := hypervisor.CheckpointPrefix + "interrupted"
	machine.command("virsh", "checkpoint-create-as", machine.name, checkpoint)
	machine.write("vda", 2*regionSize, block, 8)
	machine.reformat("vdb", "raw")

	checkFailedFull(t, machine, backup)

	requireFull(machine, backup)
}

// A failed merge leaves both the previous checkpoint and the new one until the FULL is verified.
func TestFullAfterFailedMerge(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	parent := machine.checkpoints()[0]
	domain, err := machine.client.Domain(t.Context(), machine.name)
	check(t, err)

	backup.Hypervisor = failedMerge{Hypervisor: machine.client}
	backup.Repository = failingRepository{
		Repository: machine.repository,
		backup: func(ctx context.Context, request restic.BackupRequest) (restic.Summary, error) {
			if request.Parent != "" {
				// Forcing Restic to read unchanged regions makes the incremental fail after BeginBackup.
				request.Parent = ""
			} else {
				got, _, listErr := machine.client.Checkpoints(ctx, domain)
				check(t, listErr)

				if len(got) != 3 || !slices.Contains(got, parent) {
					t.Errorf("checkpoints during the full backup = %v, want all three", got)
				}
			}

			return machine.repository.Backup(ctx, request)
		},
	}

	requireFull(machine, backup)
}

type brokenParent struct{ job.Hypervisor }

func (h brokenParent) BeginBackup(ctx context.Context, domain hypervisor.Domain, order hypervisor.BackupRequest) error {
	if order.Incremental != "" {
		return hypervisor.ErrBrokenCheckpoint
	}

	return h.Hypervisor.BeginBackup(ctx, domain, order)
}

func TestBrokenParentSurvivesFailedFull(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	backup.Hypervisor = brokenParent{Hypervisor: machine.client}
	checkFailedFull(t, machine, backup)
}

func TestRegionSizeChangeSurvivesFailedFull(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	backup.RegionSize *= 2
	checkFailedFull(t, machine, backup)
}

func checkFailedFull(t *testing.T, machine *lab, backup *job.Backup) {
	t.Helper()

	before := machine.checkpoints()
	failing := *backup
	failing.Repository = failingRepository{
		Repository: machine.repository,
		backup: func(_ context.Context, request restic.BackupRequest) (restic.Summary, error) {
			if request.Parent != "" {
				t.Errorf("the backup used the parent %s", request.Parent)
			}

			return restic.Summary{}, errInjected
		},
	}

	_, err := failing.Run(t.Context(), machine.request())
	if !errors.Is(err, errInjected) {
		t.Fatalf("error = %v, want the injected one", err)
	}

	if got := machine.checkpoints(); !slices.Equal(got, before) {
		t.Fatalf("checkpoints after the failed full backup = %v, want %v", got, before)
	}
}
