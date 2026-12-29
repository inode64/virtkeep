//go:build integration

package integration_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBackupDryRun(t *testing.T) {
	t.Parallel()

	machine := newConfiguredLab(t)
	machine.configure()

	preview := func(arguments ...string) string {
		t.Helper()

		options := []string{backupCommand, configFlag, machine.file, "-dry-run"}

		return machine.command(machine.binary, slices.Concat(options, arguments, []string{machine.name})...)
	}

	report := preview()
	if !strings.Contains(report, kindFull) || !strings.Contains(report, "no virtkeep checkpoint") {
		t.Fatalf("before the first backup:\n%s", report)
	}

	checkPreview(t, report, "region=1MiB staging=auto (local, direct)")

	_, err := os.Stat(filepath.Join(machine.directory, "work"))
	if !errors.Is(err, fs.ErrNotExist) || len(machine.checkpoints()) != 0 {
		t.Fatal("the simulation created a workspace or a checkpoint")
	}

	first := machine.backUp(kindFull)
	previous := machine.checkpoints()

	report = preview("-region-size", "2MiB", "-staging", "always")
	checkPreview(t, report, kindFull, "region size changed", "region=2MiB staging=always")

	report = preview("-compare")
	checkPreview(t, report, kindIncremental, first, "comparison")

	machine.checkRegionOverride(preview)

	machine.command("virsh", "destroy", machine.name, "--graceful")

	report = preview("-powered-off", "start")
	if machine.state() != shutOff || !strings.Contains(report, "would start paused") {
		t.Errorf("powered off:\n%s", report)
	}

	if !slices.Equal(machine.checkpoints(), previous) {
		t.Error("the simulation changed the checkpoints")
	}

	points := machine.command(machine.binary, "snapshots", configFlag, machine.file)
	if strings.Count(points, " complete") != 1 || !strings.Contains(points, first) {
		t.Errorf("snapshots after the simulations:\n%s", points)
	}
}

func checkPreview(t *testing.T, report string, fields ...string) {
	t.Helper()

	for _, field := range fields {
		if !strings.Contains(report, field) {
			t.Errorf("missing %q in preview:\n%s", field, report)
		}
	}
}

func (l *configuredLab) checkRegionOverride(preview func(...string) string) {
	t := l.t
	t.Helper()

	data := strings.Replace(string(readFile(t, l.file)), "exclude:", "region_size: 2MiB, staging: never, exclude:", 1)
	check(t, os.WriteFile(l.file, []byte(data), 0o600))

	checkPreview(t, preview(), kindFull, "region=2MiB staging=never")
	checkPreview(t, preview("-region-size", "1MiB"), kindIncremental, "region=1MiB staging=never")
}
