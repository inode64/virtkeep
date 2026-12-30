package job

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inode64/virtkeep/internal/capture"
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/region"
)

type comparingRepository struct {
	Repository

	err     error
	changed []string
}

func (r comparingRepository) Changed(context.Context, string, string) ([]string, error) {
	return r.changed, r.err
}

func TestCompare(t *testing.T) {
	t.Parallel()

	layout := region.Layout{DiskSize: 3 * testRegion, RegionSize: testRegion}
	written := region.Path(testDisk, 0)
	untouched := region.Path(testDisk, 1)

	var base parent

	base.compare = true
	base.regions = map[string]map[uint64]time.Time{testDisk: {0: time.Unix(1, 0), 1: time.Unix(1, 0)}}
	base.manifest.Disks = []manifest.Disk{manifest.NewDisk(testDisk, layout, region.Set{0: {}, 1: {}})}

	tree := plan{
		cache:    stagingFile{},
		files:    nil,
		disks:    nil,
		clean:    make(map[string]struct{}),
		appeared: nil,
		read:     0,
		changed:  0,
	}
	source := fakeDisk{size: layout.DiskSize, content: capture.Map{
		// Nobody wrote to the second region, although now it seems to be empty.
		Data: []region.Extent{{Offset: 0, Length: 1}}, Dirty: []region.Extent{{Offset: 0, Length: 1}},
	}}

	err := tree.addDisk(t.Context(), testDisk, source, &base, testRegion, time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}

	if len(tree.files) != 2 || tree.read != 2 {
		t.Fatalf("planned %d files and %d reads, want 2 and 2", len(tree.files), tree.read)
	}

	var result Result

	result.clean = tree.clean

	cases := map[string]struct {
		want       error
		repository comparingRepository
	}{
		"recorded":   {nil, comparingRepository{nil, nil, []string{"/" + written, "/" + manifest.Path}}},
		"unrecorded": {ErrUnrecorded, comparingRepository{nil, nil, []string{"/" + written, "/" + untouched}}},
		"failure":    {errFake, comparingRepository{nil, errFake, nil}},
	}

	for name, test := range cases {
		var backup Backup

		backup.Repository, backup.Logger = test.repository, slog.New(slog.DiscardHandler)

		err = backup.compare(t.Context(), &base, result)
		if !errors.Is(err, test.want) {
			t.Errorf("%s: error = %v, want %v", name, err, test.want)
		}
	}
}

// TestWrongClock corrects a clock that was a year ahead when the machine was read whole.
func TestWrongClock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, checkComparisonClock)
}

func checkComparisonClock(t *testing.T) {
	t.Helper()

	const month = 30 * 24 * time.Hour

	backup, _ := testBackup(nil, nil)
	backup.CompareEvery = month

	now := time.Now()
	for wholeRead, want := range map[time.Time]bool{
		now.Add(-month): true, now.Add(-month / 2): false, now.Add(12 * month): true, now.Add(time.Minute): false,
	} {
		if got := backup.isDue(wholeRead); got != want {
			t.Errorf("read whole on %v: due = %v", wholeRead, got)
		}
	}

	// The regions have to be newer than the ones of the parent, but this date must not stay in the future.
	base := &parent{
		fullReason: "",
		latest:     now.Add(12 * month), regions: nil, checkpoint: "", snapshotID: "", manifest: manifest.Manifest{},
		compare: true,
	}

	var (
		tree    plan
		request storeRequest
		encoded []byte
	)

	request.base = base
	tree.disks = []manifest.Disk{
		manifest.NewDisk(testDisk, region.Layout{DiskSize: testSize, RegionSize: testRegion}, nil),
	}

	err := tree.addMetadata(request, nil, base.latest.Add(time.Second))
	if err == nil {
		encoded, err = tree.files[0].Content()
	}

	if err != nil {
		t.Fatal(err)
	}

	stored, err := manifest.Decode(encoded)
	if err != nil || backup.isDue(stored.WholeRead) || !stored.WholeRead.Equal(now) {
		t.Fatalf("the comparison is dated on %v, want %v, %v", stored.WholeRead, now, err)
	}

	synctest.Sleep(month - time.Nanosecond)

	if backup.isDue(stored.WholeRead) {
		t.Error("comparison due before the interval elapsed")
	}

	synctest.Sleep(time.Nanosecond)

	if !backup.isDue(stored.WholeRead) {
		t.Error("comparison not due at the end of the interval")
	}
}

type countingDisk struct {
	fakeDisk

	reads int
}

func (d *countingDisk) ReadAt(buffer []byte, offset uint64) error {
	d.reads++

	return d.fakeDisk.ReadAt(buffer, offset)
}

func TestCompareNewAllocations(t *testing.T) {
	t.Parallel()

	var (
		tree   plan
		base   parent
		source countingDisk
	)

	backup, _ := testBackup(nil, nil)
	tree.cache = backup.stagingFile(t.TempDir())
	layout := region.Layout{DiskSize: 2 * testRegion, RegionSize: testRegion}
	base.compare = true
	base.manifest.Disks = []manifest.Disk{manifest.NewDisk(testDisk, layout, nil)}
	source.size = layout.DiskSize
	source.content.Data = []region.Extent{{Offset: 0, Length: source.size}}

	err := tree.addDisk(t.Context(), testDisk, &source, &base, testRegion, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if tree.cache.file == nil || tree.read != 1 || len(tree.files) != 1 || !tree.disks[0].IsAbsent(0) ||
		len(tree.appeared) != 1 || tree.appeared[0] != region.Path(testDisk, 1) {
		t.Fatalf("unexpected plan: %+v", tree)
	}

	if reads := tree.disks[0].RegionsRead; reads == nil || *reads != 2 {
		t.Error("the manifest did not count both the zero and the nonzero allocation")
	}

	buffer := make([]byte, testRegion)

	_, err = tree.files[0].Staged.ReadAt(buffer, 0)
	if err != nil || buffer[3] != testRegion || source.reads != 2 {
		t.Errorf("data %v, reads %d: %v", buffer, source.reads, err)
	}

	err = tree.cache.file.Close()
	if err != nil {
		t.Error(err)
	}
}
