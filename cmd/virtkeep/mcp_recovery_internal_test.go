package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRecoveryBoundary(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "recovery")

	err := os.Mkdir(root, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	outside := t.TempDir()

	err = os.Symlink(outside, filepath.Join(root, "link"))
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"", ".", "..", "/", "link", "vm/guest", "../vm", outside, root + "/../escape"} {
		_, err = recoveryPath(root, name)
		if !errors.Is(err, errDestination) {
			t.Errorf("destination %q: %v", name, err)
		}
	}

	target := filepath.Join(root, "disk.raw")

	for _, name := range []string{"disk.raw", target} {
		got, pathErr := recoveryPath(root, name)
		if pathErr != nil || got != target {
			t.Errorf("destination %q: %q, %v", name, got, pathErr)
		}
	}
}

func TestRecoveryRootOptions(t *testing.T) {
	t.Parallel()

	file := configure(t, "{}")
	testRuns(t, []runCase{
		{
			name: "relative", arguments: []string{"mcp", configOption, file, "-recovery-root", "."},
			stdout: "", stderr: "absolute", code: exitUsage,
		},
		{
			name: "empty", arguments: []string{"mcp", configOption, file, "-recovery-root="},
			stdout: "", stderr: "empty", code: exitUsage,
		},
	})
}
