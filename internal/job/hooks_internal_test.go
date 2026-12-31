package job

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

func writeHookScript(t *testing.T, name, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)

	//nolint:gosec // Hook scripts must be executable for testing.
	err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func TestHooksValidateAndCheck(t *testing.T) {
	t.Parallel()

	script := writeHookScript(t, "hook.sh", "exit 0\n")
	plain := filepath.Join(t.TempDir(), "plain.txt")

	err := os.WriteFile(plain, []byte("data"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	valid := Hooks{
		Pre:  &Hook{Command: []string{script, "--pre"}, Timeout: time.Second},
		Post: &Hook{Command: []string{script, "--post"}, Timeout: 0},
	}

	err = valid.Validate()
	if err != nil {
		t.Fatalf("valid hooks failed validation: %v", err)
	}

	err = valid.Check()
	if err != nil {
		t.Fatalf("valid hooks failed check: %v", err)
	}

	if got := valid.Summary(); got != "pre,post" {
		t.Errorf("summary = %q, want pre,post", got)
	}

	for name, hook := range map[string]Hooks{
		"empty command":    {Pre: &Hook{Command: nil, Timeout: 0}, Post: nil},
		"relative command": {Pre: &Hook{Command: []string{"relative.sh"}, Timeout: 0}, Post: nil},
		"negative timeout": {Pre: nil, Post: &Hook{Command: []string{script}, Timeout: -time.Second}},
	} {
		err = hook.Validate()
		if !errors.Is(err, errHook) {
			t.Errorf("%s: got %v, want errHook", name, err)
		}
	}

	err = (Hooks{Pre: &Hook{Command: []string{plain}, Timeout: 0}, Post: nil}).Check()
	if !errors.Is(err, errHookCheck) {
		t.Errorf("non-executable file: got %v, want errHookCheck", err)
	}
}

func TestHooksRunSanitizesResticEnvAndPassesMetadata(t *testing.T) {
	t.Setenv("RESTIC_PASSWORD", "top-secret")

	directory := t.TempDir()
	output := filepath.Join(directory, "env.txt")
	script := writeHookScript(t, "capture.sh", `printf '%s|%s|%s|%s|%s|%s\n' "$VIRTKEEP_HOOK" "$VIRTKEEP_MACHINE" `+
		`"$VIRTKEEP_UUID" "$VIRTKEEP_RESULT" "$VIRTKEEP_SNAPSHOT" "$RESTIC_PASSWORD" >> "$1"`+"\n")

	backup, _ := testBackup(nil, nil)
	backup.Hooks = Hooks{
		Pre:  &Hook{Command: []string{script, output}, Timeout: 5 * time.Second},
		Post: &Hook{Command: []string{script, output}, Timeout: 5 * time.Second},
	}

	domain := testDomain(testDisk)
	runID := uuid.New()

	err := backup.runPreHook(t.Context(), domain, runID)
	if err != nil {
		t.Fatalf("pre hook failed: %v", err)
	}

	var result Result

	result.SnapshotID, result.Full = "snap1234", true

	err = backup.runPostHook(t.Context(), domain, runID, result, nil)
	if err != nil {
		t.Fatalf("post hook failed: %v", err)
	}

	data, err := fs.ReadFile(os.DirFS(directory), "env.txt")
	if err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines: %q", len(lines), data)
	}

	if lines[0] != "pre|vm|"+testUUID+"|||" {
		t.Errorf("pre line = %q", lines[0])
	}

	if lines[1] != "post|vm|"+testUUID+"|ok|snap1234|" {
		t.Errorf("post line = %q", lines[1])
	}
}

func TestHooksFailureAndPostOnFailedBackup(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	failing := writeHookScript(t, "fail.sh", "echo 'db busy' >&2\nexit 1\n")
	record := filepath.Join(directory, "post.txt")
	post := writeHookScript(t, "post.sh", `printf '%s\n' "$VIRTKEEP_RESULT" > "$1"`+"\n")

	backup, _ := testBackup(nil, nil)
	backup.Hooks = Hooks{
		Pre:  &Hook{Command: []string{failing}, Timeout: 5 * time.Second},
		Post: &Hook{Command: []string{post, record}, Timeout: 5 * time.Second},
	}

	err := backup.runPreHook(t.Context(), testDomain(testDisk), uuid.New())
	if err == nil || !errors.Is(err, errPreHook) || !strings.Contains(err.Error(), "db busy") {
		t.Errorf("pre hook error = %v", err)
	}

	err = backup.runPostHook(t.Context(), testDomain(testDisk), uuid.New(), Result{}, errFake)
	if err != nil {
		t.Fatalf("post hook failed: %v", err)
	}

	got, err := fs.ReadFile(os.DirFS(directory), "post.txt")
	if err != nil || strings.TrimSpace(string(got)) != "failed" {
		t.Errorf("post result = %q, %v", got, err)
	}

	if needsFull(errors.Join(hypervisor.ErrBrokenCheckpoint, errPostHook)) {
		t.Error("post hook failure must not trigger a silent full retry")
	}
}

func TestHookTimeout(t *testing.T) {
	t.Parallel()

	slow := writeHookScript(t, "slow.sh", "sleep 5\n")
	hook := &Hook{Command: []string{slow}, Timeout: 50 * time.Millisecond}

	err := hook.run(t.Context(), nil)
	if err == nil {
		t.Fatal("expected timeout error")
	}
}
