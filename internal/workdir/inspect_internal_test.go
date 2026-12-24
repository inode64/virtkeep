package workdir

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestInspectBeforeFirstBackup(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	path := filepath.Join(parent, "new", Scratch)

	mount, _, err := Inspect(path)
	if err != nil || !filepath.IsAbs(mount) || !strings.HasPrefix(parent, mount) {
		t.Fatalf("mount of %s = %q, %v", parent, mount, err)
	}

	_, err = os.Stat(filepath.Dir(path))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the inspection created a directory: %v", err)
	}

	err = os.Symlink(filepath.Join(parent, "missing"), filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = Inspect(path)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dangling link: %v", err)
	}
}

func TestInspectPermissions(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root can write through the permission bits")
	}

	path := t.TempDir()

	err := os.Chmod(path, 0o400)
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = Inspect(path)
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("read-only directory: %v", err)
	}
}

func TestTraversal(t *testing.T) {
	t.Parallel()

	var stat unix.Stat_t

	stat.Uid, stat.Gid, stat.Mode = 1, 2, 0o710
	if !canTraverse(&stat, 1, 3) || !canTraverse(&stat, 3, 2) || canTraverse(&stat, 3, 3) {
		t.Error("unexpected traversal rights for mode 0710")
	}

	stat.Mode = 0o001
	if canTraverse(&stat, 1, 3) || canTraverse(&stat, 3, 2) || !canTraverse(&stat, 3, 3) {
		t.Error("other permissions overrode the owner or group")
	}

	directory := filepath.Join(t.TempDir(), "private")

	err := os.Mkdir(directory, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(directory, "new", "work")

	err = CheckTraversal(path, os.Geteuid()+1, os.Getegid()+1)
	if err == nil || !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), directory) {
		t.Errorf("inaccessible parent: %v", err)
	}

	err = CheckTraversal(path, os.Geteuid(), os.Getegid())
	if err != nil {
		t.Error(err)
	}
}
