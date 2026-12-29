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

// A comparison can save unexpected changes before the rest of the tree is staged.
// Both use the same unlinked file and share reservations with concurrent backups.
type stagingFile struct {
	file      *os.File
	slots     *Slots
	directory string
	scratch   uint64
	offset    int64
}

func (b *Backup) stagingFile(directory string) stagingFile {
	return stagingFile{directory: directory, scratch: b.ScratchReserve, slots: b.Slots, file: nil, offset: 0}
}

func (s *stagingFile) reserve(size uint64) error {
	s.slots.mutex.Lock()
	defer s.slots.mutex.Unlock()

	free, err := workdir.Free(s.directory)
	if err != nil {
		return err
	}

	copying := s.slots.copying
	if free < s.scratch || free-s.scratch < copying || free-s.scratch-copying < size {
		return fmt.Errorf("%w: %d bytes needed, %d free in %s, %d reserved for scratch and %d for other backups",
			ErrSpace, size, free, s.directory, s.scratch, copying)
	}

	s.slots.copying += size

	return nil
}

// Once written, the filesystem accounts for these bytes.
func (s *stagingFile) release(size uint64) {
	s.slots.mutex.Lock()
	defer s.slots.mutex.Unlock()

	s.slots.copying -= size
}

func (b *Backup) reserve(ctx context.Context, target *stagingFile, size uint64) (bool, error) {
	if b.Staging != StagingAuto && b.Staging != StagingAlways {
		return false, nil
	}

	if b.Staging == StagingAuto && size > b.StagingLimit {
		b.Logger.InfoContext(ctx, "skipping staging", "reason", "over limit", "bytes", size, "limit", b.StagingLimit)

		return false, nil
	}

	err := target.reserve(size)
	if b.Staging == StagingAuto && errors.Is(err, ErrSpace) {
		b.Logger.InfoContext(ctx, "skipping staging", "reason", "insufficient space", "bytes", size)

		return false, nil
	}

	return err == nil, err
}

// stage returns whether the backup job can end before the upload.
func (b *Backup) stage(ctx context.Context, tree *plan) (bool, error) {
	size := tree.size()

	staged, err := b.reserve(ctx, &tree.cache, size)
	if err != nil || !staged {
		return false, err
	}
	defer tree.cache.release(size)

	started := time.Now()

	err = tree.cache.copyChanges(ctx, tree.files)
	if err != nil {
		return false, fmt.Errorf("copy the changes: %w", err)
	}

	b.Logger.InfoContext(ctx, "the changes are copied, so the backup job can end", "bytes", size,
		"duration", time.Since(started).Round(time.Millisecond))

	return true, nil
}

func (s *stagingFile) copyChanges(ctx context.Context, files []regionfs.File) error {
	for index := range files {
		if ctx.Err() != nil {
			return fmt.Errorf("stop: %w", context.Cause(ctx))
		}

		file := &files[index]
		if file.Content == nil {
			continue
		}

		data, err := file.Content()
		if err != nil {
			return err
		}

		err = s.write(file, data)
		if err != nil {
			return err
		}
	}

	return nil
}

func (s *stagingFile) write(file *regionfs.File, data []byte) error {
	if s.file == nil {
		target, err := os.CreateTemp(s.directory, "staging-*")
		if err != nil {
			return fmt.Errorf("create the staging file: %w", err)
		}

		// Without a name, it disappears with the process however it ends.
		err = os.Remove(target.Name())
		if err != nil {
			return errors.Join(err, target.Close())
		}

		s.file = target
	}

	_, err := s.file.WriteAt(data, s.offset)
	if err != nil {
		return fmt.Errorf("write the staging file: %w", err)
	}

	file.Content = nil
	file.Staged = io.NewSectionReader(s.file, s.offset, int64(len(data)))
	s.offset += int64(len(data))

	return nil
}
