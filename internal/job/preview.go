package job

import (
	"context"
	"errors"
	"strings"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

// Forecast describes the backup expected before libvirt and NBD test the bitmap.
type Forecast struct {
	Reason string
	Full   bool
}

// Preview inspects a domain without starting a backup, taking the workspace lock or changing checkpoints.
func (b *Backup) Preview(ctx context.Context, domain hypervisor.Domain, compare bool) (Forecast, error) {
	base, _, err := b.findParent(ctx, domain)
	if err != nil && !errors.Is(err, errNoParent) {
		return Forecast{}, err
	}

	switch {
	case !domain.Checkpointed():
		return Forecast{Full: true, Reason: "no disk records changes"}, nil
	case base == nil:
		return Forecast{Full: true, Reason: err.Error()}, nil
	case base.replaced != "":
		return Forecast{Full: true, Reason: "cannot confirm image identity for " + base.replaced}, nil
	}

	for _, disk := range base.manifest.Disks {
		if !domain.Records(disk.Name) {
			continue
		}

		size, err := b.Hypervisor.DiskSize(ctx, domain, disk.Name)
		if err != nil {
			return Forecast{}, err
		}

		if size != disk.Size {
			return Forecast{Full: true, Reason: "size changed for " + disk.Name}, nil
		}
	}

	reason := "parent " + base.snapshotID

	switch {
	case compare || b.isDue(base.manifest.WholeRead):
		reason += ", reading all disks for comparison"
	case len(domain.Whole) != 0:
		reason += ", reading whole " + strings.Join(domain.Whole, ", ")
	}

	return Forecast{Full: false, Reason: reason}, nil
}
