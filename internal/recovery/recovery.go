// Package recovery rebuilds disks from the repository.
package recovery

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/region"
)

const privateMode = 0o700

var errContent = errors.New("the snapshot does not match its manifest")

// Repository reads the snapshots. The implementation is in the restic package.
type Repository interface {
	Dump(ctx context.Context, snapshotID, name string, output io.Writer) error
}

// Disk writes a disk of a snapshot to a new raw image.
func Disk(ctx context.Context, repository Repository, snapshotID, name, destination string) error {
	description, err := describe(ctx, repository, snapshotID)
	if err != nil {
		return err
	}

	disk, err := description.Disk(name)
	if err != nil {
		return fmt.Errorf("snapshot %s: %w", snapshotID, err)
	}

	return create(ctx, repository, snapshotID, disk, destination)
}

// Machine writes the disks, the definition, the UEFI variables and the TPM of a snapshot to a new directory.
func Machine(ctx context.Context, repository Repository, snapshotID, directory string) error {
	description, err := describe(ctx, repository, snapshotID)
	if err != nil {
		return err
	}

	err = os.Mkdir(directory, privateMode)
	if err != nil {
		return fmt.Errorf("create the destination: %w", err)
	}

	err = fillDirectory(ctx, repository, snapshotID, description, directory)
	if err != nil {
		// The directory is new, so everything in it comes from this unfinished restore.
		return errors.Join(err, os.RemoveAll(directory))
	}

	return nil
}

func fillDirectory(
	ctx context.Context, repository Repository, snapshotID string, description manifest.Manifest, directory string,
) error {
	for _, disk := range description.Disks {
		err := create(ctx, repository, snapshotID, disk, filepath.Join(directory, disk.Name+".raw"))
		if err != nil {
			return fmt.Errorf("disk %s: %w", disk.Name, err)
		}
	}

	root, err := os.OpenRoot(directory)
	if err != nil {
		return fmt.Errorf("open the destination: %w", err)
	}

	err = dumpTar(ctx, repository, snapshotID, manifest.Root, func(archive *tar.Reader) error {
		return extractState(archive, root)
	})

	return errors.Join(err, root.Close())
}

func describe(ctx context.Context, repository Repository, snapshotID string) (manifest.Manifest, error) {
	var encoded bytes.Buffer

	err := repository.Dump(ctx, snapshotID, "/"+manifest.Path, &encoded)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("read the manifest: %w", err)
	}

	description, err := manifest.Decode(encoded.Bytes())
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("snapshot %s: %w", snapshotID, err)
	}

	return description, nil
}

func create(
	ctx context.Context, repository Repository, snapshotID string, disk manifest.Disk, destination string,
) error {
	//nolint:gosec // The operator chooses the destination, and O_EXCL never follows or replaces an existing path.
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create the image: %w", err)
	}

	err = fill(ctx, repository, snapshotID, disk, output)
	if err != nil {
		// An image that looks finished but is not must not stay behind.
		return errors.Join(err, output.Close(), os.Remove(destination))
	}

	err = output.Close()
	if err != nil {
		return fmt.Errorf("close the image: %w", err)
	}

	return nil
}

func fill(ctx context.Context, repository Repository, snapshotID string, disk manifest.Disk, output *os.File) error {
	// The absent regions stay as holes, which read as zeros.
	size := disk.Size
	if size > math.MaxInt64 {
		return fmt.Errorf("%w: size of %s", errContent, disk.Name)
	}

	err := output.Truncate(int64(size))
	if err != nil {
		return fmt.Errorf("size the image: %w", err)
	}

	if disk.Present() > 0 {
		err = copyRegions(ctx, repository, snapshotID, disk, output)
		if err != nil {
			return err
		}
	}

	err = output.Sync()
	if err != nil {
		return fmt.Errorf("flush the image: %w", err)
	}

	return nil
}

func copyRegions(
	ctx context.Context, repository Repository, snapshotID string, disk manifest.Disk, output io.WriterAt,
) error {
	return dumpTar(ctx, repository, snapshotID, region.Root+"/"+disk.Name, func(archive *tar.Reader) error {
		return extract(archive, disk, output)
	})
}

// dumpTar passes a directory of the snapshot to a function that has to read the whole archive.
func dumpTar(
	ctx context.Context, repository Repository, snapshotID, directory string, consume func(*tar.Reader) error,
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	reader, writer := io.Pipe()
	finished := make(chan error, 1)

	go func() {
		err := repository.Dump(ctx, snapshotID, "/"+directory, writer)
		finished <- errors.Join(err, writer.CloseWithError(err))
	}()

	err := consume(tar.NewReader(reader))
	if err == nil {
		// The archive ends before its padding, which must be consumed or the writer would fail.
		_, err = io.Copy(io.Discard, reader)
	}

	if err != nil {
		cancel()
	}

	return errors.Join(err, reader.CloseWithError(err), <-finished)
}

// extractState writes the files that are not disks. Their names are relative to the directory of the metadata.
func extractState(archive *tar.Reader, root *os.Root) error {
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read the archive: %w", err)
		}

		if header.Typeflag != tar.TypeReg {
			continue
		}

		name, found := strings.CutPrefix(header.Name, manifest.Root+"/")
		if !found || !fs.ValidPath(name) || header.Size < 0 {
			return fmt.Errorf("%w: unexpected file %s", errContent, header.Name)
		}

		err = writeState(archive, root, name, header.Size)
		if err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
}

func writeState(archive io.Reader, root *os.Root, name string, size int64) error {
	err := root.MkdirAll(path.Dir(name), privateMode)
	if err != nil {
		return fmt.Errorf("create the directory: %w", err)
	}

	output, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create the file: %w", err)
	}

	_, err = io.CopyN(output, archive, size)

	return errors.Join(err, output.Sync(), output.Close())
}

// extract writes every region of the archive in its place and requires exactly the ones in the manifest.
func extract(archive *tar.Reader, disk manifest.Disk, output io.WriterAt) error {
	written := make(region.Set)

	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("read the archive: %w", err)
		}

		if header.Typeflag != tar.TypeReg {
			continue
		}

		index, err := place(header, disk, written)
		if err != nil {
			return err
		}

		offset := disk.Layout().Offset(index)
		if offset > math.MaxInt64 {
			return fmt.Errorf("%w: position of %s", errContent, header.Name)
		}

		_, err = io.CopyN(io.NewOffsetWriter(output, int64(offset)), archive, header.Size)
		if err != nil {
			return fmt.Errorf("write region %d: %w", index, err)
		}

		written[index] = struct{}{}
	}

	if uint64(len(written)) != disk.Present() {
		return fmt.Errorf("%w: %d of %d regions of %s", errContent, len(written), disk.Present(), disk.Name)
	}

	return nil
}

// place validates an archive entry, because its name decides where it is written.
func place(header *tar.Header, disk manifest.Disk, written region.Set) (uint64, error) {
	name, index, err := region.ParsePath(header.Name)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errContent, err)
	}

	layout := disk.Layout()
	if name != disk.Name || index >= layout.Count() || disk.IsAbsent(index) || written.Has(index) {
		return 0, fmt.Errorf("%w: unexpected file %s", errContent, header.Name)
	}

	if header.Size < 0 || uint64(header.Size) != layout.Length(index) {
		return 0, fmt.Errorf("%w: %s has %d bytes", errContent, header.Name, header.Size)
	}

	return index, nil
}
