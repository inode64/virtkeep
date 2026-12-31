package job

import (
	"context"
	"errors"
	"fmt"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/manifest"
)

// IdleMachine starts the machines that are off, only for their backup.
type IdleMachine interface {
	StartIdle(ctx context.Context, name, locked string, selection hypervisor.DiskSelection) (hypervisor.Domain, error)
	Idle(ctx context.Context, domain hypervisor.Domain) (bool, error)
	StopIdle(ctx context.Context, domain hypervisor.Domain) (bool, error)
}

// PoweredOff says what to do with a machine that is off, because libvirt only backs up the ones that are active.
type PoweredOff string

const (
	// PoweredOffFail does not touch it.
	PoweredOffFail PoweredOff = "fail"
	// PoweredOffStart starts it for the backup, without running its processors, and turns it off afterwards.
	PoweredOffStart PoweredOff = "start"
)

// UnmarshalText reads the value from an option or from the configuration file.
func (p *PoweredOff) UnmarshalText(text []byte) error {
	return choose(p, text, PoweredOffFail, PoweredOffStart)
}

// MarshalText is the opposite of UnmarshalText.
func (p PoweredOff) MarshalText() ([]byte, error) { return []byte(p), nil }

// inspect returns the machine, and starts it before if it is off and the request allows it.
func (b *Backup) inspect(ctx context.Context, request Request, locked string) (hypervisor.Domain, error) {
	// Libvirt can have restarted while the machine waited for its turn, which can take hours.
	err := b.Hypervisor.Reconnect(ctx)
	if err != nil {
		return hypervisor.Domain{}, fmt.Errorf("inspect the domain: %w", err)
	}

	domain, err := b.Hypervisor.Domain(ctx, request.Machine, request.Disks)
	if errors.Is(err, hypervisor.ErrInactive) && request.PoweredOff == PoweredOffStart {
		// Even a paused start runs libvirt hooks and reserves host resources.
		err = b.Repository.Check(ctx)
		if err != nil {
			return hypervisor.Domain{}, fmt.Errorf("open the repository before starting the machine: %w", err)
		}

		b.Logger.InfoContext(ctx, "the machine is off, trying to start it in pause for the backup")

		domain, err = b.Hypervisor.StartIdle(ctx, request.Machine, locked, request.Disks)
	}

	if err != nil {
		return hypervisor.Domain{}, fmt.Errorf("inspect the domain: %w", err)
	}

	err = domain.CheckUUID(locked)

	return domain, err
}

// stopIdle turns off the machine if a backup started it, although that was an interrupted run.
func (b *Backup) stopIdle(ctx context.Context, domain hypervisor.Domain) error {
	resumed, err := b.Hypervisor.StopIdle(context.WithoutCancel(ctx), domain)
	if err != nil {
		return fmt.Errorf("turn off the machine after the backup: %w", err)
	}

	if resumed {
		b.Logger.WarnContext(ctx, "somebody resumed the machine during the backup, so it is not turned off")
	}

	return nil
}

// unfrozen returns the consistency of a backup that has already begun without freezing the guest.
func (b *Backup) unfrozen(ctx context.Context, domain hypervisor.Domain, idle bool) manifest.Consistency {
	if !idle {
		return manifest.CrashConsistent
	}

	// If it still has not run, it was also off at the instant of the backup.
	idle, err := b.Hypervisor.Idle(ctx, domain)
	if err != nil || !idle {
		return manifest.CrashConsistent
	}

	return manifest.PoweredOff
}
