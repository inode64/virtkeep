// Package region divides virtual disks into the fixed-size files stored in the repository.
package region

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	// DefaultSize is the region size used when none is configured.
	DefaultSize uint64 = 4 << 20
	// Root is the directory of the snapshot that contains the disks.
	Root string = "disks"

	perDirectory uint64 = 1024
	pathParts    int    = 4
)

// ErrPath reports a repository path that does not name a region.
var ErrPath = errors.New("invalid region path")

// Extent is a byte range of a disk.
type Extent struct {
	Offset uint64
	Length uint64
}

// Set contains region indexes.
type Set map[uint64]struct{}

// Has reports whether the set contains a region.
func (s Set) Has(index uint64) bool {
	_, found := s[index]

	return found
}

// Layout describes how a disk is divided. The last region may be shorter.
type Layout struct {
	DiskSize   uint64
	RegionSize uint64
}

// Count returns the number of regions of the disk.
func (l Layout) Count() uint64 {
	return (l.DiskSize + l.RegionSize - 1) / l.RegionSize
}

// Offset returns the position of a region in the disk.
func (l Layout) Offset(index uint64) uint64 {
	return index * l.RegionSize
}

// Length returns the size of a region.
func (l Layout) Length(index uint64) uint64 {
	return min(l.RegionSize, l.DiskSize-l.Offset(index))
}

// Touched returns the regions that overlap any of the extents.
func (l Layout) Touched(extents []Extent) Set {
	touched := make(Set)

	for _, extent := range extents {
		if extent.Length == 0 {
			continue
		}

		last := (extent.Offset + extent.Length - 1) / l.RegionSize
		for index := extent.Offset / l.RegionSize; index <= last; index++ {
			touched[index] = struct{}{}
		}
	}

	return touched
}

// Path returns the location of a region inside a snapshot.
func Path(disk string, index uint64) string {
	return fmt.Sprintf("%s/%s/%05d/%08d", Root, disk, index/perDirectory, index)
}

// ParsePath returns the disk and the index named by a path that Path produced.
func ParsePath(name string) (string, uint64, error) {
	parts := strings.Split(strings.TrimPrefix(name, "/"), "/")
	if len(parts) != pathParts || parts[0] != Root {
		return "", 0, fmt.Errorf("%w: %q", ErrPath, name)
	}

	index, err := strconv.ParseUint(parts[pathParts-1], 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("%w: %q", ErrPath, name)
	}

	// Only the canonical spelling is accepted, so two files can never describe the same region.
	if Path(parts[1], index) != strings.Join(parts, "/") {
		return "", 0, fmt.Errorf("%w: %q", ErrPath, name)
	}

	return parts[1], index, nil
}
