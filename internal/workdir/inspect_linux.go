package workdir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/inode64/virtkeep/internal/mount"
)

// Scratch is the directory within a machine's workspace where libvirt puts the scratch files.
const Scratch = "scratch"

// Socket is the path within a machine's workspace of the socket that QEMU creates for each backup.
const Socket = "nbd/nbd.sock"

// Inspect checks the effective permissions of this process and reports the mount and available space.
func Inspect(path string) (string, uint64, error) {
	directory, err := existingDirectory(path)
	if err != nil {
		return "", 0, fmt.Errorf("inspect %s: %w", path, err)
	}

	err = unix.Faccessat(unix.AT_FDCWD, directory, unix.W_OK|unix.X_OK, unix.AT_EACCESS)
	if err != nil {
		return "", 0, fmt.Errorf("write in %s: %w", directory, err)
	}

	// Directory quotas can make less space available here than at the root of the mount.
	free, err := Free(directory)
	if err != nil {
		return "", 0, err
	}

	for directory != "/" {
		root, err := mountRoot(directory)
		if err != nil {
			return "", 0, fmt.Errorf("identify the mount of %s: %w", directory, err)
		}

		if root {
			break
		}

		directory = filepath.Dir(directory)
	}

	return directory, free, nil
}

// statx also recognizes bind mounts on the same device. Older kernels only expose the device change.
func mountRoot(directory string) (bool, error) {
	var stat unix.Statx_t

	err := unix.Statx(unix.AT_FDCWD, directory, 0, unix.STATX_TYPE, &stat)
	if errors.Is(err, unix.ENOSYS) || (err == nil && stat.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0) {
		return mount.IsPoint(directory)
	}

	if err != nil {
		return false, fmt.Errorf("stat %s: %w", directory, err)
	}

	return stat.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0, nil
}

// A first backup creates the missing directories. A dangling symlink, on the other hand, would prevent it.
func existingDirectory(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("expected an absolute path: %w", fs.ErrInvalid)
	}

	for {
		_, err := os.Lstat(path)
		if !errors.Is(err, fs.ErrNotExist) {
			break
		}

		path = filepath.Dir(path)
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("inspect %s: %w", resolved, err)
	}

	if !info.IsDir() {
		return "", fmt.Errorf("%s: %w", resolved, unix.ENOTDIR)
	}

	return resolved, nil
}

// CheckTraversal checks the existing parents of a workspace. Backup creates the remaining directories with
// traversal permission and prepares the private workspace itself for this user.
func CheckTraversal(path string, uid, gid int) error {
	directory, err := existingDirectory(path)
	if err != nil {
		return err
	}

	// Check the path to the link as well as the resolved path to its target.
	err = checkParents(directory, uid, gid)
	if err != nil || directory == path {
		return err
	}

	return checkParents(filepath.Clean(path), uid, gid)
}

func checkParents(path string, uid, gid int) error {
	for current := path; ; current = filepath.Dir(current) {
		var stat unix.Stat_t

		err := unix.Stat(current, &stat)
		if err == nil && !canTraverse(&stat, uid, gid) {
			return fmt.Errorf("QEMU user %d:%d cannot traverse %s: %w", uid, gid, current, fs.ErrPermission)
		}

		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("inspect %s: %w", current, err)
		}

		if current == "/" {
			return nil
		}
	}
}

func canTraverse(stat *unix.Stat_t, uid, gid int) bool {
	switch {
	case uid == 0:
		return true
	case uid == int(stat.Uid):
		return stat.Mode&unix.S_IXUSR != 0
	case gid == int(stat.Gid):
		return stat.Mode&unix.S_IXGRP != 0
	default:
		return stat.Mode&unix.S_IXOTH != 0
	}
}
