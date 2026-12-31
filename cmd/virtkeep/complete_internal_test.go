package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// TestCompletionOffersWhatTheHelpNames completes lines whose last word is the one being typed.
func TestCompletionOffersWhatTheHelpNames(t *testing.T) {
	t.Parallel()

	const secondaryNames = "offsite usb"

	file := configure(t, "machines: [{name: web}, {name: database}]\n"+
		"secondaries: {usb: {repository: /usb}, offsite: {repository: /offsite}}\n")

	for _, test := range []struct{ line, want string }{
		{"re", "replicate repositories restore"},
		{"nothing ", ""},
		{"version ", ""},
		{"completion ", "bash"},
		{"completion bash ", ""},
		{"replicate -", "-config -parallel -restic -secondary"},
		{"replicate --", "--config --parallel --restic --secondary"},
		{"replicate -config FILE -secondary ", secondaryNames},
		{"prune -", "-config -restic -secondary"},
		{"prune -config FILE -secondary ", secondaryNames},
		{"status -config ", ""},
		{"status ", "-config -json -max-age -notify -restic -secondary"},
		{"restore -", "-allow-incomplete -at -config -connect -define -disk -dry-run -format -latest -meta-only " +
			"-name -restic -secondary -socket -tpm-directory"},
		{"restore -latest -config FILE w", webName},
		{"restore -at ", "latest yesterday"},
		{"restore -format ", "qcow2 raw"},
		{"restore 1a2b3c4d ", ""},
		{"backup -freeze ", "never require try"},
		{"backup --powered-off=", "--powered-off=fail --powered-off=start"},
		{"backup -staging a", "always auto"},
		{"backup -dry-run -config FILE ", "database web"},
		{"backup -config=FILE -- d", "database"},
		{"backup -config FILE web ", "database web"},
		{"backup -config FILE web -", ""},
		{"backup -config " + missingFile + " w", ""},
		{"browse -config FILE -raw w", "web"},
		{"mount -config FILE -raw w", "web"},
		{"mounts -", jsonOption},
		{"unm", "unmount"},
		{"browse -config FILE web ", ""},
		{"status -config FILE -secondary ", secondaryNames},
		{"status --config FILE -secondary=u", "-secondary=usb"},
		{"backup -config FILE -secondary=", ""},
	} {
		var stdout, stderr bytes.Buffer

		words := strings.Split(strings.ReplaceAll(test.line, "FILE", file), " ")

		code := run(t.Context(), append([]string{completeName}, words...), &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Errorf("completing %q: code %d, stderr %q", test.line, code, stderr.String())
		}

		if got := strings.Join(strings.Fields(stdout.String()), " "); got != test.want {
			t.Errorf("completing %q = %q, want %q", test.line, got, test.want)
		}
	}
}

// TestCompletionKnowsEveryCommand compares the usage, where the names come from, with the commands that exist.
func TestCompletionKnowsEveryCommand(t *testing.T) {
	t.Parallel()

	for command := range synopses() {
		var stderr bytes.Buffer

		run(t.Context(), []string{command, "-h"}, io.Discard, &stderr)

		if strings.Contains(stderr.String(), "unknown command") {
			t.Errorf("the usage names %q, which does not exist", command)
		}
	}
}

func TestCompletionPrintsTheScript(t *testing.T) {
	t.Parallel()

	testRuns(t, []runCase{
		{
			name: "script", stdout: "\ncomplete -o default -F _virtkeep virtkeep\n", stderr: "",
			arguments: []string{completionName, bashName}, code: 0,
		},
		{name: "no shell", stdout: "", stderr: bashName, arguments: []string{completionName}, code: exitUsage},
		{
			name: "other shell", stdout: "", stderr: bashName,
			arguments: []string{completionName, "tcsh"}, code: exitUsage,
		},
	})
}
