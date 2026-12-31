// Package job coordinates the backup of a virtual machine.
package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/capture"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/regionfs"
	"github.com/inode64/virtkeep/internal/restic"
)

var (
	errForeignBackup = errors.New("another program is backing up the domain")
	errOccupied      = errors.New("another operation is running on the domain")
	errNoParent      = errors.New("no checkpoint has a usable snapshot")
	errTimeout       = errors.New("the backup took longer than the configured limit")
	errLayoutChanged = errors.New("the disks changed since the parent snapshot")
)

const (
	settleLimit = 2 * time.Minute
	settlePause = 200 * time.Millisecond
)

// Inventory reads the domain and its checkpoints without starting a backup.
type Inventory interface {
	Domain(ctx context.Context, name string, selection hypervisor.DiskSelection) (hypervisor.Domain, error)
	DiskSize(ctx context.Context, domain hypervisor.Domain, disk string) (uint64, error)
	Checkpoints(ctx context.Context, domain hypervisor.Domain) ([]string, bool, error)
}

// CheckpointCleanup distinguishes a required merge from the retirement of a replaced checkpoint.
type CheckpointCleanup interface {
	DeleteCheckpoint(ctx context.Context, domain hypervisor.Domain, name string) error
	DiscardCheckpoint(ctx context.Context, domain hypervisor.Domain, name string) error
	RetireCheckpoint(ctx context.Context, domain hypervisor.Domain, name string) error
}

// Hypervisor controls the domain. The implementation is in the hypervisor package.
type Hypervisor interface {
	CheckpointCleanup
	Guest
	IdleMachine
	Inventory

	Reconnect(ctx context.Context) error
	UUID(ctx context.Context, name string) (string, error)
	ActiveBackup(ctx context.Context, domain hypervisor.Domain) (string, error)
	BeginBackup(ctx context.Context, domain hypervisor.Domain, request hypervisor.BackupRequest) error
	Busy(ctx context.Context, domain hypervisor.Domain) (bool, error)
	EndBackup(ctx context.Context, domain hypervisor.Domain, socket string) error
}

// Repository stores the snapshots. The implementation is in the restic package.
type Repository interface {
	Check(ctx context.Context) error
	Backup(ctx context.Context, request restic.BackupRequest) (restic.Summary, error)
	Snapshots(ctx context.Context, tags ...string) ([]restic.Snapshot, error)
	Files(ctx context.Context, snapshotID string) ([]restic.File, error)
	Dump(ctx context.Context, snapshotID, path string, output io.Writer) error
	Changed(ctx context.Context, older, newer string) ([]string, error)
	Forget(ctx context.Context, snapshotIDs ...string) error
}

// Backup copies virtual machines to a repository.
type Backup struct {
	Hypervisor Hypervisor
	Repository Repository
	// Hooks runs optional local executables before and after each backup attempt.
	Hooks Hooks
	// RepositoryID scopes checkpoints to one member of a rotation. Empty keeps the original series.
	RepositoryID string
	Logger       *slog.Logger
	// Slots is shared by all the backups of the program.
	Slots   *Slots
	Staging Staging
	// Directory holds the lock, the socket, the scratch files and the mount point of each domain.
	Directory string
	Host      string
	// Retire lists disconnected repositories whose checkpoints can be merged after verification.
	Retire     []string
	RegionSize uint64
	// StagingLimit is the largest amount of changes that are copied to the working directory with StagingAuto.
	StagingLimit uint64
	// ScratchReserve is the free space that the scratch files must leave. If the file system fills up, the writes of
	// the virtual machine fail, so the backup is abandoned before that.
	ScratchReserve uint64
	// Timeout limits each backup, without the time that it waits for others. Restic insists for a long time when a
	// remote repository disappears.
	Timeout time.Duration
	// CompareEvery is how often a machine is read whole. Zero means that it is only done on request.
	CompareEvery time.Duration
	// FreezeEvery spaces out best-effort freezes. Required freezes still apply to every running guest.
	FreezeEvery time.Duration
}

// Request selects what to back up.
type Request struct {
	// Started is called when the machine is about to be read, after waiting for other backups. It can be nil, and it is
	// called again if an incremental backup turns out to be impossible.
	Started func(ctx context.Context, run uuid.UUID)
	// Entered is called when the backup gets its turn, so that the next one can ask for its own. It can be nil.
	Entered func()
	Machine string
	Freeze  Freeze
	// PoweredOff is the policy for a machine that is off.
	PoweredOff PoweredOff
	Disks      hypervisor.DiskSelection
	// Run identifies this backup in the log and in the repository.
	Run uuid.UUID
	// Compare reads the whole machine, although only its changes are needed.
	Compare bool
}

// Result describes a confirmed backup.
type Result struct {
	// clean are the regions that were read again to compare them.
	clean      map[string]struct{}
	SnapshotID string
	// appeared are the ones that changed while they were not in the parent.
	appeared []string
	// Files is the number of files of the snapshot, and Read how many of them had to be read.
	Files int
	Read  int
	// bytes is the size of the files that were read. Few of them can have changed: with scattered writes, each region
	// is read whole.
	bytes   uint64
	changed uint64
	// stored is what the backup added to the repository.
	stored uint64
	Full   bool
}

// Run makes a full or an incremental backup, whichever can be proved correct.
func (b *Backup) Run(ctx context.Context, request Request) (Result, error) {
	err := b.Slots.enter(ctx)
	if err != nil {
		return Result{}, err
	}
	defer b.Slots.leave()

	if request.Entered != nil {
		request.Entered()
	}

	logger := b.Logger.With("domain", request.Machine)
	labeled := *b
	labeled.Logger = logger.With("run", request.Run)

	space, locked, err := labeled.lock(ctx, request.Machine)
	if err != nil {
		return Result{}, err
	}
	defer func() { space.close(ctx, labeled.Logger) }()

	domain, err := labeled.inspect(ctx, request, locked)
	if err != nil {
		return Result{}, err
	}

	result, err := labeled.advance(ctx, request, domain, space, logger)

	return result, errors.Join(err, labeled.stopIdle(ctx, domain))
}

// lock reserves the machine before inspect can start it: another run may keep it off while it waits for its turn.
func (b *Backup) lock(ctx context.Context, machine string) (*workspace, string, error) {
	err := b.Hypervisor.Reconnect(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("inspect the domain: %w", err)
	}

	identifier, err := b.Hypervisor.UUID(ctx, machine)
	if err != nil {
		return nil, "", fmt.Errorf("inspect the domain: %w", err)
	}

	space, err := openWorkspace(b.Directory, identifier)

	return space, identifier, err
}

// advance continues the series of backups of the machine, or starts another one.
func (b *Backup) advance(
	ctx context.Context, request Request, domain hypervisor.Domain, space *workspace, logger *slog.Logger,
) (Result, error) {
	if len(domain.Omitted) != 0 {
		b.Logger.InfoContext(ctx, "some parts are not backed up", "parts", domain.Omitted)
	}

	if len(domain.Whole) != 0 {
		b.Logger.InfoContext(ctx, "some disks are always read whole, because their changes cannot be recorded",
			"disks", domain.Whole)
	}

	err := b.settle(ctx, domain, space)
	if err != nil {
		return Result{}, err
	}

	started := time.Now()

	prior, err := b.reconcile(ctx, domain)
	if err != nil && !errors.Is(err, errNoParent) {
		return Result{}, err
	}

	b.Logger.InfoContext(ctx, "checked the backup history", "duration", time.Since(started).Round(time.Millisecond))

	base := prior.base

	switch {
	case base == nil:
		b.Logger.InfoContext(ctx, "making a full backup", "reason", err)
	case base.fullReason != "":
		b.Logger.InfoContext(ctx, "making a full backup", "reason", base.fullReason)
		prior.base = nil
	default:
		base.compare = request.Compare || b.isDue(base.manifest.WholeRead)
	}

	result, unmerged, err := b.wait(ctx, request, domain, space, prior)
	if prior.base == nil || !needsFull(err) {
		return result, err
	}

	// The failed attempt can leave a snapshot with its identifier, so the new one needs another.
	request.Run = uuid.New()

	b.Logger.WarnContext(ctx, "incremental backup is not possible, making a full one",
		"next_run", request.Run, "error", err)

	b.Logger = logger.With("run", request.Run)

	prior.base = nil
	if unmerged != "" {
		prior.checkpoints = append(prior.checkpoints, unmerged)
	}

	result, _, err = b.wait(ctx, request, domain, space, prior)

	return result, err
}

// wait returns any checkpoint left by an unsuccessful attempt so a replacement can retire it.
func (b *Backup) wait(
	ctx context.Context, request Request, domain hypervisor.Domain, space *workspace, prior history,
) (Result, string, error) {
	base := prior.base
	if base == nil || base.compare || len(domain.Whole) != 0 {
		err := b.waitFull(ctx, domain)
		if err != nil {
			return Result{}, "", err
		}
		defer b.Slots.leaveFull()
	}

	if request.Started != nil {
		request.Started(ctx, request.Run)
	}

	ctx, cancel := context.WithTimeoutCause(ctx, b.Timeout, errTimeout)
	defer cancel()

	return b.attempt(ctx, request, domain, space, prior)
}

// waitFull waits until the machine can be read whole. That can take hours, so a machine that is only on for its backup
// is turned off meanwhile, and refresh starts it again.
func (b *Backup) waitFull(ctx context.Context, domain hypervisor.Domain) error {
	if b.Slots.tryFull() {
		return nil
	}

	b.Logger.InfoContext(ctx, "waiting for the other machines that are being read whole")

	err := b.stopIdle(ctx, domain)
	if err != nil {
		return err
	}

	return b.Slots.enterFull(ctx)
}

func needsFull(err error) bool {
	// Somebody has to thaw the guest or inspect a failed post-hook, and nobody would know if a full backup ended well.
	if errors.Is(err, errFrozen) || errors.Is(err, errPostHook) {
		return false
	}

	// When restic opens a region that it had to reuse, the parent has lost its content. If another program opens it,
	// restic does not fail.
	damaged := errors.Is(err, restic.ErrIncomplete) && errors.Is(err, regionfs.ErrUnchanged)

	return damaged ||
		errors.Is(err, hypervisor.ErrBrokenCheckpoint) ||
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

	err = b.Hypervisor.EndBackup(ctx, domain, socket)
	if err != nil {
		return false, fmt.Errorf("end the interrupted backup: %w", err)
	}

	return true, nil
}

// refresh describes the machine again, because its disks can change while it waits for its turn, and it can be off.
func (b *Backup) refresh(
	ctx context.Context, request Request, domain hypervisor.Domain, base *parent,
) (hypervisor.Domain, error) {
	current, err := b.inspect(ctx, request, domain.UUID.String())
	if err != nil {
		return current, err
	}

	if base != nil && (!slices.Equal(current.Disks, domain.Disks) || !slices.Equal(current.Whole, domain.Whole) ||
		!maps.Equal(current.Images, domain.Images)) {
		return current, fmt.Errorf("%w: they are %q", errLayoutChanged, current.Disks)
	}

	return current, nil
}

// attempt makes one backup. If it fails, the changes recorded by the previous checkpoint are preserved.
func (b *Backup) attempt(
	ctx context.Context, request Request, domain hypervisor.Domain, space *workspace, prior history,
) (Result, string, error) {
	base := prior.base

	domain, err := b.refresh(ctx, request, domain, base)
	if err != nil {
		return Result{}, "", err
	}

	order := hypervisor.BackupRequest{
		Socket:           space.socket(),
		ScratchDirectory: space.scratch(),
		Checkpoint:       "",
		Incremental:      "",
	}

	if domain.Checkpointed() {
		order.Checkpoint = b.checkpointPrefix() + request.Run.String()
	}

	if base != nil {
		order.Incremental = base.checkpoint
	}

	err = errors.Join(space.clean(domain.Owner), b.checkScratch(space.scratch()))
	if err != nil {
		return Result{}, "", err
	}

	err = b.runPreHook(ctx, domain, request.Run)
	if err != nil {
		return Result{}, "", err
	}

	result, unmerged, err := b.captureBackup(ctx, request, domain, space, prior, order)

	// Run the post-backup hook even on cancellation or failure so applications are not left quiesced.
	postErr := b.runPostHook(context.WithoutCancel(ctx), domain, request.Run, result, err)

	return result, unmerged, errors.Join(err, postErr)
}

func (b *Backup) captureBackup(
	ctx context.Context,
	request Request,
	domain hypervisor.Domain,
	space *workspace,
	prior history,
	order hypervisor.BackupRequest,
) (Result, string, error) {
	base := prior.base

	consistency, err := b.begin(ctx, domain, order, b.freezePolicy(request.Freeze, base, time.Now()))
	if err != nil {
		return Result{}, "", err
	}

	// From here on the job and the checkpoint exist, so the cleanup must run even if the context ends.
	cleanup := context.WithoutCancel(ctx)

	started := time.Now()

	b.Logger.InfoContext(ctx, "reading the machine", "full", base == nil, "consistency", consistency)

	result, err := b.store(ctx, storeRequest{
		domain: domain, space: space, history: prior, run: request.Run, checkpoint: order.Checkpoint,
		consistency: consistency, captured: started.UTC(),
	})
	if err != nil {
		unmerged := b.rollback(cleanup, domain, order.Checkpoint, result.SnapshotID)

		return Result{}, unmerged, err
	}

	b.confirm(cleanup, domain, prior)

	b.Logger.InfoContext(ctx, "the backup is stored", "snapshot", result.SnapshotID, "files", result.Files,
		"read", result.Read, "changed_bytes", result.changed, "read_bytes", result.bytes, "stored_bytes", result.stored,
		"duration", time.Since(started).Round(time.Millisecond))

	return result, "", b.compare(ctx, base, result)
}

// A disconnected repository can still need changes recorded by an intermediate checkpoint.
// A metadata-only deletion would lose them, even though this repository has a verified backup.
func (b *Backup) confirm(ctx context.Context, domain hypervisor.Domain, prior history) {
	for _, checkpoint := range slices.Backward(slices.Concat(prior.retired, prior.checkpoints)) {
		remove := b.Hypervisor.DiscardCheckpoint
		if prior.shared {
			remove = b.Hypervisor.RetireCheckpoint
			if prior.base != nil && prior.base.checkpoint == checkpoint {
				// Starting the incremental has already checked this bitmap.
				remove = b.Hypervisor.DeleteCheckpoint
			}
		}

		err := remove(ctx, domain, checkpoint)
		if err != nil {
			b.Logger.WarnContext(
				ctx,
				"the previous checkpoint remains until the next run",
				"checkpoint",
				checkpoint,
				"error",
				err,
			)

			if prior.shared && !errors.Is(err, hypervisor.ErrBrokenCheckpoint) {
				return
			}
		} else if slices.Contains(prior.retired, checkpoint) {
			b.Logger.InfoContext(ctx, "retired a rotating repository checkpoint", "checkpoint", checkpoint)
		}
	}
}

// rollback deletes the new checkpoint first, if there is one: without it, the snapshot can never become a parent.
func (b *Backup) rollback(ctx context.Context, domain hypervisor.Domain, checkpoint, snapshotID string) string {
	var unmerged string

	if checkpoint != "" {
		err := b.Hypervisor.DeleteCheckpoint(ctx, domain, checkpoint)
		if err != nil {
			unmerged = checkpoint

			b.Logger.ErrorContext(ctx, "cannot merge the checkpoint of the failed run", "error", err)
		}
	}

	if snapshotID == "" {
		return unmerged
	}

	err := b.Repository.Forget(ctx, snapshotID)
	if err != nil {
		b.Logger.WarnContext(ctx, "the unusable snapshot remains in the repository", "error", err)
	}

	return unmerged
}
