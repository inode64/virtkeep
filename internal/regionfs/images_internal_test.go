package regionfs

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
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

// TestRegionOutsideTheSnapshot reads a backup that somebody has changed so that a region is a link to another file.
func TestRegionOutsideTheSnapshot(t *testing.T) {
	t.Parallel()

	const size = 4

	directory := t.TempDir()
	secret := filepath.Join(directory, "secret")
	source := filepath.Join(directory, "snapshot")
	file := filepath.Join(source, region.Path("vda", 0))

	err := os.WriteFile(secret, []byte("host"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = os.MkdirAll(filepath.Dir(file), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Symlink(secret, file)
	if err != nil {
		t.Fatal(err)
	}

	disk := new(image)
	disk.directory = source
	disk.disk = manifest.NewDisk("vda", region.Layout{DiskSize: size, RegionSize: size}, region.Set{0: {}})
	buffer := make([]byte, size)

	_, err = disk.fill(buffer, 0)
	if err == nil || string(buffer) == "host" {
		t.Errorf("read %q, %v", buffer, err)
	}
}
