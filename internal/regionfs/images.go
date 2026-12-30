package regionfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/region"
)

// The largest read that the kernel sends.
const readSize = 1 << 20

var (
	errSize = errors.New("a region does not have the expected size")
	errKind = errors.New("a region is not a regular file in its own directory")
)

// image is a disk that is put together from its regions when somebody reads it.
type image struct {
	fs.Inode

	report func(error)
	// directory contains the tree of the snapshot.
	directory string
	disk      manifest.Disk
}

var (
	_ fs.NodeGetattrer = (*image)(nil)
	_ fs.NodeOpener    = (*image)(nil)
	_ fs.NodeReader    = (*image)(nil)
)

// Getattr describes the file.
func (i *image) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode, out.Size = fileMode, i.disk.Size

	return fs.OK
}

// Open rejects the writes.
//
//nolint:ireturn // The signature belongs to the fs.NodeOpener interface.
func (*image) Open(_ context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if flags&syscall.O_ACCMODE != syscall.O_RDONLY {
		return nil, 0, syscall.EROFS
	}

	return nil, fuse.FOPEN_KEEP_CACHE, fs.OK
}

// Read returns a part of the disk.
//
//nolint:ireturn // The signature belongs to the fs.NodeReader interface.
func (i *image) Read(_ context.Context, _ fs.FileHandle, buffer []byte, offset int64) (
	fuse.ReadResult, syscall.Errno,
) {
	if offset < 0 {
		return nil, syscall.EINVAL
	}

	count, err := i.fill(buffer, uint64(offset))
	if err != nil {
		i.report(fmt.Errorf("read the disk %s at %d: %w", i.disk.Name, offset, err))

		return nil, syscall.EIO
	}

	return fuse.ReadResultData(buffer[:count]), fs.OK
}

func (i *image) fill(buffer []byte, offset uint64) (int, error) {
	layout := i.disk.Layout()
	done := 0

	for done < len(buffer) && offset < layout.DiskSize {
		index := offset / layout.RegionSize
		start := offset - layout.Offset(index)
		part := buffer[done:]
		part = part[:min(uint64(len(part)), layout.Length(index)-start)]

		if i.disk.IsAbsent(index) {
			clear(part)
		} else {
			err := i.load(part, index, start)
			if err != nil {
				return 0, err
			}
		}

		done += len(part)
		offset += uint64(len(part))
	}

	return done, nil
}

// load reads from the file of the region. The kernel and restic have their own caches.
func (i *image) load(part []byte, index, start uint64) error {
	file, err := openRegion(i.directory, region.Path(i.disk.Name, index))
	if err != nil {
		return err
	}

	information, err := file.Stat()
	if err == nil && uint64(information.Size()) != i.disk.Layout().Length(index) { //nolint:gosec // Never negative.
		err = errSize
	}

	if err == nil {
		_, err = file.ReadAt(part, int64(start)) //nolint:gosec // It is less than the size of a region.
	}

	if errors.Is(err, io.EOF) {
		err = errSize
	}

	return errors.Join(err, file.Close())
}

func openRegion(directory, path string) (*os.File, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, fmt.Errorf("open the snapshot: %w", err)
	}

	file, err := openRegular(root, path)

	return file, errors.Join(err, root.Close())
}

// openRegular only finds what the listing of the snapshot counts, which are regular files. If somebody changed the
// backup, a link would show another part of it where a region is lost, and a pipe would never answer.
func openRegular(root *os.Root, path string) (*os.File, error) {
	name, rest, nested := strings.Cut(path, "/")

	information, err := root.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("find the region: %w", err)
	}

	if nested != information.IsDir() || !nested && !information.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", errKind, name)
	}

	if !nested {
		var file *os.File

		file, err = root.Open(name)
		if err != nil {
			return nil, fmt.Errorf("open the region: %w", err)
		}

		return file, nil
	}

	inner, err := root.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("open the directory of the region: %w", err)
	}

	file, err := openRegular(inner, rest)

	return file, errors.Join(err, inner.Close())
}

// ImageName is the name of the file that ServeImages shows for a disk.
func ImageName(disk manifest.Disk) string { return disk.Name + ".raw" }

// ServeImages shows each disk as a file until it is unmounted or the context ends. The source is a directory with the
// tree that Mount described. The report receives the reason of every failed read.
func ServeImages(ctx context.Context, target, source string, disks []manifest.Disk, report func(error)) error {
	root := new(directory)

	options := readOnly("nosuid", "nodev", "noexec")
	options.MaxReadAhead = readSize
	options.UID, options.GID = uint32(os.Geteuid()), uint32(os.Getegid()) //nolint:gosec // Never negative on Linux.
	options.OnAdd = func(ctx context.Context) {
		for _, disk := range disks {
			file := new(image)
			file.disk, file.directory, file.report = disk, source, report

			root.AddChild(ImageName(disk), root.NewPersistentInode(ctx, file, attributes(fuse.S_IFREG)), false)
		}
	}

	server, err := fs.Mount(target, root, options)
	if err != nil {
		return fmt.Errorf("show the disks on %s: %w", target, err)
	}

	unmounted := make(chan struct{})

	go func() {
		defer close(unmounted)

		server.Wait()
	}()

	select {
	case <-unmounted:
		return nil
	case <-ctx.Done():
		return unmount(ctx, server, target)
	}
}
