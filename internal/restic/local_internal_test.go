package restic

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestNetworkFilesystem(t *testing.T) {
	t.Parallel()

	for kind, remote := range map[int64]bool{
		unix.NFS_SUPER_MAGIC: true, unix.CIFS_SUPER_MAGIC: true, unix.SMB_SUPER_MAGIC: true,
		unix.SMB2_SUPER_MAGIC: true, unix.FUSE_SUPER_MAGIC: true, unix.EXT4_SUPER_MAGIC: false,
		unix.TMPFS_MAGIC: false,
	} {
		if networkFilesystem(kind) != remote {
			t.Errorf("filesystem %#x: expected remote=%t", kind, remote)
		}
	}
}
