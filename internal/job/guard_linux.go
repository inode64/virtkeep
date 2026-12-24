package job

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/workdir"
)

const scratchPoll = 200 * time.Millisecond

// ErrSpace reports that the backup was about to fill the file system of the working directory.
var ErrSpace = errors.New("not enough free space in the working directory")

// guard returns a context that ends when the scratch space runs low. However the context ends, the backup job is closed
// at once: restic can need a while to stop, and the scratch files grow until the job is closed. The caller must call
// the returned function before it closes the job itself.
func (b *Backup) guard(
	ctx context.Context, domain hypervisor.Domain, space *workspace,
) (context.Context, func()) {
	guarded, cancel := context.WithCancelCause(ctx)
	watched := make(chan struct{})
	closed := make(chan struct{})

	go func() {
		defer close(watched)

		b.watchScratch(guarded, space.scratch(), cancel)
	}()

	stop := context.AfterFunc(guarded, func() {
		defer close(closed)

		err := b.Hypervisor.EndBackup(context.WithoutCancel(ctx), domain, space.socket())
		if err != nil {
			b.Logger.ErrorContext(ctx, "could not close the backup job", "error", err)
		}
	})

	return guarded, sync.OnceFunc(func() {
		if !stop() {
			<-closed
		}

		cancel(nil)
		<-watched
	})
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
	free, err := workdir.Free(scratch)
	if err != nil {
		return err
	}

	if free < b.ScratchReserve {
		return fmt.Errorf("%w: %d bytes left in %s, %d reserved", ErrSpace, free, scratch, b.ScratchReserve)
	}

	return nil
}
