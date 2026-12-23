package capture

import (
	"slices"
	"testing"

	"github.com/digitalocean/go-nbd"

	"github.com/inode64/virtkeep/internal/region"
)

// TestAppendExtents checks that descriptors beyond the range answered for every context are cut, not lost or counted
// twice: the next query starts exactly at the end of that range.
func TestAppendExtents(t *testing.T) {
	t.Parallel()

	descriptors := []nbd.BlockStatusDescriptor{
		{Length: 10, Status: 1}, {Length: 5, Status: 0}, {Length: 100, Status: 1}, {Length: 7, Status: 1},
	}
	if got := total(descriptors); got != 122 {
		t.Errorf("total() = %d, want 122", got)
	}

	selected := func(status uint32) bool { return status == 1 }
	previous := []region.Extent{{Offset: 0, Length: 1}}

	got := appendExtents(previous, descriptors, 1000, 20, selected)

	want := []region.Extent{{Offset: 0, Length: 1}, {Offset: 1000, Length: 10}, {Offset: 1015, Length: 5}}
	if !slices.Equal(got, want) {
		t.Errorf("appendExtents() = %v, want %v", got, want)
	}
}
