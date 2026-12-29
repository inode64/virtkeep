package restic

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

var (
	repositoryID = regexp.MustCompile(`^[0-9a-f]{64}$`)
	errMedium    = errors.New("invalid rotating repository")
)

// ValidID accepts only full repository IDs. Prefixes could authorize a different medium.
func ValidID(id string) bool { return repositoryID.MatchString(id) }

// Medium keeps the same directory open across separate Restic processes, including maintenance.
type Medium struct {
	directory *os.File
	ID        string
}

// Close releases the mount after the last Restic process has finished.
func (m *Medium) Close() error {
	if m.directory == nil {
		return nil
	}

	err := m.directory.Close()
	m.directory = nil

	if err != nil {
		return fmt.Errorf("release the rotating repository: %w", err)
	}

	return nil
}

// UseMedium requires an authorized, open directory for every repository operation.
func (r *Repository) UseMedium(medium *Medium) {
	r.medium = medium
}

// Pin authenticates the repository before even creating a lock on the mounted drive.
func (r *Repository) Pin(ctx context.Context, mount string, allowed []string) (Medium, error) {
	path, local := LocalPath(r.location())
	if !local {
		return Medium{}, fmt.Errorf("%w: expected a local path", errMedium)
	}

	directory, err := openMedium(mount, path)
	if err != nil {
		return Medium{}, err
	}

	medium := Medium{directory: directory, ID: ""}
	probe := *r
	probe.options = []string{"--no-lock", "--no-cache"}
	probe.UseMedium(&medium)

	output, err := probe.output(ctx, "cat", "config")
	if err != nil {
		return Medium{}, errors.Join(fmt.Errorf("identify the mounted repository: %w", err), medium.Close())
	}

	var description struct {
		ID string `json:"id"`
	}

	err = json.Unmarshal(output, &description)
	if err != nil || !ValidID(description.ID) || !slices.Contains(allowed, description.ID) {
		return Medium{}, errors.Join(fmt.Errorf("%w: unknown or unauthorized repository ID", errMedium), medium.Close())
	}

	medium.ID = description.ID

	return medium, nil
}

// Verify the mount on the open descriptor, then resolve the repository underneath it without
// following symlinks or crossing into another mount, even if the drive is replaced meanwhile.
func openMedium(mount, path string) (*os.File, error) {
	relative, err := filepath.Rel(mount, path)
	if err != nil || !filepath.IsLocal(relative) || !filepath.IsAbs(mount) || mount == "/" {
		return nil, fmt.Errorf("%w: repository outside the configured mount", errMedium)
	}

	var how unix.OpenHow

	how.Flags = unix.O_DIRECTORY | unix.O_PATH | unix.O_CLOEXEC
	how.Resolve = unix.RESOLVE_NO_SYMLINKS

	root, err := unix.Openat2(unix.AT_FDCWD, mount, &how)
	if err != nil {
		return nil, fmt.Errorf("open the rotation mount: %w", err)
	}

	fd, err := openOnMount(root, relative, how)

	closeErr := unix.Close(root)
	if err != nil {
		return nil, errors.Join(err, closeErr)
	}

	if closeErr != nil {
		return nil, errors.Join(fmt.Errorf("close the rotation mount: %w", closeErr), unix.Close(fd))
	}

	return os.NewFile(uintptr(fd), path), nil
}

func openOnMount(root int, relative string, how unix.OpenHow) (int, error) {
	var stat unix.Statx_t

	err := unix.Statx(root, "", unix.AT_EMPTY_PATH, unix.STATX_TYPE, &stat)
	if err != nil {
		return -1, fmt.Errorf("check the rotation mount: %w", err)
	}

	if stat.Attributes&stat.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		return -1, fmt.Errorf("%w: the configured directory is not a mount point", errMedium)
	}

	how.Resolve |= unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV

	fd, err := unix.Openat2(root, relative, &how)
	if err != nil {
		return -1, fmt.Errorf("open the repository on the rotation mount: %w", err)
	}

	return fd, nil
}

// ExtraFiles starts at descriptor 3. Only the primary can rotate, even for restic copy.
func (m *Medium) attach(command *exec.Cmd, variable string) {
	if m == nil {
		return
	}

	if m.directory == nil || len(command.ExtraFiles) != 0 {
		command.Err = errMedium

		return
	}

	command.ExtraFiles = []*os.File{m.directory}
	command.Env = slices.DeleteFunc(command.Env, func(entry string) bool {
		return strings.HasPrefix(entry, variable+"=") || strings.HasPrefix(entry, variable+"_FILE=")
	})
	command.Env = append(command.Env, variable+"=/proc/self/fd/3")
}
