package job

import (
	"context"
	"errors"
	"log/slog"
	"testing"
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

	tree := plan{files: nil, disks: nil, clean: make(map[string]struct{}), appeared: nil, read: 0}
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
