package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
)

func TestVerifyReportsEveryProblem(t *testing.T) {
	t.Parallel()

	// The fake program has no content, so every snapshot seems to be empty.
	code, calls, output := maintenance(t, config.Verify, "machines: [{name: web}, {name: new}]", "-read", "5%")
	if code != exitFailure || !strings.HasPrefix(calls, "unlock\n"+locks+"check --read-data-subset 5%\n"+list) {
		t.Errorf("code = %d, calls:\n%s", code, calls)
	}

	for _, message := range []string{
		"web: inspect the snapshot s2", `the repository has no backups of these machines: ["new"]`,
	} {
		if !strings.Contains(output, message) {
			t.Errorf("there is no %q in the output:\n%s", message, output)
		}
	}

	if strings.Contains(output, "db: ") {
		t.Errorf("it checked a machine that is not configured:\n%s", output)
	}
}

func TestVerifyAllContinuesAfterDamage(t *testing.T) {
	t.Parallel()

	code, _, output := maintenance(t, config.Verify, "machines: [{name: web}]", "-all")
	if code != exitFailure || !strings.Contains(output, "inspect the snapshot s2") ||
		!strings.Contains(output, "inspect the snapshot s1") || strings.Contains(output, "inspect the snapshot s3") {
		t.Errorf("code %d, expected both complete snapshots and no incomplete one:\n%s", code, output)
	}
}

func TestVerifyMissingMachines(t *testing.T) {
	t.Parallel()

	const machines = "machines: [{name: missing}, {name: site}, {name: absent}]"

	code, _, output := maintenance(t, config.Verify, machines)
	if code != exitFailure || !strings.Contains(output, `no backups of these machines: ["missing" "absent"]`) ||
		!strings.Contains(output, "site: inspect the snapshot s2") {
		t.Errorf("configured machines: %d, %s", code, output)
	}

	code, _, output = maintenance(t, config.Verify, machines, webName)
	if code != exitFailure || strings.Contains(output, "no backups") ||
		!strings.Contains(output, "site: inspect the snapshot s2") {
		t.Errorf("explicit machine: %d, %s", code, output)
	}
}

func TestVerifyWithoutCompleteSnapshot(t *testing.T) {
	t.Parallel()

	var partial catalog.Point

	partial.Partial = true

	err := verifyMachine(t.Context(), []catalog.Point{partial}, true, func(catalog.Point) error {
		t.Error("attempted to verify an incomplete snapshot")

		return nil
	})
	if !errors.Is(err, errNoBackups) {
		t.Errorf("no complete snapshot: %v", err)
	}
}

// TestVerifyInterrupted receives the signal when a backup has just passed, before the next one starts.
func TestVerifyInterrupted(t *testing.T) {
	t.Parallel()

	var older, partial, newer catalog.Point

	older.Complete, newer.Complete = true, true

	for _, test := range []struct {
		want   error
		points []catalog.Point
		all    bool
	}{
		{context.Canceled, []catalog.Point{older, newer}, true},
		// Nothing was left to inspect.
		{nil, []catalog.Point{partial, newer}, true},
		{nil, []catalog.Point{older, newer}, false},
	} {
		ctx, cancel := context.WithCancel(t.Context())

		err := verifyMachine(ctx, test.points, test.all, func(catalog.Point) error {
			// The commands of Restic also fail at once after the signal.
			defer cancel()

			return ctx.Err()
		})
		if !errors.Is(err, test.want) {
			t.Errorf("%d backups, all %t: %v, want %v", len(test.points), test.all, err, test.want)
		}
	}
}

// TestVerifyCountsFiles has a backup that lost a file, as after "restic repair snapshots": restore refuses it.
func TestVerifyCountsFiles(t *testing.T) {
	t.Parallel()

	file := configure(t, "{}")

	for stored, want := range map[int]int{2: 0, 3: exitFailure} {
		var output strings.Builder

		program := storedBackup(t, stored, fmt.Sprintf(`"files=%d"`, stored))

		code := run(t.Context(), []string{
			config.Verify, configOption, file, resticOption, program, "-snapshot", storedID,
		}, &output, &output)
		if code != want || (code != 0) != strings.Contains(output.String(), errFileCount.Error()) {
			t.Errorf("%d files: code %d, want %d:\n%s", stored, code, want, &output)
		}
	}
}

func TestVerifyRejectsInvalidSelectors(t *testing.T) {
	t.Parallel()

	for _, extra := range []string{"-all", webName, "-snapshot=1234", allSecondariesOption} {
		err := verifyCommand(t.Context(), []string{configOption, configure(t, keepOne), "-snapshot", "12345678", extra},
			t.Output(), t.Output())
		if !errors.Is(err, errUsage) {
			t.Errorf("with %s: %v, want a usage error", extra, err)
		}
	}

	file := configure(t, "secondaries: {usb: {repository: /usb}}")
	for _, args := range [][]string{
		{allSecondariesOption, secondaryOption, usbSecondary},
		{parallelOption, "0"},
	} {
		err := verifyCommand(t.Context(), append([]string{configOption, file}, args...), t.Output(), t.Output())
		if !errors.Is(err, errUsage) {
			t.Errorf("%v: %v, want a usage error", args, err)
		}
	}
}

func TestVerifyAllSecondariesInParallel(t *testing.T) {
	t.Parallel()

	script := `case "$RESTIC_REPOSITORY" in
/private/alpha) ` + storedBackupScript(2, `"files=2"`) + ` ;;
/private/broken) echo "secondary offline" >&2; exit 1 ;;
*) exit 1 ;;
esac`
	file := configure(t, `libvirt: {socket: /nonexistent}
restic: {repository: /private/main}
secondaries:
  broken: {repository: /private/broken}
  alpha: {repository: /private/alpha}
`)
	program := fakeProgram(t, script)

	var stdout, stderr strings.Builder

	code := run(
		t.Context(),
		[]string{
			config.Verify, configOption, file, resticOption, program, allSecondariesOption, parallelOption, "2",
		},
		&stdout,
		&stderr,
	)
	if code != exitFailure || !strings.Contains(stdout.String(), "alpha") ||
		!strings.Contains(stdout.String(), storedID) || !strings.Contains(stderr.String(), "secondary broken") {
		t.Errorf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestVerifyAllSecondariesIgnoresPrimaryRotation(t *testing.T) {
	t.Parallel()

	const repoID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	script := `case "$RESTIC_REPOSITORY" in
/private/alpha) ` + storedBackupScript(2, `"files=2"`) + ` ;;
*) exit 1 ;;
esac`
	file := configure(t, `libvirt: {socket: /nonexistent}
restic:
  repository: /mnt/offline-usb/virtkeep
  rotation:
    mount: /mnt/offline-usb
    ids: [`+repoID+`]
secondaries:
  alpha: {repository: /private/alpha}
`)
	program := fakeProgram(t, script)

	var stdout, stderr strings.Builder

	code := run(
		t.Context(),
		[]string{config.Verify, configOption, file, resticOption, program, allSecondariesOption},
		&stdout,
		&stderr,
	)
	if code != 0 || !strings.Contains(stdout.String(), "alpha") || !strings.Contains(stdout.String(), storedID) {
		t.Errorf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestSecondaryTrialDirectoryIsConfined(t *testing.T) {
	t.Parallel()

	base := filepath.Join(t.TempDir(), "work")
	prefix := filepath.Join(base, "trial-secondaries") + string(filepath.Separator)

	seen := make(map[string]bool)

	for _, name := range []string{"../escape", "nested/name", "trial", "usb", "offsite"} {
		dir := secondaryTrialDirectory(base, name)
		if !strings.HasPrefix(dir, prefix) {
			t.Errorf("secondaryTrialDirectory(%q) = %q, escaped %q", name, dir, prefix)
		}

		if seen[dir] {
			t.Errorf("secondaryTrialDirectory(%q) collided on %q", name, dir)
		}

		seen[dir] = true
	}
}
