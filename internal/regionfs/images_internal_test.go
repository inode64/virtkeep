package regionfs

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/region"
)

func TestReadAcrossLargeRegions(t *testing.T) {
	t.Parallel()

	for _, size := range []uint64{math.MaxInt32, math.MaxInt64 - 1} {
		layout := region.Layout{DiskSize: min(2*size, math.MaxInt64), RegionSize: size}
		disk := new(image)
		disk.disk = manifest.NewDisk("vda", layout, nil)
		buffer := []byte{1, 1}

		count, err := disk.fill(buffer, size-1)
		if err != nil || count != 2 || !bytes.Equal(buffer, []byte{0, 0}) {
			t.Errorf("region size %d: read %d bytes %v, %v", size, count, buffer, err)
		}
	}
}

// TestRegionIsNotAFile reads backups that somebody has changed so that a region is no longer a regular file. The other
// files have the right size, so only its kind tells that the region is lost.
func TestRegionIsNotAFile(t *testing.T) {
	t.Parallel()

	const size = 4

	path, other := region.Path("vda", 0), region.Path("vdb", 0)

	// Opening it would wait for somebody who writes.
	pipe := func(_, location string) error { return syscall.Mkfifo(location, 0o600) }

	for name, test := range map[string]struct {
		create           func(target, location string) error
		location, target string
	}{
		"link outside":     {os.Symlink, path, "../../../../secret"},
		"link inside":      {os.Symlink, path, "../../../" + other},
		"linked directory": {os.Symlink, filepath.Dir(path), "../../" + filepath.Dir(other)},
		"pipe":             {pipe, path, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			parent := t.TempDir()
			source := filepath.Join(parent, "snapshot")
			location := filepath.Join(source, test.location)

			err := errors.Join(
				os.MkdirAll(filepath.Dir(location), 0o700),
				os.MkdirAll(filepath.Join(source, filepath.Dir(other)), 0o700),
				os.WriteFile(filepath.Join(source, other), []byte("good"), 0o600),
				os.WriteFile(filepath.Join(parent, "secret"), []byte("host"), 0o600),
				test.create(test.target, location),
			)
			if err != nil {
				t.Fatal(err)
			}

			for disk, want := range map[string]string{"vda": "", "vdb": "good"} {
				shown := new(image)
				shown.directory = source
				shown.disk = manifest.NewDisk(disk, region.Layout{DiskSize: size, RegionSize: size}, region.Set{0: {}})
				buffer := make([]byte, size)

				count, err := shown.fill(buffer, 0)
				if (err == nil) != (want != "") || string(buffer[:count]) != want {
					t.Errorf("%s: read %q, %v", disk, buffer, err)
				}
			}
		})
	}
}
