package job

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/inode64/virtkeep/internal/freespace"
	"github.com/inode64/virtkeep/internal/regionfs"
)

var errStaging = errors.New("staging must be never, auto or always")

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
	switch value := Staging(text); value {
	case StagingNever, StagingAuto, StagingAlways:
		*s = value

		return nil
	default:
		return fmt.Errorf("%w: %q", errStaging, text)
	}
}

// MarshalText is the opposite of UnmarshalText.
func (s Staging) MarshalText() ([]byte, error) { return []byte(s), nil }

// stages decides before reading anything, because the size of the changes is already known.
func (b *Backup) stages(directory string, size uint64) (bool, error) {
	if b.Staging != StagingAuto && b.Staging != StagingAlways {
		return false, nil
	}

	free, err := freespace.At(directory)
	if err != nil {
		return false, err
	}

	fits := free >= b.ScratchReserve && free-b.ScratchReserve >= size

	if b.Staging == StagingAlways && !fits {
		return false, fmt.Errorf("%w: the changes are %d bytes and there are %d free in %s, with %d reserved",
			ErrSpace, size, free, directory, b.ScratchReserve)
	}

	return fits && (b.Staging == StagingAlways || size <= b.StagingLimit), nil
}

// stage copies the content of the tree to a local file, unless it is better to read the machine directly. In that case
// there is no file. The caller has to close it after using the tree.
func (b *Backup) stage(ctx context.Context, space *workspace, tree plan) (*os.File, error) {
	size := tree.size()

	staged, err := b.stages(space.path, size)
	if err != nil || !staged {
		return nil, err
	}

	started := time.Now()

	file, err := os.CreateTemp(space.path, "staging-*")
	if err != nil {
		return nil, fmt.Errorf("create the staging file: %w", err)
	}

	// Without a name, it disappears with the process however it ends.
	err = errors.Join(os.Remove(file.Name()), copyChanges(ctx, tree, file))
	if err != nil {
		return nil, errors.Join(fmt.Errorf("copy the changes: %w", err), file.Close())
	}

	b.Logger.InfoContext(ctx, "the changes are copied, so the backup job can end", "bytes", size,
		"duration", time.Since(started).Round(time.Millisecond))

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

		length, err := move(&tree.files[index], target, offset)
		if err != nil {
			return err
		}

		offset += int64(length)
	}

	return nil
}

// move writes the content of a file of the tree, which from then on is read from there.
func move(file *regionfs.File, target *os.File, offset int64) (int, error) {
	data, err := file.Content()
	if err != nil {
		return 0, err
	}

	_, err = target.WriteAt(data, offset)
	if err != nil {
		return 0, fmt.Errorf("write the staging file: %w", err)
	}

	length := len(data)
	file.Content = func() ([]byte, error) {
		buffer := make([]byte, length)

		_, err := target.ReadAt(buffer, offset)
		if err != nil {
			return nil, fmt.Errorf("read the staging file: %w", err)
		}

		return buffer, nil
	}

	return length, nil
}
