package job

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/restic"
	"github.com/inode64/virtkeep/internal/workdir"
)

const (
	privateMode = 0o700
	// QEMU can go through these directories, but not list them.
	groupMode = 0o710
	baseMode  = 0o711
)

// ErrBusy reports that another process is backing up the same domain.
var ErrBusy = errors.New("another backup of the domain is running")

// workspace is the private directory of a domain, locked while it is in use.
type workspace struct {
	lock *os.File
	path string
}

func openWorkspace(base string, domain hypervisor.Domain) (*workspace, error) {
	space := &workspace{path: filepath.Join(base, domain.UUID.String()), lock: nil}

	err := createBase(base)
	if err != nil {
		return nil, err
	}

	err = createDirectory(space.path, privateMode)
	if err != nil {
		return nil, err
	}

	space.lock, err = os.OpenFile(filepath.Join(space.path, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the lock: %w", err)
	}

	err = workdir.Lock(space.lock)
	if errors.Is(err, workdir.ErrLocked) {
		err = ErrBusy
	}

	if err != nil {
		return nil, errors.Join(err, space.lock.Close())
	}

	err = space.prepare(domain.Owner)
	if err != nil {
		return nil, errors.Join(err, space.lock.Close())
	}

	return space, nil
}

// prepare creates the directories of the workspace and lets QEMU use the ones it needs when it runs as another user:
// it creates the socket itself, but only opens the scratch files, which libvirt creates.
func (w *workspace) prepare(owner *hypervisor.Owner) error {
	for _, directory := range []string{filepath.Dir(w.socket()), w.scratch(), w.tree()} {
		err := createDirectory(directory, privateMode)
		if err != nil {
			return err
		}
	}

	if owner == nil {
		return nil
	}

	err := os.Chown(filepath.Dir(w.socket()), owner.UID, owner.GID)

	for _, directory := range []string{w.path, w.scratch()} {
		//nolint:gosec // QEMU has to go through them, and nobody outside its group can.
		err = errors.Join(err, os.Chown(directory, os.Geteuid(), owner.GID), os.Chmod(directory, groupMode))
	}

	if err != nil {
		return fmt.Errorf("let QEMU use the working directory: %w", err)
	}

	return nil
}

// createBase creates the directory that all the domains share. An existing one belongs to the administrator, so its
// permissions are not changed.
func createBase(base string) error {
	_, err := os.Stat(base)
	if err == nil {
		return nil
	}

	//nolint:gosec // QEMU has to go through it, and the directories inside are private.
	err = errors.Join(os.MkdirAll(base, baseMode), os.Chmod(base, baseMode))
	if err != nil {
		return fmt.Errorf("create the working directory: %w", err)
	}

	return nil
}

func createDirectory(path string, mode fs.FileMode) error {
	err := os.Mkdir(path, mode)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("prepare the working directory: %w", err)
	}

	return nil
}

func (w *workspace) socket() string { return filepath.Join(w.path, "nbd", "nbd.sock") }

func (w *workspace) scratch() string { return filepath.Join(w.path, "scratch") }

func (w *workspace) tree() string { return filepath.Join(w.path, restic.Root) }

// clean deletes the files of a killed QEMU process or of a computer that lost its power: libvirt does not replace the
// scratch files, and the socket would block the new one.
func (w *workspace) clean() error {
	scratch, err := os.ReadDir(w.scratch())
	if err != nil {
		return fmt.Errorf("look for old scratch files: %w", err)
	}

	old := []string{w.socket()}
	for _, entry := range scratch {
		old = append(old, filepath.Join(w.scratch(), entry.Name()))
	}

	for _, path := range old {
		err = os.Remove(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove an old file: %w", err)
		}
	}

	return nil
}

// close releases the lock. The directory is kept, because deleting a lock file allows two owners.
func (w *workspace) close(ctx context.Context, logger *slog.Logger) {
	// Closing is not enough while a process that is being started has a copy of the descriptor.
	err := errors.Join(syscall.Flock(int(w.lock.Fd()), syscall.LOCK_UN), w.lock.Close())
	if err != nil {
		logger.WarnContext(ctx, "could not release the lock", "error", err)
	}
}
