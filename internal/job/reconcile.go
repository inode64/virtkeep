package job

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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

// A full backup still needs the time of the last complete snapshot and any checkpoints it will replace.
type history struct {
	latest      time.Time
	base        *parent
	checkpoints []string
	retired     []string
	shared      bool
}

// A disconnected repository can depend on intermediate checkpoints, and an incompatible parent
// may still be useful if the replacement fails and the configuration is reverted.
func (h history) keepUntilVerified() bool {
	return h.shared || h.base != nil && h.base.fullReason != ""
}

// reconcile only retires a usable checkpoint after its replacement is verified.
func (b *Backup) reconcile(ctx context.Context, domain hypervisor.Domain) (history, error) {
	prior, err := b.findParent(ctx, domain)
	if err != nil && !errors.Is(err, errNoParent) {
		return history{}, err
	}

	if prior.keepUntilVerified() {
		return prior, err
	}

	base := prior.base

	var keep []string

	merge := base != nil

	for index, checkpoint := range slices.Backward(prior.checkpoints) {
		if base != nil && base.checkpoint == checkpoint {
			merge = false
			keep = []string{checkpoint}

			continue
		}

		b.Logger.InfoContext(ctx, "removing a checkpoint that is not needed", "checkpoint", checkpoint)

		if merge {
			// Only a normal deletion transfers later writes to the selected parent.
			mergeErr := b.Hypervisor.DeleteCheckpoint(ctx, domain, checkpoint)
			if mergeErr != nil {
				prior.base = nil
				prior.checkpoints = prior.checkpoints[:index+1]

				return prior, fmt.Errorf("%w: merge %s: %w", errNoParent, checkpoint, mergeErr)
			}

			continue
		}

		removeErr := b.Hypervisor.DiscardCheckpoint(ctx, domain, checkpoint)
		if removeErr != nil {
			return history{}, fmt.Errorf("remove the checkpoint %s: %w", checkpoint, removeErr)
		}
	}

	prior.checkpoints = keep

	return prior, err
}

// findParent does not clean up checkpoints, so a preview can make the same choice without changing the domain.
func (b *Backup) findParent(ctx context.Context, domain hypervisor.Domain) (history, error) {
	snapshots, err := b.snapshots(ctx, domain)
	if err != nil {
		return history{}, err
	}

	var prior history

	all, linked, err := b.Hypervisor.Checkpoints(ctx, domain)
	if err != nil {
		return history{}, fmt.Errorf("list the checkpoints: %w", err)
	}

	// Check ancestry across all repositories before choosing the local candidates.
	prior.checkpoints, prior.retired = b.candidates(all)
	prior.shared = b.RepositoryID != "" || len(prior.checkpoints) != len(all)

	now := time.Now()
	for _, snapshot := range snapshots {
		if snapshot.Time.After(prior.latest) && !catalog.IsFuture(snapshot.Time, now) &&
			snapshot.Complete() && snapshot.Tag(catalog.RunTag) != "" {
			prior.latest = snapshot.Time
		}
	}

	reason := fmt.Errorf("%w: no virtkeep checkpoint", errNoParent)

	for _, checkpoint := range slices.Backward(prior.checkpoints) {
		prior.base, err = b.load(ctx, domain, checkpoint, snapshots)
		if !errors.Is(err, errNoParent) {
			if prior.base != nil && !linked {
				prior.base.fullReason = "checkpoints do not form a single chain"
			}

			return prior, err
		}

		reason = err
	}

	return prior, reason
}

func (b *Backup) snapshots(ctx context.Context, domain hypervisor.Domain) ([]restic.Snapshot, error) {
	identifier := domain.UUID.String()

	snapshots, err := b.Repository.Snapshots(ctx, catalog.ProductTag, restic.Tag(catalog.DomainTag, identifier))
	if err != nil {
		return nil, fmt.Errorf("list the snapshots of the domain: %w", err)
	}

	// Restic matches the requested tag even when another tag names a different VM.
	return slices.DeleteFunc(snapshots, func(snapshot restic.Snapshot) bool {
		return snapshot.Tag(catalog.DomainTag) != identifier
	}), nil
}

// load returns the backup of a checkpoint, or errNoParent if it is missing, incomplete or damaged.
func (b *Backup) load(
	ctx context.Context, domain hypervisor.Domain, checkpoint string, snapshots []restic.Snapshot,
) (*parent, error) {
	run := strings.TrimPrefix(checkpoint, b.checkpointPrefix())

	position := slices.IndexFunc(snapshots, func(snapshot restic.Snapshot) bool {
		return snapshot.Tag(catalog.RunTag) == run && snapshot.Complete()
	})
	if position < 0 {
		return nil, fmt.Errorf("%w: missing or incomplete snapshot", errNoParent)
	}

	snapshot := snapshots[position]

	files, description, err := recovery.Inspect(ctx, b.Repository, snapshot.ID)
	if err != nil {
		return nil, b.reject(ctx, domain, fmt.Errorf("inspect the snapshot %s: %w", snapshot.ID, err))
	}

	if b.RepositoryID != "" && (description.Checkpoint != checkpoint || description.Run.String() != run ||
		description.DomainUUID != domain.UUID) {
		return nil, fmt.Errorf("%w: the manifest does not match the checkpoint", errNoParent)
	}

	base := &parent{
		checkpoint: checkpoint, snapshotID: snapshot.ID, manifest: description,
		regions: make(map[string]map[uint64]time.Time), latest: snapshot.Time, compare: false, fullReason: "",
	}
	base.index(files)

	if snapshot.ExpectedFiles() != len(files) {
		return nil, fmt.Errorf("%w: file count changed", errNoParent)
	}

	if !b.comparable(domain, description) {
		base.fullReason = "disks or region size changed"

		return base, nil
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
