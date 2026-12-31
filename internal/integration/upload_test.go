//go:build integration

package integration_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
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

	mounted := mountRegion(t, tree)
	t.Cleanup(func() { check(t, mounted.Close(t.Context())) })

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
		_, err := repository.Backup(t.Context(), restic.BackupRequest{
			Time:      time.Now(),
			Directory: directory, Host: "lab", Parent: "", Tags: nil,
		})

		// It prints no summary, which is an error, but it must have started.
		if _, found := errors.AsType[*fs.PathError](err); found {
			t.Fatal(err)
		}
	}
}

// TestTreeInUse closes the tree while another program is looking at it, as an indexer or a monitor could do. The
// snapshot is already stored by then, so that must not spoil the backup.
func TestTreeInUse(t *testing.T) {
	t.Parallel()

	tree := t.TempDir()
	mounted := mountRegion(t, tree)

	visitor, err := os.Open(tree) //nolint:gosec // It is the directory of the test.
	check(t, err)

	err = mounted.Close(t.Context())
	if err != nil {
		t.Errorf("the tree could not be removed: %v", err)
	}

	entries, err := os.ReadDir(tree)
	if err != nil || len(entries) != 0 {
		t.Errorf("the tree is still there: %v, %v", entries, err)
	}

	check(t, visitor.Close())
}

// A private mount namespace can keep another reference to the tree long after Restic exits.
func TestTreeMountedElsewhere(t *testing.T) {
	t.Parallel()

	if !isSystem() {
		t.Skip("only root can bind the tree to another directory")
	}

	tree, other := t.TempDir(), t.TempDir()
	mounted := mountRegion(t, tree)
	check(t, syscall.Mount(tree, other, "", syscall.MS_BIND, ""))
	t.Cleanup(func() { check(t, syscall.Unmount(other, 0)) })

	closed := make(chan error, 1)
	go func() { closed <- mounted.Close(t.Context()) }()

	select {
	case err := <-closed:
		check(t, err)
	case <-time.After(readyLimit):
		t.Fatal("closing the tree waited for the other mount")
	}

	entries, err := os.ReadDir(tree)
	check(t, err)

	if len(entries) != 0 {
		t.Error("the tree is still mounted")
	}
}

func mountRegion(t *testing.T, directory string) *regionfs.Tree {
	t.Helper()

	mounted, err := regionfs.Mount(t.Context(), directory, []regionfs.File{
		{
			ModTime: time.Now(),
			Staged:  nil, Content: func() ([]byte, error) { return []byte{1}, nil },
			Name: region.Path("vda", 0),
			Size: 1,
		},
	})
	check(t, err)

	return mounted
}
