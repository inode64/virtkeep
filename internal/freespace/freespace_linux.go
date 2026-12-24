// Package freespace measures the file systems.
package freespace

import (
	"errors"
	"fmt"
	"syscall"
)

var errBlockSize = errors.New("unknown block size")

// At returns how many bytes a program without privileges can write in the file system of a path.
func At(path string) (uint64, error) {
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
