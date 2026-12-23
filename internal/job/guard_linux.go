package job

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

const scratchPoll = 200 * time.Millisecond

// ErrScratch reports that the scratch files were about to fill their file system.
var ErrScratch = errors.New("not enough free space for the scratch files")

// guard returns a context that ends when the scratch space runs low. However the context ends, the backup job is closed
// at once: restic can need a while to stop, and the scratch files grow until the job is closed. The caller must call
// the returned function before it closes the job itself.
func (b *Backup) guard(
	ctx context.Context, domain hypervisor.Domain, scratch string,
) (context.Context, func()) {
	guarded, cancel := context.WithCancelCause(ctx)
	watched := make(chan struct{})
	closed := make(chan struct{})

	go func() {
		defer close(watched)

		b.watchScratch(guarded, scratch, cancel)
	}()

	stop := context.AfterFunc(guarded, func() {
		defer close(closed)

		err := b.Hypervisor.EndBackup(context.WithoutCancel(ctx), domain)
		if err != nil {
			b.Logger.ErrorContext(ctx, "could not close the backup job", "domain", domain.Name, "error", err)
		}
	})

	return guarded, func() {
		if !stop() {
			<-closed
		}

		cancel(nil)
		<-watched
	}
}

func (b *Backup) watchScratch(ctx context.Context, scratch string, cancel context.CancelCauseFunc) {
	ticker := time.NewTicker(scratchPoll)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := b.checkScratch(scratch)
			if err != nil {
				cancel(err)

				return
			}
		}
	}
}

func (b *Backup) checkScratch(scratch string) error {
	var stat syscall.Statfs_t

	err := syscall.Statfs(scratch, &stat)
	if err != nil {
		return fmt.Errorf("check the scratch space: %w", err)
	}

	if stat.Bsize <= 0 {
		return fmt.Errorf("%w: unknown block size of %s", ErrScratch, scratch)
	}

	free := stat.Bavail * uint64(stat.Bsize)
	if free < b.ScratchReserve {
		return fmt.Errorf("%w: %d bytes left in %s, %d reserved", ErrScratch, free, scratch, b.ScratchReserve)
	}

	return nil
}
