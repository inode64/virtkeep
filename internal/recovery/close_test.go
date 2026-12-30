package recovery_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/region"
	"github.com/inode64/virtkeep/internal/workdir"
)

// fragmentsFS has 1 GiB free, in fragments that are smaller than the preferred transfer.
type fragmentsFS struct{ fuse.RawFileSystem }

func (fragmentsFS) StatFs(_ <-chan struct{}, _ *fuse.InHeader, out *fuse.StatfsOut) fuse.Status {
	out.Bsize, out.Frsize, out.Blocks, out.Bfree, out.Bavail = 1<<20, 4<<10, 1<<20, 1<<18, 1<<18

	return fuse.OK
}

// TestFreeInFragments is here because only this package and regionfs can use FUSE.
func TestFreeInFragments(t *testing.T) {
	t.Parallel()

	directory := serve(t, fragmentsFS{fuse.NewDefaultRawFileSystem()})

	free, err := workdir.Free(directory)
	if err != nil || free != 1<<30 {
		t.Errorf("free = %d, %v, want 1 GiB", free, err)
	}
}

// serve mounts a file system until the test ends.
func serve(t *testing.T, files fuse.RawFileSystem) string {
	t.Helper()

	_, err := os.Stat("/dev/fuse")
	if err != nil {
		t.Skipf("it needs FUSE: %v", err)
	}

	directory := t.TempDir()

	server, err := fuse.NewServer(files, directory, nil)
	if err != nil {
		t.Fatal(err)
	}

	go server.Serve()

	t.Cleanup(func() {
		unmountErr := server.Unmount()
		if unmountErr != nil {
			t.Error(unmountErr)
		}
	})

	err = server.WaitMount()
	if err != nil {
		t.Fatal(err)
	}

	return directory
}

// closingFS reports a failure when a file is closed, as a remote file system can do.
type closingFS struct{ fuse.RawFileSystem }

func (closingFS) Flush(<-chan struct{}, *fuse.FlushIn) fuse.Status {
	return fuse.Status(syscall.EDQUOT)
}

// TestFailedClose checks that nothing is left that looks like a finished image or prevents another attempt.
func TestFailedClose(t *testing.T) {
	// The image fails before it is converted, so the program only has to exist.
	tools := t.TempDir()
	t.Setenv("PATH", tools+string(filepath.ListSeparator)+os.Getenv("PATH"))

	//nolint:gosec // It has to be executable.
	err := os.WriteFile(filepath.Join(tools, "qemu-img"), []byte("#!/bin/sh\nexit 1\n"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	root, err := fs.NewLoopbackRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	directory := serve(t, closingFS{fs.NewNodeFS(root, nil)})
	source := repository(t, nil, entry{region.Path("vda", 0), firstRegion}, entry{region.Path("vda", 2), "yz"})

	for _, format := range []string{recovery.FormatRaw, recovery.FormatQCOW2} {
		request := rawDisk(filepath.Join(directory, format))
		request.Format = format

		err := recovery.Disk(t.Context(), source, request)
		if !errors.Is(err, syscall.EDQUOT) {
			t.Errorf("%s: error = %v, want the one of the file system", format, err)
		}

		left, err := os.ReadDir(directory)
		if err != nil || len(left) != 0 {
			t.Errorf("%s: the restore left %v, %v", format, left, err)
		}
	}
}
