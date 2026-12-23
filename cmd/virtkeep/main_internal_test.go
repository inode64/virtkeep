package main

import (
	"bytes"
	"strings"
	"testing"
)

const backupName = "backup"

func TestRun(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		stdout    string
		stderr    string
		arguments []string
		code      int
	}{
		{name: "version", stdout: "virtkeep ", stderr: "", arguments: []string{"version"}, code: 0},
		{name: "help", stdout: "Usage:", stderr: "", arguments: []string{"help"}, code: 0},
		{name: "command help", stdout: "", stderr: "-region-size", arguments: []string{backupName, "-h"}, code: 0},
		{name: "no command", stdout: "", stderr: "Usage:", arguments: nil, code: exitUsage},
		{name: "unknown", stdout: "", stderr: `"other"`, arguments: []string{"other"}, code: exitUsage},
		{name: "no domain", stdout: "", stderr: "1 arguments", arguments: []string{backupName}, code: exitUsage},
		{
			name: "bad region", stdout: "", stderr: "positive",
			arguments: []string{backupName, "-region-size", "0", "vm"}, code: exitUsage,
		},
		{
			name: "no daemon", stdout: "FAIL", stderr: "libvirt",
			arguments: []string{"doctor", "-socket", "/nonexistent"}, code: exitFailure,
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			if got := run(t.Context(), test.arguments, &stdout, &stderr); got != test.code {
				t.Errorf("exit code = %d, want %d", got, test.code)
			}

			if !strings.Contains(stdout.String(), test.stdout) || !strings.Contains(stderr.String(), test.stderr) {
				t.Errorf("stdout:\n%s\nstderr:\n%s", &stdout, &stderr)
			}
		})
	}
}
