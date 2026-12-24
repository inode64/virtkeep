package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	backupName   = "backup"
	doctorName   = "doctor"
	configOption = "-config"
	socketOption = "-socket"
	missingFile  = "/nonexistent"
)

// configure writes a configuration file. Every test needs its own one: the default file can describe real machines.
func configure(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "virtkeep.yaml")

	err := os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

type runCase struct {
	name      string
	stdout    string
	stderr    string
	arguments []string
	code      int
}

func TestRun(t *testing.T) {
	t.Parallel()

	empty := configure(t, "backup: {}")

	testRuns(t, []runCase{
		{name: "version", stdout: "virtkeep ", stderr: "", arguments: []string{"version"}, code: 0},
		{name: "help", stdout: "Usage:", stderr: "", arguments: []string{"help"}, code: 0},
		{name: "command help", stdout: "", stderr: "(default 4MiB)", arguments: []string{backupName, "-h"}, code: 0},
		{name: "no command", stdout: "", stderr: "Usage:", arguments: nil, code: exitUsage},
		{name: "unknown", stdout: "", stderr: `"other"`, arguments: []string{"other"}, code: exitUsage},
		{
			name: "no machines", stdout: "", stderr: "name a machine",
			arguments: []string{backupName, configOption, empty}, code: exitUsage,
		},
		{
			name: "bad region", stdout: "", stderr: "at least 64KiB",
			arguments: []string{backupName, configOption, empty, "-region-size", "4", "vm"}, code: exitUsage,
		},
		{
			name: "no file", stdout: "", stderr: missingFile,
			arguments: []string{backupName, configOption, missingFile, "vm"}, code: exitFailure,
		},
		{
			name: "bad age", stdout: "", stderr: "maximum age",
			arguments: []string{"status", configOption, empty, "-max-age", "0s"}, code: exitUsage,
		},
		{
			name: "list needs libvirt", stdout: "", stderr: "connect to libvirt",
			arguments: []string{"list", configOption, empty, socketOption, missingFile}, code: exitFailure,
		},
		{
			name: "status needs restic", stdout: "", stderr: "list the snapshots",
			arguments: []string{"status", configOption, empty, "-restic", missingFile}, code: exitFailure,
		},
		{
			name: "restore needs two names", stdout: "", stderr: "2 arguments",
			arguments: []string{"restore", configOption, empty, "x"}, code: exitUsage,
		},
	})
}

func TestRunMachines(t *testing.T) {
	t.Parallel()

	machines := configure(t, "machines: [{name: web}, {name: database}]")

	testRuns(t, []runCase{
		{
			name: "every machine is tried", stdout: "", stderr: "not backed up: web, database",
			arguments: []string{backupName, configOption, machines, socketOption, missingFile}, code: exitFailure,
		},
		{
			name: "only the named machine", stdout: "", stderr: "not backed up: database\n",
			arguments: []string{backupName, configOption, machines, socketOption, missingFile, "database"},
			code:      exitFailure,
		},
		{
			name: "doctor checks the machines", stdout: "FAIL machine web", stderr: "libvirt",
			arguments: []string{
				doctorName, configOption, machines, socketOption, missingFile, "-restic", missingFile,
			},
			code: exitFailure,
		},
	})
}

func testRuns(t *testing.T, cases []runCase) {
	t.Helper()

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

// TestPrecedence checks that the options win over the file, and the file over the default values.
func TestPrecedence(t *testing.T) {
	t.Parallel()

	values := newSettings(backupName, io.Discard)
	values.addBackup()

	path := configure(t, "backup: {region_size: 1MiB, timeout: 2h}")

	err := values.parse([]string{"-timeout", "3h", configOption, path, "vm"})
	if err != nil {
		t.Fatal(err)
	}

	got := values.Backup
	if got.RegionSize != 1<<20 || got.Timeout != 3*time.Hour || got.ScratchReserve != defaultReserve {
		t.Errorf("settings = %+v", got)
	}

	if values.file != path || values.flags.NArg() != 1 {
		t.Errorf("file = %q, arguments = %q", values.file, values.flags.Args())
	}
}

// TestReport checks that a check hears about a backup that cannot even start, and that it receives the reason.
func TestReport(t *testing.T) {
	t.Parallel()

	received := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}

		received <- request.URL.Path + " " + string(body)
	}))
	t.Cleanup(server.Close)

	path := configure(t, "machines: [{name: web, healthchecks: '"+server.URL+"/ping/key'}]")

	var stderr bytes.Buffer

	code := run(t.Context(), []string{backupName, configOption, path, socketOption, missingFile}, io.Discard, &stderr)
	if code != exitFailure {
		t.Errorf("exit code = %d", code)
	}

	start, end := <-received, <-received
	if start != "/ping/key/start " || !strings.HasPrefix(end, "/ping/key/fail ") ||
		!strings.Contains(end, "connect to libvirt") || strings.Contains(stderr.String(), "/ping/key") {
		t.Errorf("received %q and %q; stderr:\n%s", start, end, &stderr)
	}
}
