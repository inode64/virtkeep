// Package job coordinates the backup of a virtual machine.
package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"uuid"

	"github.com/inode64/virtkeep/internal/capture"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/restic"
)

const (
	productTag = "virtkeep"
	domainTag  = "vm"
	runTag     = "run"
)

var (
	errForeignBackup = errors.New("another program is backing up the domain")
	errNoParent      = errors.New("no checkpoint has a usable snapshot")
	errLayoutChanged = errors.New("a disk changed its size since the parent snapshot")
)

// Hypervisor controls the domain. The implementation is in the hypervisor package.
type Hypervisor interface {
	Domain(ctx context.Context, name string, exclude ...string) (hypervisor.Domain, error)
	ActiveBackup(ctx context.Context, domain hypervisor.Domain) (string, error)
	BeginBackup(ctx context.Context, domain hypervisor.Domain, request hypervisor.BackupRequest) error
	EndBackup(ctx context.Context, domain hypervisor.Domain) error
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

// Result describes a confirmed backup.
type Result struct {
	SnapshotID string
	// Files is the number of files of the snapshot, and Read how many of them had to be read.
	Files int
	Read  int
	Run   uuid.UUID
	Full  bool
}

// Run makes a full or an incremental backup, whichever can be proved correct. The excluded disks are left out.
func (b *Backup) Run(ctx context.Context, name string, exclude ...string) (Result, error) {
	domain, err := b.Hypervisor.Domain(ctx, name, exclude...)
	if err != nil {
		return Result{}, fmt.Errorf("inspect the domain: %w", err)
	}

	space, err := openWorkspace(b.Directory, domain)
	if err != nil {
		return Result{}, err
	}
	defer space.close(ctx, b.Logger)

	if len(domain.Omitted) != 0 {
		b.Logger.InfoContext(ctx, "some parts are not backed up", "domain", name, "parts", domain.Omitted)
	}

	err = b.endInterrupted(ctx, domain, space)
	if err != nil {
		return Result{}, err
	}

	base, err := b.reconcile(ctx, domain)
	if err != nil && !errors.Is(err, errNoParent) {
		return Result{}, err
	}

	result, err := b.attempt(ctx, domain, space, base)
	if base == nil || !needsFull(err) {
		return result, err
	}

	b.Logger.WarnContext(ctx, "incremental backup is not possible, making a full one", "domain", name, "error", err)

	err = b.Hypervisor.DiscardCheckpoint(ctx, domain, base.checkpoint)
	if err != nil {
		return Result{}, fmt.Errorf("discard the unusable checkpoint: %w", err)
	}

	return b.attempt(ctx, domain, space, nil)
}

func needsFull(err error) bool {
	return errors.Is(err, hypervisor.ErrBrokenCheckpoint) ||
		errors.Is(err, capture.ErrNoBitmap) ||
		errors.Is(err, errLayoutChanged)
}

// endInterrupted stops the backup job that a killed run left behind.
func (b *Backup) endInterrupted(ctx context.Context, domain hypervisor.Domain, space *workspace) error {
	socket, err := b.Hypervisor.ActiveBackup(ctx, domain)
	if err != nil {
		return fmt.Errorf("look for a running backup: %w", err)
	}

	switch socket {
	case "":
		return nil
	case space.socket():
		b.Logger.WarnContext(ctx, "ending the backup job of an interrupted run", "domain", domain.Name)
	default:
		return fmt.Errorf("%w: %s", errForeignBackup, domain.Name)
	}

	err = b.Hypervisor.EndBackup(ctx, domain)
	if err != nil {
		return fmt.Errorf("end the interrupted backup: %w", err)
	}

	return nil
}

// attempt makes one backup. If it fails, the changes recorded by the previous checkpoint are preserved.
func (b *Backup) attempt(
	ctx context.Context, domain hypervisor.Domain, space *workspace, base *parent,
) (Result, error) {
	run := uuid.New()
	request := hypervisor.BackupRequest{
		Socket:           space.socket(),
		ScratchDirectory: space.scratch(),
		Checkpoint:       hypervisor.CheckpointPrefix + run.String(),
		Incremental:      "",
	}

	if base != nil {
		request.Incremental = base.checkpoint
	}

	err := errors.Join(space.removeSocket(), b.checkScratch(space.scratch()))
	if err != nil {
		return Result{}, err
	}

	err = b.Hypervisor.BeginBackup(ctx, domain, request)
	if err != nil {
		return Result{}, fmt.Errorf("begin the backup: %w", err)
	}

	// From here on the job and the checkpoint exist, so the cleanup must run even if the context ends.
	cleanup := context.WithoutCancel(ctx)

	guarded, release := b.guard(ctx, domain, space.scratch())

	result, err := b.store(guarded, storeRequest{
		domain: domain, space: space, base: base, run: run, checkpoint: request.Checkpoint,
	})
	if err != nil {
		// What fails is a read or restic; the reason, if there is one, is why the context ended.
		err = errors.Join(context.Cause(guarded), err)
	}

	release()

	err = errors.Join(err, b.Hypervisor.EndBackup(cleanup, domain))
	if err != nil {
		b.rollback(cleanup, domain, request.Checkpoint, result.SnapshotID)

		return Result{}, err
	}

	if base != nil {
		b.confirm(cleanup, domain, base.checkpoint)
	}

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
