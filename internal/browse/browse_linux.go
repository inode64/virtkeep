// Package browse shows the files of a machine as they were in a backup, without restoring its disks.
package browse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/mount"
	"github.com/inode64/virtkeep/internal/regionfs"
	"github.com/inode64/virtkeep/internal/restic"
)

const (
	guestmount = "guestmount"
	// The time that guestmount has to end after a signal.
	killGrace = 10 * time.Second
)

var (
	// ErrNoTool reports that the program that isolates the file systems of the guest is not installed.
	ErrNoTool = errors.New("guestmount is not installed")

	errInUse = errors.New("something is already mounted there")
)

// Repository serves the files of its snapshots. The implementation is in the restic package.
type Repository interface {
	Mount(ctx context.Context, directory string, tags ...string) error
}

// Request selects what to show and where.
type Request struct {
	Session

	Logger *slog.Logger
	// Diagnostics receives what guestmount says.
	Diagnostics io.Writer
	// Ready is called when the files can be used.
	Ready func(Session) error
	Tag   string
	Disks []manifest.Disk
	// FileSystems are the ones of the guest to show, as DEVICE or DEVICE:DIRECTORY. Without them, guestmount looks for
	// the ones of the operating system.
	FileSystems []string
}

// Show makes the files visible until the context ends or somebody unmounts them.
func Show(ctx context.Context, repository Repository, request Request) error {
	if !request.Raw {
		_, err := exec.LookPath(guestmount)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNoTool, err)
		}
	}

	// A link is in the file system of its parent and not in the one of its directory, and nothing can be mounted on it.
	directory, err := filepath.EvalSymlinks(request.Directory)
	if err != nil {
		return fmt.Errorf("find the destination: %w", err)
	}

	request.Directory = directory

	occupied, err := mount.IsPoint(directory)
	if err != nil {
		return fmt.Errorf("check the destination: %w", err)
	}

	if occupied {
		return fmt.Errorf("%w: %s", errInUse, directory)
	}

	work, err := os.MkdirTemp("", workPrefix)
	if err != nil {
		return fmt.Errorf("create the working directory: %w", err)
	}

	places := places{
		control:    new(control),
		work:       work,
		repository: filepath.Join(work, "repository"),
		disks:      filepath.Join(work, "disks"),
	}

	err = places.create()
	if err == nil {
		err = showSnapshot(ctx, repository, request, places)
	}

	err = errors.Join(err, places.remove())
	places.control.confirm(err)

	return err
}

// places are the private mount points.
type places struct {
	control    *control
	work       string
	repository string
	disks      string
}

func (p places) create() error {
	const private = 0o700

	err := errors.Join(os.Mkdir(p.repository, private), os.Mkdir(p.disks, private))
	if err != nil {
		return fmt.Errorf("create the mount points: %w", err)
	}

	return nil
}

// remove never deletes what is inside: if a file system is still mounted, it stays and there is an error.
func (p places) remove() error {
	for _, directory := range []string{p.disks, p.repository, p.work} {
		err := os.Remove(directory)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the mount points: %w", err)
		}
	}

	return nil
}

func showSnapshot(ctx context.Context, repository Repository, request Request, places places) error {
	snapshots := startLayer(ctx, "restic mount", places.repository, func(ctx context.Context) error {
		return repository.Mount(ctx, places.repository, request.Tag)
	})
	tree := filepath.Join(places.repository, request.Snapshot, restic.Root)

	err := snapshots.await(ctx, func() (bool, error) { return mount.IsPoint(places.repository) })
	if err == nil {
		_, err = os.Stat(filepath.Join(tree, manifest.Path))
	}

	if err == nil {
		err = showDisks(ctx, request, places, tree, snapshots)
	}

	return errors.Join(err, snapshots.close(context.WithoutCancel(ctx)))
}

func showDisks(ctx context.Context, request Request, places places, tree string, snapshots *layer) error {
	directory := places.disks
	if request.Raw {
		directory = request.Directory
	}

	disks := startLayer(ctx, "disks", directory, func(ctx context.Context) error {
		return regionfs.ServeImages(ctx, directory, tree, request.Disks, func(err error) {
			request.Logger.ErrorContext(ctx, "the files may be incomplete", "error", err)
		})
	})

	err := disks.await(ctx, func() (bool, error) { return mount.IsPoint(directory) })

	switch {
	case err != nil:
	case request.Raw:
		err = places.wait(ctx, request, snapshots, disks)
	default:
		err = showFiles(ctx, request, places, snapshots)
	}

	return errors.Join(err, disks.close(context.WithoutCancel(ctx)))
}

func showFiles(ctx context.Context, request Request, places places, snapshots *layer) error {
	files := startLayer(ctx, guestmount, request.Directory, func(ctx context.Context) error {
		return serveFiles(ctx, request, places.disks)
	})

	err := files.await(ctx, func() (bool, error) { return mount.IsPoint(request.Directory) })
	if err == nil {
		err = places.wait(ctx, request, snapshots, files)
	}

	return errors.Join(err, files.close(context.WithoutCancel(ctx)))
}

// wait returns when the session ends. The user sees the visible layer and can unmount it.
func (p places) wait(ctx context.Context, request Request, snapshots, visible *layer) error {
	listener, err := p.control.listen(p.work, request.Session)
	if err != nil {
		return err
	}

	err = request.Ready(request.Session)
	if err == nil {
		err = p.waitForEnd(ctx, snapshots, visible)
	}

	closeErr := p.control.close(listener)

	<-p.control.done

	return errors.Join(err, closeErr, p.control.err)
}

func (p places) waitForEnd(ctx context.Context, snapshots, visible *layer) error {
	select {
	case <-p.control.done:
		return nil
	case <-ctx.Done():
		return nil
	case <-visible.finished:
		if visible.err != nil {
			return visible.failure()
		}

		return nil
	case <-snapshots.finished:
		return snapshots.failure()
	}
}

// serveFiles runs guestmount, which reads the file systems inside a small virtual machine. The guest can have prepared
// them to attack the kernel, so the one of this computer never sees them.
func serveFiles(ctx context.Context, request Request, images string) error {
	arguments := []string{"--ro", "--no-fork", "--format=raw"}
	for _, disk := range request.Disks {
		arguments = append(arguments, "-a", filepath.Join(images, regionfs.ImageName(disk)))
	}

	if len(request.FileSystems) == 0 {
		arguments = append(arguments, "-i")
	}

	for _, selected := range request.FileSystems {
		arguments = append(arguments, "-m", selected)
	}

	arguments = append(arguments, "-o", "ro", "-o", "nosuid", "-o", "nodev", "-o", "noexec", "--", request.Directory)

	command := exec.CommandContext(ctx, guestmount, arguments...)
	// Libvirt would run its virtual machine as another user, who cannot see the disks.
	command.Env = append(slices.Clip(os.Environ()), "LIBGUESTFS_BACKEND=direct")
	command.Stderr = request.Diagnostics
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = killGrace

	var attributes syscall.SysProcAttr

	// A Ctrl+C in the terminal must not end it before its directory is unmounted.
	attributes.Setpgid = true
	command.SysProcAttr = &attributes

	return command.Run() //nolint:wrapcheck // The layer adds its name.
}
