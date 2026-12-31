package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/config"
)

// maintenance runs the command with a program that prints a fixed list, and returns what it was asked to do.
func maintenance(t *testing.T, command, configuration string, arguments ...string) (int, string, string) {
	t.Helper()

	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}

	list := `[
{"id":"s1","time":"2026-01-01T00:00:00Z","hostname":"HOST","tags":["virtkeep","vm=u1","name=site","run=r1","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s2","time":"2026-01-02T00:00:00Z","hostname":"HOST","tags":["virtkeep","vm=u1","name=web","run=r2","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s3","time":"2026-01-03T00:00:00Z","hostname":"HOST","tags":["virtkeep","vm=u1","name=web","run=r3","files=2"],
 "summary":{"total_files_processed":1}},
{"id":"s4","time":"2026-01-01T00:00:00Z","hostname":"other","tags":["virtkeep","vm=u2","name=db","run=r4","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s5","time":"2026-01-02T00:00:00Z","hostname":"other","tags":["virtkeep","vm=u2","name=db","run=r5","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s6","time":"2026-01-02T00:00:00Z","hostname":"HOST","tags":["virtkeep"]},
{"id":"s7","time":"2026-01-01T00:00:00Z","hostname":"HOST","tags":["virtkeep","vm=u3","name=mail","run=r7","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s8","time":"2026-01-01T00:00:00Z","hostname":"other","tags":["virtkeep","vm=u4","name=mail","run=r8","files=2"],
 "summary":{"total_files_processed":2}}]`

	program := fakeProgram(t, "echo \"$@\" >>\"$0.calls\"\ncase \"$*\" in *snapshots*) cat <<'END'\n"+
		strings.ReplaceAll(list, "HOST", host)+"\nEND\nesac\n")

	var stdout, stderr bytes.Buffer

	code := run(t.Context(), append([]string{
		command, configOption, configure(t, "libvirt: {socket: /nonexistent}\n"+configuration), resticOption, program,
	}, arguments...), &stdout, &stderr)

	calls, err := os.ReadFile(program + ".calls") //nolint:gosec // The path is inside the test directory.
	if err != nil {
		t.Fatal(err)
	}

	return code, strings.ReplaceAll(string(calls), "--retry-lock 30m0s ", ""), stdout.String() + stderr.String()
}

const (
	list        = "snapshots --json --tag virtkeep\n"
	locks       = "list locks --no-lock\n"
	prune       = locks + "prune\n"
	keepOne     = "retention: {last: 1}"
	missingName = "missing"
)

type maintenanceCase struct {
	configuration string
	calls         string
	output        string
	arguments     []string
	code          int
}

func testMaintenance(t *testing.T, cases map[string]maintenanceCase) {
	t.Helper()

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			code, calls, output := maintenance(t, config.Consolidate, test.configuration, test.arguments...)
			if code != test.code || calls != test.calls || !strings.Contains(output, test.output) {
				t.Errorf("code = %d, calls:\n%s\noutput:\n%s", code, calls, output)
			}
		})
	}
}

func TestConsolidateRejectsNullSelectionBeforeRestic(t *testing.T) {
	t.Parallel()

	for key, data := range map[string]string{
		"restic":          keepOne + "\nrestic:\n  # repository: /main\n",
		"repository":      keepOne + "\nrestic:\n  repository: # /main\n",
		"machines":        keepOne + "\nmachines:\n  # - name: db\n",
		"secondaries":     keepOne + "\nsecondaries:\n  # usb: {repository: /copy}\n",
		"daily":           "retention: {last: 1, daily: null}",
		"keep_incomplete": "machines: [{name: web, retention: {last: 1, keep_incomplete: null}}]",
	} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()

			checkRejectedBeforeRestic(t, data, key)
		})
	}
}

func checkRejectedBeforeRestic(t *testing.T, data, key string) {
	t.Helper()

	file := configure(t, data)
	program := fakeProgram(t, `: > "$0.called"`)

	var stderr bytes.Buffer

	code := run(
		t.Context(),
		[]string{config.Consolidate, configOption, file, resticOption, program},
		io.Discard,
		&stderr,
	)
	if code == 0 || !strings.Contains(stderr.String(), key) {
		t.Errorf("code %d, error %s", code, &stderr)
	}

	_, err := os.Stat(program + ".called")
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected no calls to Restic, stat returned %v", err)
	}
}

func TestConsolidateSecondaries(t *testing.T) {
	t.Parallel()

	testMaintenance(t, map[string]maintenanceCase{
		"already replicated": {
			configuration: keepOne + "\nsecondaries: {daily: {repository: /copy}}", arguments: nil, code: 0,
			calls: "unlock\n" + list + list + "forget s3 s1 s4\n" + prune, output: "pending=0",
		},
		"unprotected secondary is not queried": {
			configuration: keepOne + "\nsecondaries: {usb: {repository: /copy, protect_pending: false}}",
			arguments:     nil, code: 0, calls: "unlock\n" + list + "forget s3 s1 s4\n" + prune, output: "pending=0",
		},
		"explicitly empty secondaries": {
			configuration: keepOne + "\nsecondaries: {}", arguments: nil, code: 0,
			calls: "unlock\n" + list + "forget s3 s1 s4\n" + prune, output: "s3",
		},
	})
}

func TestConsolidate(t *testing.T) {
	t.Parallel()

	testMaintenance(t, map[string]maintenanceCase{
		"keep recent partial backups": {
			configuration: "retention: {last: 1, keep_incomplete: 1000000h}", arguments: nil, code: 0,
			calls: "unlock\n" + list + "forget s1 s4\n" + prune, output: "s1",
		},
		"explicitly empty machine list": {
			configuration: keepOne + "\nmachines: []", arguments: nil, code: 0,
			calls: "unlock\n" + list + "forget s3 s1 s4\n" + prune, output: "s3",
		},
		"every machine": {
			configuration: keepOne, arguments: nil, code: 0,
			calls: "unlock\n" + list + "forget s3 s1 s4\n" + prune, output: "s3",
		},
		// The other machine belongs to another host.
		"configured machines": {
			configuration: keepOne + "\nmachines: [{name: web, retention: {last: 5}}, {name: db}]",
			arguments: []string{
				"-prune=false",
			},
			code:   0,
			calls:  "unlock\n" + list + "forget s3\n",
			output: "incomplete",
		},
		"one machine": {
			configuration: keepOne + "\nmachines: [{name: web}]", arguments: []string{"u2"}, code: 0,
			calls: "unlock\n" + list + "forget s4\n" + prune, output: "s4",
		},
		"foreign UUID with a configured name": {
			configuration: "retention: {last: 30}\nmachines: [{name: db, retention: {last: 1}}]",
			arguments:     []string{"u2"}, code: 0, calls: "unlock\n" + list + prune, output: "kept=2",
		},
		"foreign UUID without general retention": {
			configuration: "machines: [{name: db, retention: {last: 1}}]",
			arguments:     []string{"u2"}, code: exitFailure, calls: "unlock\n" + list,
			output: "does not say how many backups to keep: db",
		},
		"simulation": {
			configuration: keepOne, arguments: []string{"-dry-run"}, code: 0, calls: "--no-lock " + list, output: "s4",
		},
		"nothing to delete": {
			configuration: "retention: {last: 5}", arguments: []string{"db"}, code: 0,
			calls: "unlock\n" + list + prune, output: "kept=2",
		},
		"without retention": {
			configuration: "machines: [{name: web}]", arguments: nil, code: exitFailure,
			calls: "unlock\n" + list, output: "does not say how many backups to keep: web",
		},
	})
}

// TestConsolidateWithoutReader loses the program that reads the result. The backups are already deleted, and what is
// left to do is to free their space.
func TestConsolidateWithoutReader(t *testing.T) {
	t.Parallel()

	program := fakeProgram(t, `case "$*" in *snapshots*) echo '[]' ;; *prune*) echo 'no space' >&2; exit 1 ;; esac`)
	reader, stdout := io.Pipe()

	err := reader.Close()
	if err != nil {
		t.Fatal(err)
	}

	var stderr strings.Builder

	code := run(t.Context(), []string{
		config.Consolidate, configOption, configure(t, keepOne), resticOption, program,
	}, stdout, &stderr)

	for _, want := range []string{"write the result", "free the space"} {
		if code != exitFailure || !strings.Contains(stderr.String(), want) {
			t.Errorf("code = %d, want %q in the output:\n%s", code, want, &stderr)
		}
	}
}

// TestSelection checks which machines are consolidated.
func TestSelection(t *testing.T) {
	t.Parallel()

	testMaintenance(t, map[string]maintenanceCase{
		"a machine that keeps everything": {
			configuration: keepOne + "\nmachines: [{name: web, retention: {last: 0}}]", arguments: nil, code: 0,
			calls: "unlock\n" + list + prune, output: "keeping every backup",
		},
		"retention under an earlier name": {
			configuration: "machines: [{name: site, retention: {last: 1}}]", arguments: nil, code: 0,
			calls: "unlock\n" + list + "forget s3 s1\n" + prune, output: "domain=site",
		},
		"configured name, latest name and UUID select one history": {
			configuration: "machines: [{name: site, retention: {last: 1}}]",
			arguments:     []string{webName, "site", "u1", webName}, code: 0,
			calls: "unlock\n" + list + "forget s3 s1\n" + prune, output: "domain=site",
		},
		"missing names keep argument order and repetitions": {
			configuration: keepOne, arguments: []string{"z", webName, "a", "z"}, code: exitFailure,
			calls: "unlock\n" + list, output: `no backups of these machines: ["z" "a" "z"]`,
		},
		"ambiguous name takes precedence over a missing one": {
			configuration: keepOne, arguments: []string{missingName, "mail", "u3"}, code: exitFailure,
			calls: "unlock\n" + list, output: "u3 and u4 are called mail",
		},
		"two configured names for one machine": {
			configuration: keepOne + "\nmachines: [{name: site}, {name: web}]", arguments: nil, code: exitFailure,
			calls: "unlock\n" + list, output: "both refer to u1",
		},
		"two machines with the same name": {
			configuration: keepOne, arguments: []string{"mail"}, code: exitFailure,
			calls: "unlock\n" + list, output: "u3 and u4 are called mail",
		},
		"the machines of another host": {
			configuration: keepOne + "\nmachines: [{name: db}]", arguments: nil, code: exitFailure,
			calls: "unlock\n" + list, output: `no backups of these machines made by this host: [\"db\"]`,
		},
		"unknown machine": {
			configuration: keepOne, arguments: []string{webName, missingName}, code: exitFailure,
			calls: "unlock\n" + list, output: `no backups of these machines: [\"missing\"]`,
		},
	})
}

// TestRepositoryInUse runs the commands that wait for the other programs, which restic does not tell.
func TestRepositoryInUse(t *testing.T) {
	t.Parallel()

	file := configure(t, "libvirt: {socket: /nonexistent}\n"+keepOne)

	for _, command := range []string{config.Consolidate, config.Prune, config.Verify} {
		for script, warned := range map[string]bool{"echo 1a; echo 2b": true, ":": false, "exit 1": false} {
			program := fakeProgram(t, `case "$*" in *snapshots*) echo '[]' ;; *"list locks"*) `+script+" ;; esac\n")

			var stderr bytes.Buffer

			code := run(t.Context(), []string{command, configOption, file, resticOption, program}, io.Discard, &stderr)
			if code != 0 || strings.Contains(stderr.String(), " limit=30m0s locks=2\n") != warned {
				t.Errorf("%s with %q: code %d, output:\n%s", command, script, code, &stderr)
			}
		}
	}
}

func TestPrune(t *testing.T) {
	t.Parallel()

	t.Run("primary", func(t *testing.T) {
		t.Parallel()

		code, calls, output := maintenance(t, config.Prune, "")
		if code != 0 || calls != "unlock\n"+prune || !strings.Contains(output, "freeing the space") {
			t.Errorf("code = %d, calls:\n%s\noutput:\n%s", code, calls, output)
		}
	})

	t.Run("secondary", func(t *testing.T) {
		t.Parallel()

		code, calls, output := maintenance(
			t,
			config.Prune,
			"secondaries: {usb: {repository: /copy}}",
			secondaryOption,
			usbSecondary,
		)
		if code != 0 || calls != "unlock\n"+prune || !strings.Contains(output, "freeing the space") {
			t.Errorf("code = %d, calls:\n%s\noutput:\n%s", code, calls, output)
		}
	})

	t.Run("rejects positional arguments", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		code := run(t.Context(), []string{config.Prune, configOption, configure(t, "{}"), webName}, io.Discard, &stderr)
		if code != exitUsage || !strings.Contains(stderr.String(), "needs 0 arguments") {
			t.Errorf("code = %d, stderr = %q", code, stderr.String())
		}
	})

	t.Run("rejects unknown secondary", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		code := run(
			t.Context(),
			[]string{config.Prune, configOption, configure(t, "{}"), secondaryOption, missingName},
			io.Discard,
			&stderr,
		)
		if code != exitUsage || !strings.Contains(stderr.String(), "no secondary") {
			t.Errorf("code = %d, stderr = %q", code, stderr.String())
		}
	})
}
