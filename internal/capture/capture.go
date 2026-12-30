// Package capture reads the disks that a libvirt backup job exports over NBD.
package capture

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"

	"github.com/digitalocean/go-nbd"
	"github.com/digitalocean/go-nbd/nbdmeta"

	"github.com/inode64/virtkeep/internal/region"
)

const (
	allocationContext string = "base:allocation"
	bitmapContext     string = "qemu:dirty-bitmap:"
	// QEMU answers long queries in parts, so a larger query would not save round trips.
	maxQuery uint32 = 1 << 30
	// The longest answer of QEMU to a query: the number of the context and 131072 ranges of 8 bytes.
	maxAnswer int = 4 + 131072*8
)

// MaxRead is the largest amount that QEMU serves in a read.
const MaxRead = 32 << 20

var (
	// ErrNoBitmap reports that the server does not offer the requested dirty bitmap.
	ErrNoBitmap = errors.New("the NBD server does not offer the dirty bitmap")

	errNoAllocation = errors.New("the NBD server does not offer base:allocation")
	errNoSize       = errors.New("the NBD server did not report the size of the export")
	errNoProgress   = errors.New("the NBD server returned an empty block status")
	errShortRead    = errors.New("the NBD server returned less data than requested")
)

// Map describes the content of a disk at the instant of the backup.
type Map struct {
	// Data are the ranges that may contain something other than zeros.
	Data []region.Extent
	// Dirty are the ranges written since the checkpoint. It is empty without a bitmap.
	Dirty []region.Extent
}

// Changed returns how many bytes were written since the checkpoint.
func (m Map) Changed() uint64 {
	var size uint64

	for _, extent := range m.Dirty {
		size += extent.Length
	}

	return size
}

// Source reads one exported disk. It is safe for concurrent use.
type Source struct {
	conn       *nbd.Conn
	size       uint64
	mutex      sync.Mutex
	allocation uint32
	bitmap     uint32
	hasBitmap  bool
}

// Open connects to an export. An empty bitmap name opens it for a full backup.
func Open(ctx context.Context, socket, export, bitmap string) (*Source, error) {
	var address url.URL

	address.Scheme = "nbd+unix"
	address.Path = "/" + export
	address.RawQuery = url.Values{"socket": {socket}}.Encode()

	uri, err := nbd.ParseURI(address.String())
	if err != nil {
		return nil, fmt.Errorf("build the NBD address: %w", err)
	}

	var dialer nbd.Dialer

	conn, err := dialer.Dial(ctx, uri, nbd.WithBuffer(make([]byte, maxAnswer)))
	if err != nil {
		return nil, fmt.Errorf("connect to the NBD server: %w", err)
	}

	source := new(Source)
	source.conn = conn

	err = source.negotiate(export, bitmap)
	if err != nil {
		return nil, errors.Join(err, conn.Close())
	}

	return source, nil
}

// Size returns the size of the disk.
func (s *Source) Size() uint64 {
	return s.size
}

// Close ends the session with the server.
func (s *Source) Close() error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	err := errors.Join(s.conn.Disconnect(), s.conn.Close())
	if err != nil {
		return fmt.Errorf("close the NBD connection: %w", err)
	}

	return nil
}

// ReadAt fills the buffer from the disk as it was when the backup started.
func (s *Source) ReadAt(buffer []byte, offset uint64) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	count, err := s.conn.Read(buffer, offset, 0)
	if err != nil {
		return fmt.Errorf("read %d bytes at %d: %w", len(buffer), offset, err)
	}

	if count != len(buffer) {
		return fmt.Errorf("%w: %d of %d bytes at %d", errShortRead, count, len(buffer), offset)
	}

	return nil
}

// Map asks the server which parts of the disk contain data and which ones changed.
func (s *Source) Map(ctx context.Context) (Map, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	var result Map

	for offset := uint64(0); offset < s.size; {
		err := context.Cause(ctx)
		if err != nil {
			return Map{}, fmt.Errorf("map the disk: %w", err)
		}

		length := maxQuery
		if remaining := s.size - offset; remaining < uint64(maxQuery) {
			length = uint32(remaining)
		}

		covered, err := s.query(offset, length, &result)
		if err != nil {
			return Map{}, fmt.Errorf("map the disk at %d: %w", offset, err)
		}

		offset += covered
	}

	return result, nil
}

func (s *Source) negotiate(export, bitmap string) error {
	err := s.conn.Connect()
	if err != nil {
		return fmt.Errorf("start the NBD handshake: %w", err)
	}

	err = s.conn.StructuredReplies()
	if err != nil {
		return fmt.Errorf("negotiate structured replies: %w", err)
	}

	err = s.selectContexts(export, bitmap)
	if err != nil {
		return err
	}

	found := false

	err = s.conn.Go(export, nbd.InfoRequestAll(), func(info nbd.ExportInfo) error {
		if info.ValidExport {
			s.size, found = info.Size, true
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("open the export %q: %w", export, err)
	}

	if !found {
		return errNoSize
	}

	return nil
}

func (s *Source) selectContexts(export, bitmap string) error {
	queries := []string{allocationContext}
	if bitmap != "" {
		queries = append(queries, bitmapContext+bitmap)
	}

	hasAllocation := false

	err := s.conn.SetMetaContext(export, queries, func(offered nbd.MetaContext) error {
		switch offered.Name {
		case allocationContext:
			s.allocation, hasAllocation = offered.ID, true
		case bitmapContext + bitmap:
			s.bitmap, s.hasBitmap = offered.ID, true
		default:
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("negotiate metadata contexts: %w", err)
	}

	if !hasAllocation {
		return errNoAllocation
	}

	if bitmap != "" && !s.hasBitmap {
		return fmt.Errorf("%w %q", ErrNoBitmap, bitmap)
	}

	return nil
}

// query adds the status of a range to the map and returns how much of it was answered for every context.
func (s *Source) query(offset uint64, length uint32, result *Map) (uint64, error) {
	replies := make(map[uint32][]nbd.BlockStatusDescriptor)

	err := s.conn.BlockStatus(offset, length, func(status nbd.BlockStatus) error {
		replies[status.ID] = append(replies[status.ID], status.Descriptors...)

		return nil
	}, 0)
	if err != nil {
		return 0, fmt.Errorf("query block status: %w", err)
	}

	covered := min(uint64(length), total(replies[s.allocation]))
	if s.hasBitmap {
		covered = min(covered, total(replies[s.bitmap]))
	}

	if covered == 0 {
		return 0, errNoProgress
	}

	result.Data = appendExtents(result.Data, replies[s.allocation], offset, covered, func(status uint32) bool {
		return !nbdmeta.BaseAllocationFlags(status).Zero()
	})
	if s.hasBitmap {
		result.Dirty = appendExtents(result.Dirty, replies[s.bitmap], offset, covered, func(status uint32) bool {
			return nbdmeta.DirtyBitmapFlags(status).Dirty()
		})
	}

	return covered, nil
}

func total(descriptors []nbd.BlockStatusDescriptor) uint64 {
	var sum uint64
	for _, descriptor := range descriptors {
		sum += uint64(descriptor.Length)
	}

	return sum
}

func appendExtents(
	extents []region.Extent,
	descriptors []nbd.BlockStatusDescriptor,
	offset, covered uint64,
	selected func(uint32) bool,
) []region.Extent {
	end := offset + covered

	for _, descriptor := range descriptors {
		if offset >= end {
			break
		}

		length := min(uint64(descriptor.Length), end-offset)
		if selected(descriptor.Status) {
			extents = append(extents, region.Extent{Offset: offset, Length: length})
		}

		offset += length
	}

	return extents
}
