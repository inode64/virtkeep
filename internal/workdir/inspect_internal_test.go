package workdir

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
