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
)

// closingFS reports a failure when a file is closed, as a remote file system can do.
type closingFS struct{ fuse.RawFileSystem }

func (closingFS) Flush(<-chan struct{}, *fuse.FlushIn) fuse.Status {
	return fuse.Status(syscall.EDQUOT)
}

// TestFailedClose checks that nothing is left that looks like a finished image or prevents another attempt.
func TestFailedClose(t *testing.T) {
	t.Parallel()

	_, err := os.Stat("/dev/fuse")
	if err != nil {
		t.Skipf("it needs FUSE: %v", err)
	}

	root, err := fs.NewLoopbackRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	directory := t.TempDir()

	server, err := fuse.NewServer(closingFS{fs.NewNodeFS(root, nil)}, directory, nil)
	if err != nil {
		t.Fatal(err)
	}

	go server.Serve()

	defer func() {
		unmountErr := server.Unmount()
		if unmountErr != nil {
			t.Error(unmountErr)
		}
	}()

	err = server.WaitMount()
	if err != nil {
		t.Fatal(err)
	}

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
