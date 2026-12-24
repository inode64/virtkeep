package main

import (
	"bytes"
	"os"
	"path/filepath"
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
{"id":"s1","time":"2026-01-01T00:00:00Z","hostname":"HOST","tags":["virtkeep","vm=u1","name=web","run=r1","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s2","time":"2026-01-02T00:00:00Z","hostname":"HOST","tags":["virtkeep","vm=u1","name=web","run=r2","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s3","time":"2026-01-03T00:00:00Z","hostname":"HOST","tags":["virtkeep","vm=u1","name=web","run=r3","files=2"],
 "summary":{"total_files_processed":1}},
{"id":"s4","time":"2026-01-01T00:00:00Z","hostname":"other","tags":["virtkeep","vm=u2","name=db","run=r4","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s5","time":"2026-01-02T00:00:00Z","hostname":"other","tags":["virtkeep","vm=u2","name=db","run=r5","files=2"],
 "summary":{"total_files_processed":2}},
{"id":"s6","time":"2026-01-02T00:00:00Z","hostname":"HOST","tags":["virtkeep"]}]`

	program := filepath.Join(t.TempDir(), "restic")
	script := "#!/bin/sh\necho \"$@\" >>\"$0.calls\"\ncase \"$*\" in *snapshots*) cat <<'END'\n" +
		strings.ReplaceAll(list, "HOST", host) + "\nEND\nesac\n"

	//nolint:gosec // It has to be executable.
	err = os.WriteFile(program, []byte(script), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer

	code := run(t.Context(), append([]string{
		command, configOption, configure(t, configuration), resticOption, program,
	}, arguments...), &stdout, &stderr)

	calls, err := os.ReadFile(program + ".calls") //nolint:gosec // The path is inside the test directory.
	if err != nil {
		t.Fatal(err)
	}

	return code, strings.ReplaceAll(string(calls), "--retry-lock 30m0s ", ""), stdout.String() + stderr.String()
}

func TestConsolidate(t *testing.T) {
	t.Parallel()

	const (
		list    = "snapshots --json --tag virtkeep\n"
		keepOne = "retention: {last: 1}"
	)

	cases := map[string]struct {
		configuration string
		calls         string
		output        string
		arguments     []string
		code          int
	}{
		"every machine": {
			configuration: keepOne, arguments: nil, code: 0,
			calls: "unlock\n" + list + "forget s3 s1 s4\nprune\n", output: "s3",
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
			calls: "unlock\n" + list + "forget s4\nprune\n", output: "s4",
		},
		"simulation": {
			configuration: keepOne, arguments: []string{"-dry-run"}, code: 0, calls: list, output: "s4",
		},
		"nothing to delete": {
			configuration: "retention: {last: 5}", arguments: []string{"db"}, code: 0,
			calls: "unlock\n" + list + "prune\n", output: "kept=2",
		},
		"without retention": {
			configuration: "machines: [{name: web}]", arguments: nil, code: exitFailure,
			calls: "unlock\n" + list, output: "does not say how many backups to keep: web",
		},
		"unknown machine": {
			configuration: keepOne, arguments: []string{webName, "missing"}, code: exitFailure,
			calls: "unlock\n" + list, output: `no backups of these machines: [\"missing\"]`,
		},
	}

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
