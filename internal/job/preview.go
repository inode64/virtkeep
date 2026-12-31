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

	base := prior.base

	switch {
	case !domain.Checkpointed():
		return b.fullForecast(ctx, domain, "no disk records changes", nil), nil
	case base == nil:
		return b.fullForecast(ctx, domain, parentErr.Error(), nil), nil
	case base.fullReason != "":
		return b.fullForecast(ctx, domain, base.fullReason, nil), nil
	}

	known := make(map[string]uint64, len(domain.Disks))

	for _, disk := range base.manifest.Disks {
		if !domain.Records(disk.Name) {
			continue
		}

		size, err := b.Hypervisor.DiskSize(ctx, domain, disk.Name)
		if err != nil {
			return Forecast{}, err
		}

		known[disk.Name] = size

		if size != disk.Size {
			return b.fullForecast(ctx, domain, "size changed for "+disk.Name, known), nil
		}
	}

	sizes, diskBytes := b.estimateDiskSizes(ctx, domain, known)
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

func (b *Backup) fullForecast(
	ctx context.Context, domain hypervisor.Domain, reason string, known map[string]uint64,
) Forecast {
	_, diskBytes := b.estimateDiskSizes(ctx, domain, known)

	return Forecast{Full: true, Reason: reason, DiskBytes: diskBytes, WholeBytes: diskBytes}
}

// estimateDiskSizes queries any remaining disk sizes on a best-effort basis so preview can still report
// a forecast even if libvirt cannot report capacity for an inactive or non-checkpointed disk.
func (b *Backup) estimateDiskSizes(
	ctx context.Context, domain hypervisor.Domain, known map[string]uint64,
) (map[string]uint64, uint64) {
	sizes := make(map[string]uint64, len(domain.Disks))

	var total uint64

	for _, disk := range domain.Disks {
		size, ok := known[disk]
		if !ok {
			var err error

			size, err = b.Hypervisor.DiskSize(ctx, domain, disk)
			if err != nil {
				return nil, 0
			}
		}

		sizes[disk] = size
		total += size
	}

	return sizes, total
}

func sumDiskSizes(sizes map[string]uint64, disks []string) uint64 {
	if len(sizes) == 0 {
		return 0
	}

	var total uint64

	for _, disk := range disks {
		total += sizes[disk]
	}

	return total
}
