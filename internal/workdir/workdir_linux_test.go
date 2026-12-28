package workdir_test

import (
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/inode64/virtkeep/internal/workdir"
)

func TestCreateNested(t *testing.T) {
	// The umask and working directory are shared by all goroutines.
	t.Chdir(t.TempDir())

	previous := syscall.Umask(0o077)
	defer syscall.Umask(previous)

	err := os.Mkdir("existing", 0o700)
	if err != nil {
		t.Fatal(err)
	}

	err = workdir.Create("existing/first/second")
	if err != nil {
		t.Fatal(err)
	}

	modes := map[string]os.FileMode{"existing": 0o700, "existing/first": 0o711, "existing/first/second": 0o711}
	for name, want := range modes {
		info, statErr := os.Stat(name)
		if statErr != nil {
			t.Fatal(statErr)
		}

		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %o, want %o", name, info.Mode().Perm(), want)
		}
	}

	err = os.WriteFile("regular", nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = workdir.Create("regular")
	if !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("regular file: %v, want ENOTDIR", err)
	}
}

// TestUnlock keeps a copy of the descriptor, as a process that is being started does until it replaces its image.
func TestUnlock(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	first, second := openDirectory(t, path), openDirectory(t, path)

	err := workdir.Lock(first)
	if err != nil {
		t.Fatal(err)
	}

	duplicate, err := syscall.Dup(int(first.Fd()))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		closeErr := syscall.Close(duplicate)
		if closeErr != nil {
			t.Error(closeErr)
		}
	})

	err = workdir.Lock(second)
	if !errors.Is(err, workdir.ErrLocked) {
		t.Errorf("second lock: %v, want ErrLocked", err)
	}

	err = workdir.Unlock(first)
	if err != nil {
		t.Fatal(err)
	}

	err = workdir.Lock(second)
	if err != nil {
		t.Errorf("lock after the release: %v", err)
	}

	err = workdir.Unlock(second)
	if err != nil {
		t.Error(err)
	}
}

func openDirectory(t *testing.T, path string) *os.File {
	t.Helper()

	directory, err := os.Open(path) //nolint:gosec // It is the directory of the test.
	if err != nil {
		t.Fatal(err)
	}

	return directory
}
