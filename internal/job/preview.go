package job

import (
	"context"
	"errors"
	"strings"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

// Forecast describes the backup expected before libvirt and NBD test the bitmap.
type Forecast struct {
	Reason     string
	DiskBytes  uint64
	WholeBytes uint64
	Full       bool
}

// Preview inspects a domain without starting a backup, taking the workspace lock or changing checkpoints.
func (b *Backup) Preview(ctx context.Context, domain hypervisor.Domain, compare bool) (Forecast, error) {
	prior, parentErr := b.findParent(ctx, domain)
	if parentErr != nil && !errors.Is(parentErr, errNoParent) {
		return Forecast{}, parentErr
	}

	sizes, diskBytes, sizeErr := b.previewDiskSizes(ctx, domain)
	if sizeErr != nil {
		return Forecast{}, sizeErr
	}

	base := prior.base

	switch {
	case !domain.Checkpointed():
		return Forecast{Full: true, Reason: "no disk records changes", DiskBytes: diskBytes, WholeBytes: diskBytes}, nil
	case base == nil:
		return Forecast{Full: true, Reason: parentErr.Error(), DiskBytes: diskBytes, WholeBytes: diskBytes}, nil
	case base.fullReason != "":
		return Forecast{Full: true, Reason: base.fullReason, DiskBytes: diskBytes, WholeBytes: diskBytes}, nil
	}

	for _, disk := range base.manifest.Disks {
		if !domain.Records(disk.Name) {
			continue
		}

		if sizes[disk.Name] != disk.Size {
			return Forecast{
				Full:       true,
				Reason:     "size changed for " + disk.Name,
				DiskBytes:  diskBytes,
				WholeBytes: diskBytes,
			}, nil
		}
	}

	reason := "parent " + base.snapshotID

	var whole uint64

	switch {
	case compare || b.isDue(base.manifest.WholeRead):
		reason += ", reading all disks for comparison"
		whole = diskBytes
	case len(domain.Whole) != 0:
		reason += ", reading whole " + strings.Join(domain.Whole, ", ")
		whole = sumDiskSizes(sizes, domain.Whole)
	}

	return Forecast{Full: false, Reason: reason, DiskBytes: diskBytes, WholeBytes: whole}, nil
}

func (b *Backup) previewDiskSizes(ctx context.Context, domain hypervisor.Domain) (map[string]uint64, uint64, error) {
	sizes := make(map[string]uint64, len(domain.Disks))

	var total uint64

	for _, disk := range domain.Disks {
		size, err := b.Hypervisor.DiskSize(ctx, domain, disk)
		if err != nil {
			return nil, 0, err
		}

		sizes[disk] = size
		total += size
	}

	return sizes, total, nil
}

func sumDiskSizes(sizes map[string]uint64, disks []string) uint64 {
	var total uint64

	for _, disk := range disks {
		total += sizes[disk]
	}

	return total
}
