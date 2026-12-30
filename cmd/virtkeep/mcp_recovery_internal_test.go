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

// TestFailedMountLeavesNothing keeps the directories that already existed.
func TestFailedMountLeavesNothing(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	err := os.Mkdir(filepath.Join(root, "old"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	values := newSettings("mcp", t.Output())

	err = values.parse([]string{configOption, configure(t, "{}"), resticOption, fakeProgram(t, "exit 1")})
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"new", "old"} {
		var input mountInput

		input.Machine, input.Directory = webName, name

		_, err = values.mountBackup(t.Context(), root, browseName, input)
		if err == nil {
			t.Fatal("it mounted a backup that does not exist")
		}
	}

	left, err := os.ReadDir(root)
	if err != nil || len(left) != 1 || left[0].Name() != "old" {
		t.Errorf("the recovery directory has %v, %v", left, err)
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
