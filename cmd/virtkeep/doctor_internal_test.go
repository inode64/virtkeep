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

	for code, valid := range map[string]bool{"11": true, "12": false} {
		_, err := checkRepository(t.Context(), restic.New(fakeProgram(t, "exit "+code), nil))
		if (err == nil) != valid {
			t.Errorf("exit code %s: %v", code, err)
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
