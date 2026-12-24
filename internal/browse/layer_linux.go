package browse

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/inode64/virtkeep/internal/mount"
)

const (
	pollPause = 50 * time.Millisecond
	// The time that a program has to end after its file system is unmounted.
	unmountGrace = 10 * time.Second
)

var errEnded = errors.New("it ended too early")

// layer is a file system and the code that serves it. Each one uses the files of the previous one.
type layer struct {
	err       error
	cancel    context.CancelFunc
	finished  chan struct{}
	name      string
	directory string
}

// startLayer serves a file system until it is closed, also when the context ends: the order matters.
func startLayer(ctx context.Context, name, directory string, serve func(context.Context) error) *layer {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	started := &layer{err: nil, cancel: cancel, finished: make(chan struct{}), name: name, directory: directory}

	go func() {
		defer close(started.finished)

		started.err = serve(ctx)
	}()

	return started
}

// await waits until the files can be used.
func (l *layer) await(ctx context.Context, ready func() (bool, error)) error {
	for {
		done, err := ready()
		if err != nil {
			return fmt.Errorf("%s: %w", l.name, err)
		}

		if done {
			return nil
		}

		select {
		case <-l.finished:
			return l.failure()
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", l.name, context.Cause(ctx))
		case <-time.After(pollPause):
		}
	}
}

func (l *layer) failure() error {
	if l.err != nil {
		return fmt.Errorf("%s: %w", l.name, l.err)
	}

	return fmt.Errorf("%s: %w", l.name, errEnded)
}

// close unmounts the file system even when it is in use, because nothing can be lost.
func (l *layer) close(ctx context.Context) error {
	err := mount.ClearStale(ctx, l.directory)

	select {
	case <-l.finished:
	case <-time.After(unmountGrace):
	}

	l.cancel()
	<-l.finished

	// The program may have been about to mount it, or it may have been killed.
	err = errors.Join(err, mount.ClearStale(ctx, l.directory))
	if err != nil {
		return fmt.Errorf("%s: %w", l.name, err)
	}

	return nil
}
