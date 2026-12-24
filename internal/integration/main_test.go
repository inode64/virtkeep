//go:build integration

package integration_test

import (
	"log"
	"os"
	"runtime/pprof"
	"strings"
	"testing"
)

// TestMain also looks for goroutines that the backups, the mounts and the restores of all the tests left blocked for
// ever. A scheduled backup ends and does not notice them, but a session that shows files can last for hours.
func TestMain(m *testing.M) {
	code := m.Run()

	var report strings.Builder

	leaks := pprof.Lookup("goroutineleak")

	// Only writing it looks for them.
	err := leaks.WriteTo(&report, 1)
	if err != nil || leaks.Count() != 0 {
		code = max(code, 1)

		log.Printf("goroutines blocked for ever: %v\n%s", err, &report)
	}

	os.Exit(code)
}
