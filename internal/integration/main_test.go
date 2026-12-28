//go:build integration

package integration_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
)

// programVariable names the program to test, if it is already compiled. The machine that runs the tests may not have
// Go.
const programVariable = "VIRTKEEP_BINARY"

func program() string { return os.Getenv(programVariable) }

// TestMain compiles the program before the tests, because some of them limit the time that it can take to start.
func TestMain(m *testing.M) {
	directory, err := os.MkdirTemp("", "virtkeep")
	if err == nil && program() == "" {
		err = compile(filepath.Join(directory, "virtkeep"))
	}

	code := 1
	if err == nil {
		code = max(m.Run(), leaks())
	}

	err = errors.Join(err, os.RemoveAll(directory))
	if err != nil {
		log.Fatal(err)
	}

	os.Exit(code)
}

func compile(binary string) error {
	//nolint:gosec // The output path is inside the temporary directory.
	build := exec.CommandContext(context.Background(), "go", "build", "-o", binary, "../../cmd/virtkeep")

	build.Env = append(os.Environ(), "CGO_ENABLED=0")

	output, err := build.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build: %w\n%s", err, output)
	}

	err = os.Setenv(programVariable, binary)
	if err != nil {
		return fmt.Errorf("name the program: %w", err)
	}

	return nil
}

// leaks looks for goroutines that the backups, the mounts and the restores of all the tests left blocked for ever, and
// returns the exit code. A scheduled backup ends and does not notice them, but a session that shows files can last for
// hours.
func leaks() int {
	var report strings.Builder

	blocked := pprof.Lookup("goroutineleak")

	// Only writing it looks for them.
	err := blocked.WriteTo(&report, 1)
	if err != nil || blocked.Count() != 0 {
		log.Printf("goroutines blocked for ever: %v\n%s", err, &report)

		return 1
	}

	return 0
}
