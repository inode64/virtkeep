package job

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/region"
	"github.com/inode64/virtkeep/internal/restic"
)

// parent is the confirmed backup that an incremental continues.
type parent struct {
	// latest is the later of the snapshot time and all its file modification times.
	latest time.Time
	// regions holds the modification time of the stored regions of each disk.
	regions    map[string]map[uint64]time.Time
	checkpoint string
	snapshotID string
	// fullReason keeps an incompatible checkpoint until a replacement backup is confirmed.
	fullReason string
	manifest   manifest.Manifest
	// compare makes the backup read everything again, to prove that nothing changed without being recorded.
	compare bool
}

// reconcile finds the newest checkpoint with a complete snapshot and removes the others. It returns errNoParent when
// the next backup must be full.
func (b *Backup) reconcile(ctx context.Context, domain hypervisor.Domain) (*parent, error) {
	base, checkpoints, err := b.findParent(ctx, domain)
	if err != nil && !errors.Is(err, errNoParent) {
		return nil, err
	}

	for _, checkpoint := range slices.Backward(checkpoints) {
		if base != nil && base.checkpoint == checkpoint {
			continue
		}

		b.Logger.InfoContext(ctx, "removing a checkpoint that is not needed", "checkpoint", checkpoint)

		removeErr := b.Hypervisor.DiscardCheckpoint(ctx, domain, checkpoint)
		if removeErr != nil {
			return nil, fmt.Errorf("remove the checkpoint %s: %w", checkpoint, removeErr)
		}
	}

	return base, err
}

// findParent does not clean up checkpoints, so a preview can make the same choice without changing the domain.
func (b *Backup) findParent(ctx context.Context, domain hypervisor.Domain) (*parent, []string, error) {
	snapshots, err := b.snapshots(ctx, domain)
	if err != nil {
		return nil, nil, err
	}

	checkpoints, err := b.Hypervisor.Checkpoints(ctx, domain)
	if err != nil {
		return nil, nil, fmt.Errorf("list the checkpoints: %w", err)
	}

	reason := fmt.Errorf("%w: no virtkeep checkpoint", errNoParent)

	for _, checkpoint := range slices.Backward(checkpoints) {
		base, err := b.load(ctx, domain, checkpoint, snapshots)
		if !errors.Is(err, errNoParent) {
			return base, checkpoints, err
		}

		reason = err
	}

	return nil, checkpoints, reason
}

func (b *Backup) snapshots(ctx context.Context, domain hypervisor.Domain) ([]restic.Snapshot, error) {
	snapshots, err := b.Repository.Snapshots(ctx, catalog.ProductTag, catalog.DomainTag+"="+domain.UUID.String())
	if err != nil {
		return nil, fmt.Errorf("list the snapshots of the domain: %w", err)
	}

	return snapshots, nil
}

// load returns the backup of a checkpoint, or errNoParent if it is missing, incomplete, damaged or not comparable.
func (b *Backup) load(
	ctx context.Context, domain hypervisor.Domain, checkpoint string, snapshots []restic.Snapshot,
) (*parent, error) {
	run := strings.TrimPrefix(checkpoint, hypervisor.CheckpointPrefix)

	position := slices.IndexFunc(snapshots, func(snapshot restic.Snapshot) bool {
		return snapshot.Tag(catalog.RunTag) == run && snapshot.Complete()
	})
	if position < 0 {
		return nil, fmt.Errorf("%w: missing or incomplete snapshot", errNoParent)
	}

	snapshot := snapshots[position]

	files, description, err := b.contents(ctx, snapshot.ID)
	if err != nil {
		return nil, b.reject(ctx, domain, fmt.Errorf("inspect the snapshot %s: %w", snapshot.ID, err))
	}

	base := &parent{
		checkpoint: checkpoint, snapshotID: snapshot.ID, manifest: description,
		regions: make(map[string]map[uint64]time.Time), latest: snapshot.Time, compare: false, fullReason: "",
	}
	base.index(files)

	if snapshot.Tag(restic.FilesTag) != strconv.Itoa(len(files)) {
		return nil, fmt.Errorf("%w: file count changed", errNoParent)
	}

	if !b.comparable(domain, description) {
		return nil, fmt.Errorf("%w: disks or region size changed", errNoParent)
	}

	// Propagating a quarantined date would hide every subsequent backup and prevent replication.
	if catalog.IsFuture(base.latest, time.Now()) {
		base.fullReason = "parent timestamp exceeds the clock tolerance"

		return base, nil
	}

	for _, name := range domain.Disks {
		if domain.Records(name) && (domain.Images[name] == "" || snapshot.Tag(imageTag+name) != domain.Images[name]) {
			base.fullReason = "cannot confirm image identity for " + name

			break
		}
	}

	return base, nil
}

// reject decides what a parent that cannot be read means. Restic fails in the same way when the snapshot has lost data
// and when the repository does not answer, so it is asked again: only in the first case is a full backup the solution.
func (b *Backup) reject(ctx context.Context, domain hypervisor.Domain, cause error) error {
	if restic.Unfinished(cause) {
		return cause
	}

	_, err := b.snapshots(ctx, domain)
	if err != nil {
		return errors.Join(cause, err)
	}

	b.Logger.WarnContext(ctx, "the previous backup is damaged, so it cannot be continued", "error", cause)

	return fmt.Errorf("%w: damaged snapshot", errNoParent)
}

// contents reads both parts at the same time, because opening the repository takes longer than reading them.
func (b *Backup) contents(ctx context.Context, snapshotID string) ([]restic.File, manifest.Manifest, error) {
	var (
		wait     sync.WaitGroup
		files    []restic.File
		filesErr error
	)

	wait.Go(func() { files, filesErr = b.Repository.Files(ctx, snapshotID) })

	description, err := manifest.Read(ctx, b.Repository, snapshotID)

	wait.Wait()

	err = errors.Join(filesErr, err)
	if err == nil {
		err = recovery.Check(description, files)
	}

	if err != nil {
		return nil, manifest.Manifest{}, fmt.Errorf("read the snapshot: %w", err)
	}

	return files, description, nil
}

// comparable reports whether the domain still has the disks of the snapshot. If one of them could not record its
// changes and now it can, libvirt says that the checkpoint does not have it.
func (b *Backup) comparable(domain hypervisor.Domain, description manifest.Manifest) bool {
	return domain.Checkpointed() &&
		slices.EqualFunc(domain.Disks, description.Disks, func(name string, disk manifest.Disk) bool {
			return name == disk.Name && disk.RegionSize == b.RegionSize
		})
}

func (p *parent) index(files []restic.File) {
	for _, file := range files {
		if file.ModTime.After(p.latest) {
			p.latest = file.ModTime
		}

		disk, index, err := region.ParsePath(file.Path)
		if err != nil {
			// The files under meta are not regions.
			continue
		}

		if p.regions[disk] == nil {
			p.regions[disk] = make(map[uint64]time.Time)
		}

		p.regions[disk][index] = file.ModTime
	}
}
