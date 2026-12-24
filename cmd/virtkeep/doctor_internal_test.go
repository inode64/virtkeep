package main

import (
	"strings"
	"testing"
)

// TestMissingMountProgram checks that the device is not enough: without the program, no backup could mount its files.
func TestMissingMountProgram(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	_, err := checkFUSE(t.Context())
	if err == nil || !strings.Contains(err.Error(), "fusermount3") {
		t.Errorf("checkFUSE() = %v, want the missing program", err)
	}
}
