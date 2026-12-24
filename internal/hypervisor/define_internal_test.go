package hypervisor

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyTPM(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	source, target := filepath.Join(directory, "source"), filepath.Join(directory, "swtpm", "uuid")

	//nolint:gosec // The copy must be private although the original is not.
	err := errors.Join(
		os.MkdirAll(filepath.Join(source, "tpm2"), 0o755),
		os.WriteFile(filepath.Join(source, "tpm2", "state"), []byte("secret"), 0o644),
	)
	if err != nil {
		t.Fatal(err)
	}

	err = copyTPM(source, target)
	if err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]os.FileMode{"": 0o711, "tpm2": 0o700, "tpm2/state": 0o600} {
		info, statErr := os.Stat(filepath.Join(target, name))
		if statErr != nil {
			t.Fatal(statErr)
		}

		if info.Mode().Perm() != want {
			t.Errorf("the mode of %q is %v, want %v", name, info.Mode().Perm(), want)
		}
	}

	err = copyTPM(source, target)
	if !errors.Is(err, os.ErrExist) {
		t.Errorf("error = %v, want one that protects the existing state", err)
	}
}
