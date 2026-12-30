// Package workdir has what the backups and the trial restores share of the working directory.
package workdir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ErrLocked reports that another process has the lock.
var ErrLocked = errors.New("another process is using it")

// QEMU, which can be another user, goes through the working directory.
const mode = 0o711

var errBlockSize = errors.New("unknown block size")

// Create creates the directory that all the machines share. An existing one belongs to the administrator, so its
// permissions are not changed.
func Create(path string) error {
	err := checkDirectory(path)
	if !errors.Is(err, os.ErrNotExist) || path == filepath.Dir(path) {
		return err
	}

	err = Create(filepath.Dir(path))
	if err != nil {
		return err
	}

	err = os.Mkdir(path, mode) //nolint:gosec // QEMU needs to traverse the shared directory.
	if errors.Is(err, os.ErrExist) {
		// Another backup created the directory. Only the creator sets permissions.
		return checkDirectory(path)
	}

	if err == nil {
		err = os.Chmod(path, mode) //nolint:gosec // The umask can remove traversal permission at every level.
	}

	if err != nil {
		return fmt.Errorf("create the working directory: %w", err)
	}

	return nil
}

func checkDirectory(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("prepare the working directory: %w", err)
	}

	if !info.IsDir() {
		return fmt.Errorf("%s: %w", path, syscall.ENOTDIR)
	}

	return nil
}

// Free returns how many bytes a program without privileges can write in the file system of a path.
func Free(path string) (uint64, error) {
	var stat syscall.Statfs_t

	err := syscall.Statfs(path, &stat)
	if err != nil {
		return 0, fmt.Errorf("check the free space of %s: %w", path, err)
	}

	// Bsize is only the preferred size of a transfer, and some file systems report another one.
	if stat.Frsize <= 0 {
		return 0, fmt.Errorf("check the free space of %s: %w", path, errBlockSize)
	}

	return stat.Bavail * uint64(stat.Frsize), nil
}

// Lock locks an open file or directory until Unlock, or fails at once with ErrLocked.
func Lock(file *os.File) error {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = ErrLocked
	}

	if err != nil {
		return fmt.Errorf("lock %s: %w", file.Name(), err)
	}

	return nil
}

// Unlock releases the lock and closes the file. Closing is not enough while a process that is being started has a copy
// of the descriptor.
func Unlock(file *os.File) error {
	err := errors.Join(syscall.Flock(int(file.Fd()), syscall.LOCK_UN), file.Close())
	if err != nil {
		return fmt.Errorf("unlock %s: %w", file.Name(), err)
	}

	return nil
}
