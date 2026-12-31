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
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/region"
)

const (
	privateMode = 0o700
	passMode    = 0o711
	converter   = "qemu-img"
)

var errContent = errors.New("the snapshot does not match its manifest")

// Repository reads the snapshots. The implementation is in the restic package.
type Repository interface {
	Dump(ctx context.Context, snapshotID, name string, output io.Writer) error
}

// The formats of the restored images.
const (
	FormatRaw   = "raw"
	FormatQCOW2 = "qcow2"
)

// DiskRequest selects a disk of a snapshot and where to write it.
type DiskRequest struct {
	Snapshot    string
	Disk        string
	Destination string
	Format      string
}

// Disk writes a disk of a snapshot to a new image.
func Disk(ctx context.Context, repository Repository, request DiskRequest) error {
	description, err := manifest.Read(ctx, repository, request.Snapshot)
	if err != nil {
		return err
	}

	disk, err := description.Disk(request.Disk)
	if err != nil {
		return fmt.Errorf("snapshot %s: %w", request.Snapshot, err)
	}

	return create(ctx, repository, request, disk)
}

// DisksRequest selects some disks of a snapshot and where to write them.
type DisksRequest struct {
	Snapshot string
	// Directory must not exist.
	Directory string
	Format    string
	Disks     []string
}

// Disks writes some disks of a snapshot to a new directory, with the names that they have in a restored machine.
func Disks(ctx context.Context, repository Repository, request DisksRequest) error {
	description, err := manifest.Read(ctx, repository, request.Snapshot)
	if err != nil {
		return err
	}

	selected, err := selectDisks(description, request.Disks)
	if err != nil {
		return fmt.Errorf("snapshot %s: %w", request.Snapshot, err)
	}

	return inNewDirectory(request.Directory, func() error {
		return createAll(ctx, repository, request, selected)
	})
}

func selectDisks(description manifest.Manifest, names []string) ([]manifest.Disk, error) {
	if len(names) == 0 {
		return description.Disks, nil
	}

	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		wanted[name] = true
	}

	selected := make([]manifest.Disk, 0, len(wanted))
	for _, disk := range description.Disks {
		if wanted[disk.Name] {
			selected = append(selected, disk)
			delete(wanted, disk.Name)
		}
	}

	for _, name := range names {
		if wanted[name] {
			_, err := description.Disk(name)

			return nil, err
		}
	}

	return selected, nil
}

func createAll(ctx context.Context, repository Repository, request DisksRequest, disks []manifest.Disk) error {
	for _, disk := range disks {
		err := create(ctx, repository, DiskRequest{
			Snapshot: request.Snapshot, Disk: disk.Name, Format: request.Format,
			Destination: filepath.Join(request.Directory, disk.Name+"."+request.Format),
		}, disk)
		if err != nil {
			return fmt.Errorf("disk %s: %w", disk.Name, err)
		}
	}

	return nil
}

// inNewDirectory removes the directory if it cannot be filled.
func inNewDirectory(directory string, fill func() error) error {
	err := os.Mkdir(directory, privateMode)
	if err != nil {
		return fmt.Errorf("create the destination: %w", err)
	}

	err = fill()
	if err != nil {
		// The directory is new, so everything in it comes from this unfinished restore.
		return errors.Join(err, os.RemoveAll(directory))
	}

	// QEMU runs as another user and has to go through the directory. Its files are still private.
	err = os.Chmod(directory, passMode) //nolint:gosec // See above.
	if err != nil {
		return fmt.Errorf("let QEMU use the destination: %w", err)
	}

	return nil
}

// MachineRequest selects a snapshot and where to write the machine.
type MachineRequest struct {
	Snapshot string
	// Directory must not exist.
	Directory string
	Format    string
	// Name makes a copy with its own identity. When it is empty, the machine keeps the one it had.
	Name string
}

// Restored describes a restored machine.
type Restored struct {
	// Definition is what libvirt needs to define it.
	Definition string
	// TPM is the directory with the state of the emulated TPM, if there is one.
	TPM string
	// Missing describes the parts that the machine had and the backup does not.
	Missing []string
	// ImplicitTPM means libvirt will look up the TPM by UUID instead of using the extracted directory.
	ImplicitTPM bool
}

// Machine writes the disks, the definition, the UEFI variables and the TPM of a snapshot to a new directory. The
// definition refers to the new files; the original one is kept next to it.
func Machine(ctx context.Context, repository Repository, request MachineRequest) (Restored, error) {
	return restoreMachine(ctx, repository, request, true)
}

// Metadata writes only the definition, manifest, UEFI variables and TPM of a snapshot to a new directory, without
// restoring any disks.
func Metadata(ctx context.Context, repository Repository, request MachineRequest) (Restored, error) {
	return restoreMachine(ctx, repository, request, false)
}

func restoreMachine(
	ctx context.Context, repository Repository, request MachineRequest, withDisks bool,
) (Restored, error) {
	directory, err := filepath.Abs(request.Directory)
	if err != nil {
		return Restored{}, fmt.Errorf("locate the destination: %w", err)
	}

	request.Directory = directory

	description, err := manifest.Read(ctx, repository, request.Snapshot)
	if err != nil {
		return Restored{}, err
	}

	var restored Restored

	err = inNewDirectory(directory, func() error {
		restored, err = fillDirectory(ctx, repository, request, description, withDisks)

		return err
	})
	if err != nil {
		return Restored{}, err
	}

	return restored, nil
}

func fillDirectory(
	ctx context.Context, repository Repository, request MachineRequest, description manifest.Manifest, withDisks bool,
) (Restored, error) {
	names := make([]string, 0, len(description.Disks))

	for _, disk := range description.Disks {
		names = append(names, disk.Name)
	}

	if withDisks {
		err := createAll(ctx, repository, DisksRequest{
			Snapshot: request.Snapshot, Disks: names, Directory: request.Directory, Format: request.Format,
		}, description.Disks)
		if err != nil {
			return Restored{}, err
		}
	}

	root, err := os.OpenRoot(request.Directory)
	if err != nil {
		return Restored{}, fmt.Errorf("open the destination: %w", err)
	}

	err = dump(ctx, repository, request.Snapshot, manifest.Root, func(header *tar.Header, content io.Reader) error {
		return extractState(header, content, root)
	})
	if err != nil {
		return Restored{}, errors.Join(err, root.Close())
	}

	restored, err := adapt(root, request, names)

	err = errors.Join(err, root.Close())
	if err != nil {
		return Restored{}, err
	}

	return restored, nil
}

// adapt replaces the definition with one for the restored files.
func adapt(root *os.Root, request MachineRequest, disks []string) (Restored, error) {
	const (
		current  = manifest.DomainFile
		original = "domain.original.xml"
	)

	definition, err := root.ReadFile(current)
	if err != nil {
		return Restored{}, fmt.Errorf("read the definition: %w", err)
	}

	places := layout{
		directory: request.Directory, format: request.Format, name: request.Name, disks: disks,
		firmware: exists(root, manifest.FirmwareFile), tpm: exists(root, manifest.TPMDirectory), implicitTPM: false,
	}

	text, missing, err := places.relocate(string(definition))
	if err != nil {
		return Restored{}, err
	}

	err = errors.Join(root.Rename(current, original), root.WriteFile(current, []byte(text), 0o600))
	if err != nil {
		return Restored{}, fmt.Errorf("write the definition: %w", err)
	}

	restored := Restored{Definition: text, Missing: missing, TPM: "", ImplicitTPM: places.implicitTPM}
	if places.tpm {
		restored.TPM = filepath.Join(request.Directory, manifest.TPMDirectory)
	}

	return restored, nil
}

func exists(root *os.Root, name string) bool {
	_, err := root.Stat(name)

	return err == nil
}

// create writes a new image. A qcow2 is written as raw first, because its regions come in the order of the repository.
func create(ctx context.Context, repository Repository, request DiskRequest, disk manifest.Disk) error {
	if request.Format == FormatRaw {
		return createRaw(ctx, repository, request.Snapshot, disk, request.Destination)
	}

	// Without it, the whole disk would be read for nothing.
	_, err := exec.LookPath(converter)
	if err != nil {
		return fmt.Errorf("convert the image: %w", err)
	}

	destination, err := filepath.Abs(request.Destination)
	if err != nil {
		return fmt.Errorf("locate the image: %w", err)
	}

	// It reserves the name, because the conversion replaces whatever exists.
	output, err := createImage(destination)
	if err != nil {
		return err
	}

	temporary := destination + ".partial"

	err = createRaw(ctx, repository, request.Snapshot, disk, temporary)
	if err != nil {
		return errors.Join(err, output.Close(), os.Remove(destination))
	}

	err = errors.Join(convert(ctx, temporary, destination), output.Sync(), output.Close(), os.Remove(temporary))
	if err != nil {
		return errors.Join(err, os.Remove(destination))
	}

	return nil
}

func createImage(destination string) (*os.File, error) {
	//nolint:gosec // The operator chooses the destination, and O_EXCL never follows or replaces an existing path.
	image, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create the image: %w", err)
	}

	return image, nil
}

func convert(ctx context.Context, source, destination string) error {
	//nolint:gosec // Both paths are absolute, so they cannot be taken for options or for another protocol.
	command := exec.CommandContext(ctx, converter, "convert", "-f", FormatRaw, "-O", FormatQCOW2, source, destination)

	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("convert the image: %w: %s", err, bytes.TrimSpace(output))
	}

	return nil
}

func createRaw(
	ctx context.Context, repository Repository, snapshotID string, disk manifest.Disk, destination string,
) error {
	output, err := createImage(destination)
	if err != nil {
		return err
	}

	err = errors.Join(fill(ctx, repository, snapshotID, disk, output), output.Close())
	if err != nil {
		// An image that looks finished but is not must not stay behind.
		return fmt.Errorf("write the image: %w", errors.Join(err, os.Remove(destination)))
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

// copyRegions writes every region in its place and requires exactly the ones in the manifest.
func copyRegions(
	ctx context.Context, repository Repository, snapshotID string, disk manifest.Disk, output io.WriterAt,
) error {
	written := make(region.Set)

	err := dump(
		ctx,
		repository,
		snapshotID,
		region.Root+"/"+disk.Name,
		func(header *tar.Header, content io.Reader) error {
			// A negative size is too large when it has no sign.
			index, err := place(header.Name, uint64(header.Size), disk, written) //nolint:gosec // See above.
			if err != nil {
				return err
			}

			offset := disk.Layout().Offset(index)
			if offset > math.MaxInt64 {
				return fmt.Errorf("%w: position of %s", errContent, header.Name)
			}

			_, err = io.CopyN(io.NewOffsetWriter(output, int64(offset)), content, header.Size)
			if err != nil {
				return fmt.Errorf("write region %d: %w", index, err)
			}

			written[index] = struct{}{}

			return nil
		},
	)
	if err != nil {
		return err
	}

	return requireAll(disk, written)
}

// dump passes every regular file of a directory of the snapshot to a function.
func dump(
	ctx context.Context, repository Repository, snapshotID, directory string,
	visit func(header *tar.Header, content io.Reader) error,
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	reader, writer := io.Pipe()
	finished := make(chan error, 1)

	go func() {
		err := repository.Dump(ctx, snapshotID, "/"+directory, writer)
		finished <- errors.Join(err, writer.CloseWithError(err))
	}()

	err := eachFile(tar.NewReader(reader), visit)
	if err == nil {
		// The archive ends before its padding, which must be consumed or the writer would fail.
		_, err = io.Copy(io.Discard, reader)
	}

	if err != nil {
		cancel()
	}

	return errors.Join(err, reader.CloseWithError(err), <-finished)
}

func eachFile(archive *tar.Reader, visit func(header *tar.Header, content io.Reader) error) error {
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

		err = visit(header, archive)
		if err != nil {
			return err
		}
	}
}

// extractState writes a file that is not a disk. Its name is relative to the directory of the metadata.
func extractState(header *tar.Header, content io.Reader, root *os.Root) error {
	name, found := strings.CutPrefix(header.Name, manifest.Root+"/")
	if !found || !fs.ValidPath(name) || header.Size < 0 {
		return unexpectedFile(header.Name)
	}

	err := writeState(content, root, name, header.Size)
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}

	return nil
}

func writeState(content io.Reader, root *os.Root, name string, size int64) error {
	err := root.MkdirAll(path.Dir(name), privateMode)
	if err != nil {
		return fmt.Errorf("create the directory: %w", err)
	}

	if strings.HasPrefix(name, manifest.TPMDirectory+"/") {
		// For an explicit source libvirt gives swtpm the files, but it must also reach them.
		for directory := path.Dir(name); directory != "."; directory = path.Dir(directory) {
			err = root.Chmod(directory, passMode)
			if err != nil {
				return fmt.Errorf("let swtpm traverse %s: %w", directory, err)
			}
		}
	}

	output, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create the file: %w", err)
	}

	_, err = io.CopyN(output, content, size)

	return errors.Join(err, output.Sync(), output.Close())
}

func requireAll(disk manifest.Disk, found region.Set) error {
	if uint64(len(found)) != disk.Present() {
		return fmt.Errorf("%w: %d of %d regions of %s", errContent, len(found), disk.Present(), disk.Name)
	}

	return nil
}

// place validates a file of the snapshot, because its name decides where it is written.
func place(file string, size uint64, disk manifest.Disk, known region.Set) (uint64, error) {
	name, index, err := region.ParsePath(file)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errContent, err)
	}

	if name != disk.Name || !expectedRegion(index, disk, known) {
		return 0, unexpectedFile(file)
	}

	if size != disk.Layout().Length(index) {
		return 0, wrongSize(file, size)
	}

	return index, nil
}

func wrongSize(file string, size uint64) error {
	return fmt.Errorf("%w: %s has %d bytes", errContent, file, size)
}

func expectedRegion(index uint64, disk manifest.Disk, known region.Set) bool {
	return index < disk.Layout().Count() && !disk.IsAbsent(index) && !known.Has(index)
}

func unexpectedFile(file string) error {
	return fmt.Errorf("%w: unexpected file %s", errContent, file)
}
