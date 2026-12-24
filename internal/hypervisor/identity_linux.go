package hypervisor

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"

	"github.com/digitalocean/go-libvirt"

	"golang.org/x/sys/unix"
)

// identity covers every layer. A replacement can keep the path, the size and even a copy of the bitmap.
// Neither the modification time nor the physical size is stable while the machine writes.
func (d domainDiskXML) identity() string {
	var chain []byte

	top := backingXML{Source: d.Source, Format: d.Driver, Backing: d.Backing}
	for layer := &top; layer != nil; layer = layer.Backing {
		if layer != &top && *layer == (backingXML{}) {
			break
		}

		source := layer.Source
		if source.File == "" || source.ExternalData != nil || source.Slices != nil {
			return ""
		}

		const fields = unix.STATX_INO | unix.STATX_BTIME | unix.STATX_TYPE

		var info unix.Statx_t

		err := unix.Statx(unix.AT_FDCWD, source.File, 0, fields, &info)
		if err != nil || info.Mask&fields != fields || info.Mode&unix.S_IFMT != unix.S_IFREG {
			return ""
		}

		chain = fmt.Appendf(chain, "%q %q %d:%d %d %d.%d\n", source.File, layer.Format.Type,
			info.Dev_major, info.Dev_minor, info.Ino, info.Btime.Sec, info.Btime.Nsec)
	}

	return fmt.Sprintf("%x", sha256.Sum256(chain))
}

func (c *Client) volumeResolver(ctx context.Context) func(diskSourceXML) string {
	return func(source diskSourceXML) string { return c.volumePath(ctx, source) }
}

// An unresolved volume can still be backed up in full. Only file volumes have a usable local identity.
func (c *Client) volumePath(ctx context.Context, source diskSourceXML) string {
	if source.Pool == "" || source.Volume == "" || c.ready(ctx) != nil {
		return ""
	}

	pool, err := c.connection.StoragePoolLookupByName(source.Pool)
	if err != nil {
		return ""
	}

	volume, err := c.connection.StorageVolLookupByName(pool, source.Volume)
	if err != nil {
		return ""
	}

	kind, _, _, err := c.connection.StorageVolGetInfo(volume)
	if err != nil || libvirt.StorageVolType(kind) != libvirt.StorageVolFile {
		return ""
	}

	path, err := c.connection.StorageVolGetPath(volume)
	if err != nil || !filepath.IsAbs(path) {
		return ""
	}

	return path
}
