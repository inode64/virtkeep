package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/manifest"
)

const (
	freezeLimit = time.Minute
	thawLimit   = 2 * time.Minute
	thawPause   = 2 * time.Second
)

var (
	errNothingFrozen = errors.New("the agent found no file system to freeze")
	errThawedAlone   = errors.New("the guest did not wait for the backup to begin")
	errFrozen        = errors.New("the guest may still be frozen; run \"virsh domfsthaw\"")
)

// Guest is the agent that runs inside the machine.
type Guest interface {
	Freeze(ctx context.Context, domain hypervisor.Domain) (int, error)
	Thaw(ctx context.Context, domain hypervisor.Domain) (int, error)
}

// Freeze says what to do with the file systems of the guest at the instant of the backup.
type Freeze string

const (
	// FreezeNever leaves the guest alone, as if the power failed at that instant.
	FreezeNever Freeze = "never"
	// FreezeTry makes the backup in any case.
	FreezeTry Freeze = "try"
	// FreezeRequire fails when the guest cannot be frozen.
	FreezeRequire Freeze = "require"
)

// UnmarshalText reads the value from an option or from the configuration file.
func (f *Freeze) UnmarshalText(text []byte) error {
	return choose(f, text, FreezeNever, FreezeTry, FreezeRequire)
}

// MarshalText is the opposite of UnmarshalText.
func (f Freeze) MarshalText() ([]byte, error) { return []byte(f), nil }

// begin starts the backup job, which fixes the instant of the backup. The guest is frozen only meanwhile.
func (b *Backup) begin(
	ctx context.Context, domain hypervisor.Domain, request hypervisor.BackupRequest, policy Freeze,
) (manifest.Consistency, error) {
	idle, err := b.Hypervisor.Idle(ctx, domain)
	if err != nil {
		return "", fmt.Errorf("see if the machine is off: %w", err)
	}

	if idle {
		policy = FreezeNever
	}

	frozen, err := b.freeze(ctx, domain, policy)
	if err != nil {
		return "", err
	}

	started := time.Now()

	err = b.Hypervisor.BeginBackup(ctx, domain, request)
	if err != nil {
		err = fmt.Errorf("begin the backup: %w", err)
	}

	if !frozen && err == nil {
		return b.unfrozen(ctx, domain, idle), nil
	}

	if !frozen {
		return "", err
	}

	thawed, thawErr := b.thaw(ctx, domain, nil)
	if err != nil {
		return "", errors.Join(err, thawErr)
	}

	b.Logger.InfoContext(ctx, "the guest was frozen", "file_systems", thawed, "duration",
		time.Since(started).Round(time.Millisecond))

	if thawErr == nil && thawed == 0 {
		// Windows ends the freeze by itself after a few seconds, so it may have been too early.
		thawErr = b.accept(ctx, errThawedAlone, policy)
		if thawErr == nil {
			return manifest.CrashConsistent, nil
		}
	}

	if thawErr != nil {
		cleanup := context.WithoutCancel(ctx)
		err = errors.Join(thawErr, b.Hypervisor.EndBackup(cleanup, domain, request.Socket))
		b.rollback(cleanup, domain, request.Checkpoint, "")

		return "", err
	}

	return manifest.FilesystemConsistent, nil
}

func (b *Backup) freeze(ctx context.Context, domain hypervisor.Domain, policy Freeze) (bool, error) {
	if policy != FreezeTry && policy != FreezeRequire {
		return false, nil
	}

	limited, cancel := context.WithTimeout(ctx, freezeLimit)
	defer cancel()

	count, err := b.Hypervisor.Freeze(limited, domain)
	if err == nil && count == 0 {
		err = errNothingFrozen
	}

	if err == nil {
		return true, nil
	}

	err = b.undo(ctx, domain, err)
	if errors.Is(err, errFrozen) {
		return false, err
	}

	if ctx.Err() != nil {
		return false, fmt.Errorf("freeze the guest: %w", err)
	}

	return false, b.accept(ctx, err, policy)
}

// undo thaws a guest that did not confirm the freeze: it can obey later, or be frozen since a run that was killed. It
// returns why the guest is not frozen.
func (b *Backup) undo(ctx context.Context, domain hypervisor.Domain, cause error) error {
	_, err := b.thaw(ctx, domain, func(failure error) bool {
		// An agent that is not there, or that knows neither of the orders, has not frozen anything. The first one is
		// also what libvirt says before 11.2 when the answer takes too long.
		return errors.Is(cause, hypervisor.ErrNoAgent) && errors.Is(failure, hypervisor.ErrNoAgent) ||
			errors.Is(cause, hypervisor.ErrRefused) && errors.Is(failure, hypervisor.ErrRefused)
	})

	return errors.Join(cause, err)
}

// accept decides if a backup that is not consistent is better than none.
func (b *Backup) accept(ctx context.Context, cause error, policy Freeze) error {
	if policy == FreezeRequire {
		return fmt.Errorf("freeze the guest: %w", cause)
	}

	level := slog.LevelWarn
	if errors.Is(cause, hypervisor.ErrNoAgent) {
		level = slog.LevelInfo
	}

	b.Logger.Log(ctx, level, "the guest was not frozen, so the backup is only crash-consistent", "error", cause)

	return nil
}

// thaw insists, also when the program is being stopped, because a frozen guest cannot write anything. It only gives up
// before the limit after a failure that is harmless.
func (b *Backup) thaw(ctx context.Context, domain hypervisor.Domain, harmless func(error) bool) (int, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), thawLimit)
	defer cancel()

	for {
		count, err := b.Hypervisor.Thaw(ctx, domain)
		if err == nil {
			return count, nil
		}

		if harmless != nil && harmless(err) {
			return 0, err
		}

		b.Logger.ErrorContext(ctx, "the guest may be frozen, trying again", "error", err)

		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("%w: %w", errFrozen, err)
		case <-time.After(thawPause):
		}
	}
}

func (p *parent) lastFrozen() time.Time {
	if p == nil {
		return time.Time{}
	}

	if p.manifest.LastFrozen.IsZero() && p.manifest.Consistency == manifest.FilesystemConsistent {
		// Version 1 recorded only the consistency of this snapshot.
		return p.manifest.Created
	}

	return p.manifest.LastFrozen
}

func (b *Backup) freezePolicy(policy Freeze, base *parent, now time.Time) Freeze {
	last := base.lastFrozen()
	if policy == FreezeTry && !last.IsZero() && !last.After(now) && now.Sub(last) < b.FreezeEvery {
		return FreezeNever
	}

	return policy
}
