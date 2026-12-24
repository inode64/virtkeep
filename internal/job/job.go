// Package job coordinates the backup of a virtual machine.
package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/capture"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/restic"
)

var (
	errForeignBackup = errors.New("another program is backing up the domain")
	errOccupied      = errors.New("another operation is running on the domain")
	errNoParent      = errors.New("no checkpoint has a usable snapshot")
	errLayoutChanged = errors.New("a disk changed its size since the parent snapshot")
)

const (
	settleLimit = 2 * time.Minute
	settlePause = 200 * time.Millisecond
)

// Hypervisor controls the domain. The implementation is in the hypervisor package.
type Hypervisor interface {
	Domain(ctx context.Context, name string, exclude ...string) (hypervisor.Domain, error)
	ActiveBackup(ctx context.Context, domain hypervisor.Domain) (string, error)
	BeginBackup(ctx context.Context, domain hypervisor.Domain, request hypervisor.BackupRequest) error
	Busy(ctx context.Context, domain hypervisor.Domain) (bool, error)
	EndBackup(ctx context.Context, domain hypervisor.Domain) error
	Freeze(ctx context.Context, domain hypervisor.Domain) (int, error)
	Thaw(ctx context.Context, domain hypervisor.Domain) (int, error)
	Checkpoints(ctx context.Context, domain hypervisor.Domain) ([]string, error)
	DeleteCheckpoint(ctx context.Context, domain hypervisor.Domain, name string) error
	DiscardCheckpoint(ctx context.Context, domain hypervisor.Domain, name string) error
}

// Repository stores the snapshots. The implementation is in the restic package.
type Repository interface {
	Backup(ctx context.Context, request restic.BackupRequest) (restic.Summary, error)
	Snapshots(ctx context.Context, tags ...string) ([]restic.Snapshot, error)
	Files(ctx context.Context, snapshotID string) ([]restic.File, error)
	Dump(ctx context.Context, snapshotID, path string, output io.Writer) error
	Forget(ctx context.Context, snapshotIDs ...string) error
}

// Backup copies virtual machines to a repository.
type Backup struct {
	Hypervisor Hypervisor
	Repository Repository
	Logger     *slog.Logger
	// Directory holds the lock, the socket, the scratch files and the mount point of each domain.
	Directory  string
	Host       string
	RegionSize uint64
	// ScratchReserve is the free space that the scratch files must leave. If the file system fills up, the writes of
	// the virtual machine fail, so the backup is abandoned before that.
	ScratchReserve uint64
}

// Request selects what to back up.
type Request struct {
	Machine string
	Freeze  Freeze
	// Exclude names the disks that are left out.
	Exclude []string
	// Run identifies this backup in the log and in the repository.
	Run uuid.UUID
}

// Result describes a confirmed backup.
type Result struct {
	SnapshotID string
	// Files is the number of files of the snapshot, and Read how many of them had to be read.
	Files int
	Read  int
	Run   uuid.UUID
	Full  bool
}

// Run makes a full or an incremental backup, whichever can be proved correct.
func (b *Backup) Run(ctx context.Context, request Request) (Result, error) {
	labeled := *b
	labeled.Logger = b.Logger.With("domain", request.Machine, "run", request.Run)

	return labeled.execute(ctx, request)
}

func (b *Backup) execute(ctx context.Context, request Request) (Result, error) {
	domain, err := b.Hypervisor.Domain(ctx, request.Machine, request.Exclude...)
	if err != nil {
		return Result{}, fmt.Errorf("inspect the domain: %w", err)
	}

	space, err := openWorkspace(b.Directory, domain)
	if err != nil {
		return Result{}, err
	}
	defer space.close(ctx, b.Logger)

	if len(domain.Omitted) != 0 {
		b.Logger.InfoContext(ctx, "some parts are not backed up", "parts", domain.Omitted)
	}

	err = b.settle(ctx, domain, space)
	if err != nil {
		return Result{}, err
	}

	base, err := b.reconcile(ctx, domain)
	if err != nil && !errors.Is(err, errNoParent) {
		return Result{}, err
	}

	result, err := b.attempt(ctx, request, domain, space, base)
	if base == nil || !needsFull(err) {
		return result, err
	}

	// The failed attempt can leave a snapshot with its identifier, so the new one needs another.
	request.Run = uuid.New()

	b.Logger.WarnContext(ctx, "incremental backup is not possible, making a full one",
		"next_run", request.Run, "error", err)

	err = b.Hypervisor.DiscardCheckpoint(ctx, domain, base.checkpoint)
	if err != nil {
		return Result{}, fmt.Errorf("discard the unusable checkpoint: %w", err)
	}

	return b.attempt(ctx, request, domain, space, nil)
}

func needsFull(err error) bool {
	return errors.Is(err, hypervisor.ErrBrokenCheckpoint) ||
		errors.Is(err, capture.ErrNoBitmap) ||
		errors.Is(err, errLayoutChanged)
}

// settle ends the backup jobs that killed runs left behind and waits until the domain is idle. Libvirt completes the
// calls of a program that no longer exists: it can still be starting a job, or have another one waiting for its turn.
func (b *Backup) settle(ctx context.Context, domain hypervisor.Domain, space *workspace) error {
	ctx, cancel := context.WithTimeoutCause(ctx, settleLimit, errOccupied)
	defer cancel()

	for {
		ended, err := b.endInterrupted(ctx, domain, space)
		if err != nil {
			return err
		}

		busy, err := b.Hypervisor.Busy(ctx, domain)
		if err != nil {
			return fmt.Errorf("look for another operation: %w", err)
		}

		if !ended && !busy {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s: %w", domain.Name, context.Cause(ctx))
		case <-time.After(settlePause):
		}
	}
}

// endInterrupted reports whether there was a job to end.
func (b *Backup) endInterrupted(ctx context.Context, domain hypervisor.Domain, space *workspace) (bool, error) {
	socket, err := b.Hypervisor.ActiveBackup(ctx, domain)
	if err != nil {
		return false, fmt.Errorf("look for a running backup: %w", err)
	}

	switch socket {
	case "":
		return false, nil
	case space.socket():
		b.Logger.WarnContext(ctx, "ending the backup job of an interrupted run")
	default:
		return false, fmt.Errorf("%w: %s", errForeignBackup, domain.Name)
	}

	err = b.Hypervisor.EndBackup(ctx, domain)
	if err != nil {
		return false, fmt.Errorf("end the interrupted backup: %w", err)
	}

	return true, nil
}

// attempt makes one backup. If it fails, the changes recorded by the previous checkpoint are preserved.
func (b *Backup) attempt(
	ctx context.Context, request Request, domain hypervisor.Domain, space *workspace, base *parent,
) (Result, error) {
	order := hypervisor.BackupRequest{
		Socket:           space.socket(),
		ScratchDirectory: space.scratch(),
		Checkpoint:       hypervisor.CheckpointPrefix + request.Run.String(),
		Incremental:      "",
	}

	if base != nil {
		order.Incremental = base.checkpoint
	}

	err := errors.Join(space.removeSocket(), b.checkScratch(space.scratch()))
	if err != nil {
		return Result{}, err
	}

	consistency, err := b.begin(ctx, domain, order, request.Freeze)
	if err != nil {
		return Result{}, err
	}

	// From here on the job and the checkpoint exist, so the cleanup must run even if the context ends.
	cleanup := context.WithoutCancel(ctx)

	started := time.Now()

	b.Logger.InfoContext(ctx, "reading the machine", "full", base == nil, "consistency", consistency)

	guarded, release := b.guard(ctx, domain, space.scratch())

	result, err := b.store(guarded, storeRequest{
		domain: domain, space: space, base: base, run: request.Run, checkpoint: order.Checkpoint,
		consistency: consistency,
	})
	if err != nil {
		// What fails is a read or restic; the reason, if there is one, is why the context ended.
		err = errors.Join(context.Cause(guarded), err)
	}

	release()

	err = errors.Join(err, b.Hypervisor.EndBackup(cleanup, domain))
	if err != nil {
		b.rollback(cleanup, domain, order.Checkpoint, result.SnapshotID)

		return Result{}, err
	}

	if base != nil {
		b.confirm(cleanup, domain, base.checkpoint)
	}

	b.Logger.InfoContext(ctx, "the backup is stored", "snapshot", result.SnapshotID, "files", result.Files,
		"read", result.Read, "duration", time.Since(started).Round(time.Millisecond))

	return result, nil
}

// confirm deletes the previous checkpoint. A failure is not fatal: the next run finds both checkpoints and finishes.
func (b *Backup) confirm(ctx context.Context, domain hypervisor.Domain, previous string) {
	err := b.Hypervisor.DeleteCheckpoint(ctx, domain, previous)
	if err != nil {
		b.Logger.WarnContext(ctx, "the previous checkpoint remains until the next run", "error", err)
	}
}

// rollback deletes the new checkpoint first: without it, the snapshot can never become a parent.
func (b *Backup) rollback(ctx context.Context, domain hypervisor.Domain, checkpoint, snapshotID string) {
	err := b.Hypervisor.DeleteCheckpoint(ctx, domain, checkpoint)
	if err != nil {
		b.Logger.ErrorContext(ctx, "the checkpoint of the failed run remains until the next one", "error", err)
	}

	if snapshotID == "" {
		return
	}

	err = b.Repository.Forget(ctx, snapshotID)
	if err != nil {
		b.Logger.WarnContext(ctx, "the unusable snapshot remains in the repository", "error", err)
	}
}
