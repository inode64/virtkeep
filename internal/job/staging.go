package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/inode64/virtkeep/internal/regionfs"
	"github.com/inode64/virtkeep/internal/workdir"
)

// Staging says if the changed regions are copied to a local file before restic stores them. Until the backup job ends,
// QEMU keeps the old content of everything that the machine overwrites, so a slow repository must not hold it.
type Staging string

const (
	// StagingNever reads the machine at the pace of the repository.
	StagingNever Staging = "never"
	// StagingAuto copies the regions if they fit in the limit and in the free space.
	StagingAuto Staging = "auto"
	// StagingAlways fails when there is no space.
	StagingAlways Staging = "always"
)

// UnmarshalText reads the value from an option or from the configuration file.
func (s *Staging) UnmarshalText(text []byte) error {
	return choose(s, text, StagingNever, StagingAuto, StagingAlways)
}

// MarshalText is the opposite of UnmarshalText.
func (s Staging) MarshalText() ([]byte, error) { return []byte(s), nil }

// reserve decides before reading anything, because the size of the changes is already known. If they are copied, their
// space is not offered to other backups until the caller releases it.
func (b *Backup) reserve(directory string, size uint64) (bool, error) {
	if b.Staging != StagingAuto && b.Staging != StagingAlways {
		return false, nil
	}

	b.Slots.mutex.Lock()
	defer b.Slots.mutex.Unlock()

	free, err := workdir.Free(directory)
	if err != nil {
		return false, err
	}

	reserved := b.ScratchReserve + b.Slots.copying
	fits := free >= reserved && free-reserved >= size

	if b.Staging == StagingAlways && !fits {
		return false, fmt.Errorf("%w: the changes are %d bytes and there are %d free in %s, with %d reserved",
			ErrSpace, size, free, directory, reserved)
	}

	staged := fits && (b.Staging == StagingAlways || size <= b.StagingLimit)
	if staged {
		b.Slots.copying += size
	}

	return staged, nil
}

// release is called when the copy has ended: from then on, the free space already tells what it takes.
func (b *Backup) release(size uint64) {
	b.Slots.mutex.Lock()
	defer b.Slots.mutex.Unlock()

	b.Slots.copying -= size
}

// stage copies the content of the tree to a local file, unless it is better to read the machine directly. In that case
// there is no file. The caller has to close it after using the tree.
func (b *Backup) stage(ctx context.Context, space *workspace, tree plan) (*os.File, error) {
	size := tree.size()

	staged, err := b.reserve(space.path, size)
	if err != nil || !staged {
		return nil, err
	}
	defer b.release(size)

	started := time.Now()

	file, err := stagingFile(space.path)
	if err != nil {
		return nil, err
	}

	err = copyChanges(ctx, tree, file)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("copy the changes: %w", err), file.Close())
	}

	b.Logger.InfoContext(ctx, "the changes are copied, so the backup job can end", "bytes", size,
		"duration", time.Since(started).Round(time.Millisecond))

	return file, nil
}

func stagingFile(directory string) (*os.File, error) {
	file, err := os.CreateTemp(directory, "staging-*")
	if err != nil {
		return nil, fmt.Errorf("create the staging file: %w", err)
	}

	// Without a name, it disappears with the process however it ends.
	err = os.Remove(file.Name())
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}

	return file, nil
}

func copyChanges(ctx context.Context, tree plan, target *os.File) error {
	var offset int64

	for index := range tree.files {
		if ctx.Err() != nil {
			return fmt.Errorf("stop: %w", context.Cause(ctx))
		}

		if tree.files[index].Content == nil {
			continue
		}

		data, err := tree.files[index].Content()
		if err != nil {
			return err
		}

		err = move(&tree.files[index], target, offset, data)
		if err != nil {
			return err
		}

		offset += int64(len(data))
	}

	return nil
}

// move writes the content of a file of the tree, which from then on is read from there.
func move(file *regionfs.File, target *os.File, offset int64, data []byte) error {
	_, err := target.WriteAt(data, offset)
	if err != nil {
		return fmt.Errorf("write the staging file: %w", err)
	}

	file.Content = nil
	file.Staged = io.NewSectionReader(target, offset, int64(len(data)))

	return nil
}
