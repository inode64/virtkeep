package manifest_test

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/region"
)

func sample() manifest.Manifest {
	layout := region.Layout{DiskSize: 95, RegionSize: 10}

	return manifest.Manifest{
		LastFrozen:  time.Time{},
		WholeRead:   time.Unix(0, 0).UTC(),
		Consistency: manifest.CrashConsistent,
		Created:     time.Date(2026, time.January, 2, 3, 4, 5, 6, time.UTC),
		Domain:      "vm",
		Checkpoint:  "virtkeep-x",
		Omitted: []string{
			"a disk",
		},
		Disks:      []manifest.Disk{manifest.NewDisk("vda", layout, region.Set{1: {}, 2: {}, 7: {}})},
		Version:    manifest.Version,
		Run:        uuid.New(),
		DomainUUID: uuid.New(),
		Full:       true,
	}
}

func TestAbsentRegions(t *testing.T) {
	t.Parallel()

	disk := sample().Disks[0]

	want := []manifest.Range{{First: 0, Last: 0}, {First: 3, Last: 6}, {First: 8, Last: 9}}
	if !reflect.DeepEqual(disk.Absent, want) {
		t.Fatalf("Absent = %v, want %v", disk.Absent, want)
	}

	if got := disk.Present(); got != 3 {
		t.Errorf("Present() = %d, want 3", got)
	}

	for index, absent := range []bool{true, false, false, true, true, true, true, false, true, true} {
		if got := disk.IsAbsent(uint64(index)); got != absent {
			t.Errorf("IsAbsent(%d) = %v, want %v", index, got, absent)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()

	want := sample()

	data, err := want.Encode()
	if err != nil {
		t.Fatal(err)
	}

	got, err := manifest.Decode(data)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Decode() = %+v, want %+v", got, want)
	}
}

func TestDecodeRequiresDistinctDisks(t *testing.T) {
	t.Parallel()

	description := sample()
	disk := description.Disks[0]

	for _, disks := range [][]manifest.Disk{nil, {disk, disk}} {
		description.Disks = disks

		data, err := description.Encode()
		if err != nil {
			t.Fatal(err)
		}

		_, err = manifest.Decode(data)
		if err == nil {
			t.Errorf("accepted disks %v", disks)
		}
	}
}

// TestDiskWithoutSize reads the backup of a machine that has an image of 0 bytes, which QEMU accepts.
func TestDiskWithoutSize(t *testing.T) {
	t.Parallel()

	description := sample()
	empty := manifest.NewDisk("vdb", region.Layout{DiskSize: 0, RegionSize: 10}, nil)
	description.Disks = append(description.Disks, empty)

	data, err := description.Encode()
	if err != nil {
		t.Fatal(err)
	}

	_, err = manifest.Decode(data)
	if err != nil || empty.Present() != 0 {
		t.Errorf("%d regions, %v", empty.Present(), err)
	}
}

func TestDecodeRejectsInvalidManifests(t *testing.T) {
	t.Parallel()

	data, err := sample().Encode()
	if err != nil {
		t.Fatal(err)
	}

	valid := string(data)
	cases := map[string]string{
		"empty":            "",
		"future version":   strings.Replace(valid, `"version":2`, `"version":3`, 1),
		"unknown member":   strings.Replace(valid, `"version":2`, `"version":2,"other":1`, 1),
		"too many reads":   strings.Replace(valid, `"region_size":10`, `"region_size":10,"regions_read":11`, 1),
		"no region size":   strings.Replace(valid, `"region_size":10`, `"region_size":0`, 1),
		"huge disk":        strings.Replace(valid, `"size":95`, `"size":18446744073709551615`, 1),
		"range past end":   strings.Replace(valid, `"last":9`, `"last":10`, 1),
		"inverted range":   strings.Replace(valid, `"last":6`, `"last":2`, 1),
		"overlapped range": strings.Replace(valid, `"first":8`, `"first":6`, 1),
	}

	for name, text := range cases {
		if text == valid {
			t.Fatalf("%s: the case does not change the manifest %s", name, valid)
		}

		_, err := manifest.Decode([]byte(text))
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLegacyManifest(t *testing.T) {
	t.Parallel()

	legacy := []byte(`{"version":1,"disks":[{"name":"vda","size":10,"region_size":10}]}`)

	got, err := manifest.Decode(legacy)
	if err != nil || got.Version != 1 || !got.LastFrozen.IsZero() || got.Disks[0].RegionsRead != nil {
		t.Errorf("legacy manifest: %+v, %v", got, err)
	}
}
