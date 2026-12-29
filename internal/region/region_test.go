package region_test

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/inode64/virtkeep/internal/region"
)

func TestLayoutLastRegionIsShorter(t *testing.T) {
	t.Parallel()

	layout := region.Layout{DiskSize: 10, RegionSize: 4}

	if got := layout.Count(); got != 3 {
		t.Fatalf("Count() = %d, want 3", got)
	}

	if got := layout.Length(1); got != 4 {
		t.Errorf("Length(1) = %d, want 4", got)
	}

	if got := layout.Length(2); got != 2 {
		t.Errorf("Length(2) = %d, want 2", got)
	}
}

func TestTouched(t *testing.T) {
	t.Parallel()

	layout := region.Layout{DiskSize: 100, RegionSize: 10}
	extents := []region.Extent{
		{Offset: 0, Length: 0},
		{Offset: 9, Length: 2},
		{Offset: 30, Length: 10},
		{Offset: 95, Length: 5},
	}

	got := slices.Sorted(maps.Keys(layout.Touched(extents)))
	if want := []uint64{0, 1, 3, 9}; !slices.Equal(got, want) {
		t.Fatalf("Touched() = %v, want %v", got, want)
	}
}

func TestPathRoundTrip(t *testing.T) {
	t.Parallel()

	for _, index := range []uint64{0, 1023, 1024, 262143, 123456789} {
		name := region.Path("vda", index)
		for _, path := range []string{name, "/" + name} {
			disk, got, err := region.ParsePath(path)
			if err != nil || disk != "vda" || got != index {
				t.Errorf("ParsePath(%q) = %q, %d, %v", path, disk, got, err)
			}
		}
	}
}

func TestParsePathRejectsForeignNames(t *testing.T) {
	t.Parallel()

	names := []string{
		"",
		"meta/manifest.json",
		"disks/vda/00000000",
		"disks/vda/extra/00000/00000000",
		"//disks/vda/00000/00000000",
		"disks/vda/00000/1",
		"disks/vda/00001/00000000",
		"disks/../00000/00000000/00000000",
		"disks/vda/00000/-0000001",
		"other/vda/00000/00000000",
	}
	for _, name := range names {
		_, _, err := region.ParsePath(name)
		if !errors.Is(err, region.ErrPath) {
			t.Errorf("ParsePath(%q) error = %v, want ErrPath", name, err)
		}
	}
}
