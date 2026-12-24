package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/manifest"
)

// The variables of the largest known firmware take 64 MiB.
const maxStateFile = 128 << 20

var errStateFile = errors.New("unexpected file in the state of the domain")

// stateFile is a small file that belongs to the machine but not to its disks.
type stateFile struct {
	name string
	data []byte
}

// CheckState exercises the same file and size checks as a backup without retaining the contents.
func CheckState(ctx context.Context, domain hypervisor.Domain) error {
	_, err := readState(ctx, domain)

	return err
}

// readState reads the UEFI variables and the TPM. They are not part of the instant that libvirt freezes, so they are
// read as soon as the backup has started.
func readState(ctx context.Context, domain hypervisor.Domain) ([]stateFile, error) {
	if ctx.Err() != nil {
		return nil, fmt.Errorf("read the state: %w", context.Cause(ctx))
	}

	files := []stateFile{{name: manifest.DomainPath, data: []byte(domain.XML)}}

	if domain.Firmware != "" {
		data, err := readStateFile(filepath.Dir(domain.Firmware), filepath.Base(domain.Firmware))
		if err != nil {
			return nil, fmt.Errorf("read the UEFI variables: %w", err)
		}

		files = append(files, stateFile{name: manifest.FirmwarePath, data: data})
	}

	if domain.TPM == "" {
		return files, nil
	}

	names, directory, err := listTPM(domain.TPM)
	if err != nil {
		return nil, fmt.Errorf("list the state of the TPM: %w", err)
	}

	for _, name := range names {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("read the TPM: %w", context.Cause(ctx))
		}

		data, err := readStateFile(directory, name)
		if err != nil {
			return nil, fmt.Errorf("read the state of the TPM: %w", err)
		}

		files = append(files, stateFile{name: path.Join(manifest.TPMPath, name), data: data})
	}

	return files, nil
}

// listTPM returns the state files and the directory that contains them.
func listTPM(location string) ([]string, string, error) {
	information, err := os.Stat(location)
	if err != nil {
		return nil, "", fmt.Errorf("inspect it: %w", err)
	}

	if information.Mode().IsRegular() {
		return []string{filepath.Base(location)}, filepath.Dir(location), nil
	}

	var names []string

	err = fs.WalkDir(os.DirFS(location), ".", func(name string, entry fs.DirEntry, err error) error {
		// Hidden files are locks, and the ones that start with TMP are being written.
		if err == nil && entry.Type().IsRegular() && !strings.HasPrefix(entry.Name(), ".") &&
			!strings.HasPrefix(entry.Name(), "TMP") {
			names = append(names, name)
		}

		return err
	})
	if err != nil {
		return nil, "", fmt.Errorf("walk %s: %w", location, err)
	}

	return names, location, nil
}

// readStateFile does not leave the directory: QEMU can write there, and virtkeep can read files that QEMU cannot.
func readStateFile(directory, name string) ([]byte, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, fmt.Errorf("open the directory: %w", err)
	}

	data, err := readRegular(root, name)

	return data, errors.Join(err, root.Close())
}

func readRegular(root *os.Root, name string) ([]byte, error) {
	information, err := root.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("inspect the file: %w", err)
	}

	if !information.Mode().IsRegular() || information.Size() > maxStateFile {
		return nil, fmt.Errorf("%w: %s, %v, %d bytes", errStateFile, name, information.Mode(), information.Size())
	}

	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open the file: %w", err)
	}

	opened, err := file.Stat()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("inspect the open file: %w", err), file.Close())
	}

	if !opened.Mode().IsRegular() || !os.SameFile(information, opened) || opened.Size() > maxStateFile {
		return nil, errors.Join(fmt.Errorf("%w: %s changed before opening", errStateFile, name), file.Close())
	}

	data, err := readStateData(file, maxStateFile)

	err = errors.Join(err, file.Close())
	if err != nil {
		return nil, fmt.Errorf("read the file: %w", err)
	}

	return data, nil
}

func readStateData(file io.Reader, limit int64) ([]byte, error) {
	// State can grow after Stat. An extra byte distinguishes an exact fit from a truncated read.
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read the state: %w", err)
	}

	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: state exceeds %d bytes", errStateFile, limit)
	}

	return data, nil
}
