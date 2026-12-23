//go:build integration

package integration_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/region"
	"github.com/inode64/virtkeep/internal/regionfs"
	"github.com/inode64/virtkeep/internal/restic"
)

// TestUploadDuringGarbageCollection starts restic many times while the collector runs. If the new process touched the
// mounted tree before replacing its image, this process, which serves the tree, could not answer: Go suspends the
// thread that starts a process, and the collector would wait for that thread with all the others stopped.
func TestUploadDuringGarbageCollection(t *testing.T) {
	t.Parallel()

	const attempts = 2000

	directory := t.TempDir()
	tree := filepath.Join(directory, restic.Root)
	check(t, os.Mkdir(tree, 0o700))

	mounted, err := regionfs.Mount(t.Context(), tree, []regionfs.File{
		{
			ModTime: time.Now(),
			Content: func() ([]byte, error) { return []byte{1}, nil },
			Name:    region.Path("vda", 0),
			Size:    1,
		},
	})
	check(t, err)
	t.Cleanup(func() { check(t, mounted.Close()) })

	stop := make(chan struct{})

	t.Cleanup(func() { close(stop) })

	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
			}
		}
	}()

	// The command only has to start in the right directory, so a trivial one stands in for restic.
	repository := restic.New("true", os.Environ())
	for range attempts {
		_, err = repository.Backup(t.Context(), restic.BackupRequest{
			Directory: directory, Host: "lab", Parent: "", Tags: nil,
		})

		// It prints no summary, which is an error, but it must have started.
		if _, found := errors.AsType[*fs.PathError](err); found {
			t.Fatal(err)
		}
	}
}
