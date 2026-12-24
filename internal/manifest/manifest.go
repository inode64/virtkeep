// Package manifest describes the content of a snapshot, so that it can be verified and restored on its own.
package manifest

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/region"
)

const (
	// Root is the directory of the snapshot that contains the files that are not disks.
	Root = "meta"
	// Path is the location of the manifest inside a snapshot.
	Path = Root + "/manifest.json"
	// DomainFile is the name of the domain definition, also in a restored machine.
	DomainFile = "domain.xml"
	// DomainPath is the location of the domain definition inside a snapshot.
	DomainPath = Root + "/" + DomainFile
	// FirmwareFile is the name of the UEFI variables, also in a restored machine.
	FirmwareFile = "nvram.fd"
	// FirmwarePath is the location of the UEFI variables inside a snapshot.
	FirmwarePath = Root + "/" + FirmwareFile
	// TPMDirectory is the name of the directory of the state of the TPM, also in a restored machine.
	TPMDirectory = "tpm"
	// TPMPath is the directory of the state of the TPM inside a snapshot.
	TPMPath = Root + "/" + TPMDirectory
	// Version is the format written by new backups. Version 1 remains readable.
	Version = 2
)

var (
	errVersion = errors.New("unsupported manifest version")
	errLayout  = errors.New("invalid disk layout in the manifest")
	errNoDisk  = errors.New("the snapshot does not contain the disk")
)

// Consistency says in which state the disks were copied.
type Consistency string

const (
	// CrashConsistent is the state after a power failure.
	CrashConsistent Consistency = "crash-consistent"
	// FilesystemConsistent means that the guest had stored everything and was not writing.
	FilesystemConsistent Consistency = "filesystem-consistent"
	// PoweredOff is the state that the machine left when it was turned off.
	PoweredOff Consistency = "powered-off"
)

// Manifest is stored in every snapshot.
type Manifest struct {
	Created    time.Time `json:"created"`
	LastFrozen time.Time `json:"last_frozen,omitzero"`
	// WholeRead is the last time that all the regions were read, by this backup or by one that it continues.
	WholeRead   time.Time   `json:"whole_read"`
	Domain      string      `json:"domain"`
	Checkpoint  string      `json:"checkpoint"`
	Consistency Consistency `json:"consistency"`
	Disks       []Disk      `json:"disks"`
	// Omitted describes the parts of the machine that the snapshot does not contain.
	Omitted    []string  `json:"omitted"`
	Version    int       `json:"version"`
	Run        uuid.UUID `json:"run"`
	DomainUUID uuid.UUID `json:"domain_uuid"`
	// Full tells how the data was read. Every snapshot is complete in both cases.
	Full bool `json:"full"`
}

// Disk describes a disk of the snapshot.
type Disk struct {
	// RegionsRead counts distinct regions read from the guest, including allocations found to contain zeros.
	RegionsRead *uint64 `json:"regions_read,omitzero"`
	Name        string  `json:"name"`
	// Absent lists the regions without a file, which contain zeros.
	Absent     []Range `json:"absent"`
	Size       uint64  `json:"size"`
	RegionSize uint64  `json:"region_size"`
}

// Range is an inclusive range of regions.
type Range struct {
	First uint64 `json:"first"`
	Last  uint64 `json:"last"`
}

// Encode returns the stored form of the manifest.
func (m Manifest) Encode() ([]byte, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("encode the manifest: %w", err)
	}

	return data, nil
}

// Source reads the files of the snapshots.
type Source interface {
	Dump(ctx context.Context, snapshotID, path string, output io.Writer) error
}

// Read returns the manifest of a snapshot.
func Read(ctx context.Context, source Source, snapshotID string) (Manifest, error) {
	var encoded bytes.Buffer

	err := source.Dump(ctx, snapshotID, "/"+Path, &encoded)
	if err != nil {
		return Manifest{}, fmt.Errorf("read the manifest: %w", err)
	}

	description, err := Decode(encoded.Bytes())
	if err != nil {
		return Manifest{}, fmt.Errorf("snapshot %s: %w", snapshotID, err)
	}

	return description, nil
}

// Decode reads and validates a stored manifest.
func Decode(data []byte) (Manifest, error) {
	var header struct {
		Version int `json:"version"`
	}

	err := json.Unmarshal(data, &header)
	if err != nil {
		return Manifest{}, fmt.Errorf("decode the manifest version: %w", err)
	}

	if header.Version != 1 && header.Version != Version {
		return Manifest{}, fmt.Errorf("%w: %d", errVersion, header.Version)
	}

	var decoded Manifest

	err = json.Unmarshal(data, &decoded, json.RejectUnknownMembers(true))
	if err != nil {
		return Manifest{}, fmt.Errorf("decode the manifest: %w", err)
	}

	if len(decoded.Disks) == 0 {
		return Manifest{}, fmt.Errorf("%w: no disks", errLayout)
	}

	seen := make(map[string]bool, len(decoded.Disks))
	for _, disk := range decoded.Disks {
		if seen[disk.Name] {
			return Manifest{}, fmt.Errorf("%w: repeated disk %q", errLayout, disk.Name)
		}

		seen[disk.Name] = true

		err = disk.validate()
		if err != nil {
			return Manifest{}, err
		}
	}

	return decoded, nil
}

// Disk returns the description of a disk.
func (m Manifest) Disk(name string) (Disk, error) {
	for _, disk := range m.Disks {
		if disk.Name == name {
			return disk, nil
		}
	}

	return Disk{}, fmt.Errorf("%w: %s", errNoDisk, name)
}

// NewDisk describes a disk whose present regions have a file.
func NewDisk(name string, layout region.Layout, present region.Set) Disk {
	disk := Disk{RegionsRead: nil, Name: name, Size: layout.DiskSize, RegionSize: layout.RegionSize, Absent: []Range{}}

	for index := range layout.Count() {
		if present.Has(index) {
			continue
		}

		if last := len(disk.Absent) - 1; last >= 0 && disk.Absent[last].Last+1 == index {
			disk.Absent[last].Last = index
		} else {
			disk.Absent = append(disk.Absent, Range{First: index, Last: index})
		}
	}

	return disk
}

// Layout returns how the disk is divided.
func (d Disk) Layout() region.Layout {
	return region.Layout{DiskSize: d.Size, RegionSize: d.RegionSize}
}

// Present returns the number of regions that have a file.
func (d Disk) Present() uint64 {
	count := d.Layout().Count()
	for _, absent := range d.Absent {
		count -= absent.Last - absent.First + 1
	}

	return count
}

// IsAbsent reports whether a region has no file.
func (d Disk) IsAbsent(index uint64) bool {
	// They are in order, and a fragmented disk has many.
	_, found := slices.BinarySearchFunc(d.Absent, index, func(absent Range, index uint64) int {
		switch {
		case absent.Last < index:
			return -1
		case absent.First > index:
			return 1
		default:
			return 0
		}
	})

	return found
}

func (d Disk) validate() error {
	// The name becomes part of a file name when the disk is restored.
	if !fs.ValidPath(d.Name) || d.Name == "." || strings.Contains(d.Name, "/") {
		return fmt.Errorf("%w: name %q", errLayout, d.Name)
	}

	// File offsets are signed.
	if d.Size == 0 || d.Size > math.MaxInt64 || d.RegionSize == 0 || d.RegionSize > math.MaxInt64 {
		return fmt.Errorf("%w: %s", errLayout, d.Name)
	}

	if d.RegionsRead != nil && *d.RegionsRead > d.Layout().Count() {
		return fmt.Errorf("%w: regions read for %s", errLayout, d.Name)
	}

	var next uint64

	for _, absent := range d.Absent {
		if absent.First < next || absent.Last < absent.First || absent.Last >= d.Layout().Count() {
			return fmt.Errorf("%w: absent regions of %s", errLayout, d.Name)
		}

		next = absent.Last + 1
	}

	return nil
}
