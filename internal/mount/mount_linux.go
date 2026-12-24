// Package mount handles the FUSE file systems of virtkeep.
package mount

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const detachTimeout = 10 * time.Second

// ClearStale detaches the mounts that killed processes left behind.
func ClearStale(ctx context.Context, directory string) error {
	for {
		mounted, err := IsPoint(directory)
		if err != nil || !mounted {
			return err
		}

		err = Detach(ctx, directory)
		if err != nil {
			return fmt.Errorf("detach the stale mount on %s: %w", directory, err)
		}
	}
}

// IsPoint reports whether something is mounted on the directory. It compares devices because the error of a dead mount
// is not reliable: while the kernel still has its attributes in the cache, it answers as if the mount were alive.
func IsPoint(directory string) (bool, error) {
	var own, parent syscall.Stat_t

	err := syscall.Stat(filepath.Dir(directory), &parent)
	if err != nil {
		return false, fmt.Errorf("inspect the parent of %s: %w", directory, err)
	}

	err = syscall.Stat(directory, &own)
	if errors.Is(err, syscall.ENOTCONN) {
		return true, nil
	}

	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", directory, err)
	}

	return own.Dev != parent.Dev, nil
}

// Detach removes a file system at once from the tree of directories. The kernel frees it when nobody uses it.
func Detach(ctx context.Context, directory string) error {
	if os.Geteuid() == 0 {
		err := syscall.Unmount(directory, syscall.MNT_DETACH)
		if err != nil {
			return fmt.Errorf("umount: %w", err)
		}

		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, detachTimeout)
	defer cancel()

	//nolint:gosec // The directory is the private mount point, passed as a separate argument.
	output, err := exec.CommandContext(ctx, "fusermount3", "-u", "-z", "--", directory).CombinedOutput()
	if err != nil {
		return fmt.Errorf("fusermount3: %w: %s", err, output)
	}

	return nil
}
