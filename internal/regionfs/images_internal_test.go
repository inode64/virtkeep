package regionfs

import (
	"bytes"
	"math"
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
