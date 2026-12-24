// Package workdir has what the backups and the trial restores share of the working directory.
package workdir

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ErrLocked reports that another process has the lock.
var ErrLocked = errors.New("another process is using it")

var errBlockSize = errors.New("unknown block size")

// Free returns how many bytes a program without privileges can write in the file system of a path.
func Free(path string) (uint64, error) {
	var stat syscall.Statfs_t

	err := syscall.Statfs(path, &stat)
	if err != nil {
		return 0, fmt.Errorf("check the free space of %s: %w", path, err)
	}

	if stat.Bsize <= 0 {
		return 0, fmt.Errorf("check the free space of %s: %w", path, errBlockSize)
	}

	return stat.Bavail * uint64(stat.Bsize), nil
}

// Lock locks an open file or directory until it is closed, or fails at once with ErrLocked.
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
