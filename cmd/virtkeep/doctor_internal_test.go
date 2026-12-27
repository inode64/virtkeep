package main

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/restic"
)

// TestMissingMountProgram checks that the device is not enough: without the program, no backup could mount its files.
func TestMissingMountProgram(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	_, err := checkFUSE(t.Context())
	if err == nil || !strings.Contains(err.Error(), "fusermount3") {
		t.Errorf("checkFUSE() = %v, want the missing program", err)
	}
}

func TestMissingConverter(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	_, err := checkConverter(t.Context())
	if err == nil || !strings.Contains(err.Error(), "qemu-img") {
		t.Errorf("checkConverter() = %v, want the missing program", err)
	}
}

func TestDoctorScratch(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	values := newSettings(doctorName, t.Output())
	values.Backup.ScratchReserve = math.MaxUint64

	_, err := values.checkScratch(directory)
	if !errors.Is(err, job.ErrSpace) {
		t.Errorf("insufficient space: %v", err)
	}

	path := filepath.Join(directory, "file")

	err = os.WriteFile(path, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_, err = values.checkScratch(path)
	if !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("regular file: %v", err)
	}
}

// TestLockedRepository checks a repository that another program has for itself. Restic had to open it to know that.
func TestLockedRepository(t *testing.T) {
	t.Parallel()

	program := fakeProgram(t, `printf 'locked by PID 7 on other\nlock was created (9h ago)\n' >&2; exit 11`)

	// The lock can belong to a program that no longer exists, and only its owner and its age tell that.
	detail, err := checkRepository(t.Context(), restic.New(program, nil))
	if err != nil || !strings.Contains(detail, "by PID 7 on other; lock was created (9h ago)") {
		t.Errorf("checkRepository() = %q, %v", detail, err)
	}

	// The repository cannot be written, does not exist, or has another password.
	for _, code := range []string{"1", "10", "12"} {
		_, err = checkRepository(t.Context(), restic.New(fakeProgram(t, "exit "+code), nil))
		if err == nil {
			t.Errorf("exit code %s: the repository is accepted", code)
		}
	}
}

// TestSilentRepository checks that the reason is reported, and not only the signal that ended restic.
func TestSilentRepository(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeoutCause(t.Context(), 100*time.Millisecond, errNoAnswer)
	defer cancel()

	_, err := checkRepository(ctx, restic.New(fakeProgram(t, "exec sleep 60\n"), nil))
	if !errors.Is(err, errNoAnswer) {
		t.Errorf("checkRepository() = %v, want %v", err, errNoAnswer)
	}
}
