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
