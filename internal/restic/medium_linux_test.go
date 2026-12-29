package restic_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/restic"
)

func TestPinChecksMountAndIdentity(t *testing.T) {
	t.Parallel()

	const root = "/dev/shm"

	identifier := strings.Repeat("a", 64)
	binary, arguments := fakeProgram(t, `{"id":"`+identifier+`"}`, "")
	unmounted := t.TempDir()

	repository := restic.New(binary, []string{"RESTIC_REPOSITORY=" + unmounted})

	_, err := repository.Pin(t.Context(), unmounted, []string{identifier})
	if err == nil {
		t.Fatal("accepted a directory without its mount")
	}

	repository = restic.New(binary, []string{"RESTIC_REPOSITORY=" + root})

	_, err = repository.Pin(t.Context(), root, []string{strings.Repeat("b", 64)})
	if err == nil {
		t.Fatal("accepted an unauthorized repository")
	}

	medium, err := repository.Pin(t.Context(), root, []string{identifier})
	if err != nil {
		t.Fatal(err)
	}

	if medium.ID != identifier || strings.Join(arguments(), " ") != "--no-lock --no-cache cat config" {
		t.Errorf("probe returned %q with arguments %v", medium.ID, arguments())
	}

	repository.UseMedium(&medium)

	err = medium.Close()
	if err != nil {
		t.Fatal(err)
	}

	err = repository.Prune(t.Context())
	if !restic.Unfinished(err) {
		t.Fatalf("used a closed medium: %v", err)
	}
}

func TestMediumStaysOnTheAuthorizedDirectory(t *testing.T) {
	const root = "/dev/shm"

	identifier := strings.Repeat("a", 64)
	binary, _ := fakeProgram(t, `{"id":"`+identifier+`"}`, `
if [ "$1" = prune ]; then test "$RESTIC_REPOSITORY" -ef "$EXPECTED" || exit 1; fi
if [ "$1" = copy ]; then test "$RESTIC_FROM_REPOSITORY" -ef "$EXPECTED" || exit 1; fi
`)
	t.Run("replacement", func(t *testing.T) {
		t.Setenv("TMPDIR", root)
		checkReplacement(t, binary, identifier, root)
	})
}

func checkReplacement(t *testing.T, binary, identifier, root string) {
	t.Helper()

	directory := t.TempDir()
	path := filepath.Join(directory, "repository")
	original := filepath.Join(directory, "original")

	err := os.Mkdir(path, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	repository := restic.New(binary, []string{"RESTIC_REPOSITORY=" + path, "EXPECTED=" + original})

	medium, err := repository.Pin(t.Context(), root, []string{identifier})
	if err != nil {
		t.Fatal(err)
	}

	repository.UseMedium(&medium)

	err = os.Rename(path, original)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Symlink(original, path)
	if err != nil {
		t.Fatal(err)
	}

	_, err = repository.Pin(t.Context(), root, []string{identifier})
	if err == nil {
		t.Fatal("accepted a symlink")
	}

	err = os.Remove(path)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Mkdir(path, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	destination := restic.New(binary, []string{"RESTIC_REPOSITORY=/secondary", "EXPECTED=" + original})

	err = errors.Join(
		destination.Fetch(t.Context(), repository, "snapshot"),
		repository.Prune(t.Context()),
		medium.Close(),
	)
	if err != nil {
		t.Error(err)
	}
}
