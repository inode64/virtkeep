package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/notify"
)

const (
	resticOption         = "-restic"
	configOption         = "-config"
	socketOption         = "-socket"
	missingFile          = "/nonexistent"
	webName              = "web"
	usbSecondary         = "usb"
	secondaryOption      = "-secondary"
	parallelOption       = "-parallel"
	allSecondariesOption = "-all-secondaries"
	metaOnlyOption       = "-meta-only"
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

// fakeProgram writes a script that takes the place of restic.
func fakeProgram(t *testing.T, script string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "restic")

	// A process that another test started meanwhile would inherit the open file, and the system does not run a program
	// that somebody can still write.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700) //nolint:gosec // It has to be executable.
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
			name: "bad region", stdout: "", stderr: "between 64KiB and 32MiB",
			arguments: []string{backupName, configOption, empty, "-region-size", "4", "vm"}, code: exitUsage,
		},
		{
			name: "region larger than a read", stdout: "", stderr: "between 64KiB and 32MiB",
			arguments: []string{backupName, configOption, empty, "-region-size", "33MiB", "vm"}, code: exitUsage,
		},
		{
			name: "no file", stdout: "", stderr: missingFile,
			arguments: []string{backupName, configOption, missingFile, "vm"}, code: exitFailure,
		},
		{
			name: "bad age", stdout: "", stderr: "maximum age",
			arguments: []string{statusName, configOption, empty, "-max-age", "0s"}, code: exitUsage,
		},
		{
			name: "no time to browse", stdout: "", stderr: "the limit",
			arguments: []string{"browse", configOption, empty, resticOption, missingFile, "-limit", "0s", "vm", "x"},
			code:      exitUsage,
		},
		{
			name: "list needs libvirt", stdout: "", stderr: "connect to libvirt",
			arguments: []string{listName, configOption, empty, socketOption, missingFile}, code: exitFailure,
		},
		{
			name: "status needs restic", stdout: "", stderr: "list the snapshots",
			arguments: []string{statusName, configOption, empty, resticOption, missingFile}, code: exitFailure,
		},
	})
}

// TestRunRestore checks what restore refuses before it reads the repository.
func TestRunRestore(t *testing.T) {
	t.Parallel()

	empty := configure(t, "{}")

	testRuns(t, []runCase{
		{
			name: "restore of a moving snapshot", stdout: "", stderr: "identifier",
			arguments: []string{restoreCommandName, configOption, empty, resticOption, missingFile, "latest", "x"},
			code:      exitUsage,
		},
		{
			name: "restore of any snapshot", stdout: "", stderr: "identifier",
			arguments: []string{restoreCommandName, configOption, empty, resticOption, missingFile, "", "x"},
			code:      exitUsage,
		},
		{
			name: "restore needs two names", stdout: "", stderr: "2 arguments",
			arguments: []string{restoreCommandName, configOption, empty, "x"}, code: exitUsage,
		},
		{
			name: "disks have no identity", stdout: "", stderr: "for a whole machine",
			arguments: []string{restoreCommandName, configOption, empty, "-disk=a", "-disk=b", "-define", "x", "y"},
			code:      exitUsage,
		},
		{
			name: "meta-only rejects disks", stdout: "", stderr: "cannot be combined",
			arguments: []string{restoreCommandName, configOption, empty, metaOnlyOption, "-disk=vda", storedID, "y"},
			code:      exitUsage,
		},
		{
			name: "meta-only rejects define", stdout: "", stderr: "cannot be combined",
			arguments: []string{restoreCommandName, configOption, empty, metaOnlyOption, "-define", storedID, "y"},
			code:      exitUsage,
		},
	})
}

func TestRunMachines(t *testing.T) {
	t.Parallel()

	const database = "database"

	machines := configure(t, "machines: [{name: web}, {name: database}]")

	testRuns(t, []runCase{
		{
			name: "every machine is tried", stdout: "", stderr: "not backed up: web, database",
			arguments: []string{backupName, configOption, machines, socketOption, missingFile}, code: exitFailure,
		},
		{
			name: "only the named machine", stdout: "", stderr: "not backed up: database\n",
			arguments: []string{backupName, configOption, machines, socketOption, missingFile, database},
			code:      exitFailure,
		},
		{
			name:   "first occurrence of each requested name",
			stdout: "",
			stderr: "not backed up: database, extra, web\n",
			arguments: []string{
				backupName, configOption, machines, socketOption, missingFile,
				database, "extra", database, webName, "extra",
			},
			code: exitFailure,
		},
		{
			name: "doctor checks the machines", stdout: "FAIL machine web", stderr: "libvirt",
			arguments: []string{
				doctorName, configOption, machines, socketOption, missingFile, resticOption, missingFile,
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

func TestEmptyRepositoryOptions(t *testing.T) {
	t.Parallel()

	for _, arguments := range [][]string{{configOption, ""}, {"-secondary="}} {
		values := newSettings("consolidate", io.Discard)
		values.addSecondary()

		// Reject an empty shell expansion before loading the default file or opening the primary.
		err := values.parseOptions(arguments)
		if !errors.Is(err, errUsage) {
			t.Errorf("%q: error = %v, want errUsage", arguments, err)
		}
	}
}

// TestPrecedence checks that the options win over the file, and the file over the default values.
// TestEmptyArguments has shell variables without a value, which would choose something that nobody asked for.
func TestEmptyArguments(t *testing.T) {
	t.Parallel()

	file := configure(t, "{}")
	target := filepath.Join(t.TempDir(), "x")

	for _, arguments := range [][]string{
		{browseName, webName, ""},
		{mountName, webName, ""},
		{restoreCommandName, "-name", "", storedID, target},
		{restoreCommandName, "-format", "", storedID, target},
		{restoreCommandName, "-format=qcow2", "-format=", "-disk", "vda", storedID, target},
		{restoreCommandName, "-disk", "", storedID, target},
		{browseName, "-mount", "", webName, target},
		{mountName, "-mount", "", webName, target},
		{config.Verify, "-read", ""},
	} {
		line := slices.Concat(arguments[:1], []string{configOption, file, resticOption, missingFile}, arguments[1:])

		code := run(t.Context(), line, io.Discard, t.Output())
		if code != exitUsage {
			t.Errorf("%q ended with %d, want %d", arguments, code, exitUsage)
		}
	}
}

// TestIncompleteNeedsID gives the name of a machine where only a snapshot is safe.
func TestIncompleteNeedsID(t *testing.T) {
	t.Parallel()

	const problem = `virtkeep: invalid arguments: "web" is not the identifier of a snapshot`

	file := configure(t, "{}")

	for _, command := range []string{browseName, mountName} {
		testRuns(t, []runCase{{
			name: command, stdout: "", stderr: problem, code: exitUsage,
			arguments: []string{
				command, configOption, file, resticOption, missingFile, "-allow-incomplete", webName, t.TempDir(),
			},
		}})
	}
}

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

func TestMachineStaging(t *testing.T) {
	t.Parallel()

	path := configure(t, `
restic: {repository: rest:https://backup.example.org/}
backup: {staging: always}
machines:
  - {name: inherited}
  - {name: direct, staging: never}
  - {name: conditional, staging: auto, region_size: 2MiB}
`)

	for _, override := range []job.Staging{"", job.StagingNever, job.StagingAuto, job.StagingAlways} {
		values := newSettings(backupName, io.Discard)
		values.addBackup()

		args := []string{configOption, path}
		if override != "" {
			args = append(args, "-staging", string(override))
		}

		err := values.parse(args)
		if err != nil {
			t.Fatal(err)
		}

		for name, policy := range map[string]job.Staging{
			"inherited": job.StagingAlways, "direct": job.StagingNever, "conditional": job.StagingAuto,
			"unlisted": job.StagingAlways,
		} {
			backup := values.newBackup(nil, "", values.Machine(name), nil, slog.New(slog.DiscardHandler))

			if override != "" {
				policy = override
			}

			if backup.Staging != policy {
				t.Errorf("%s with override %q: staging = %s, want %s", name, override, backup.Staging, policy)
			}
		}
	}
}

// TestNoHome checks that the file of the current directory, which anyone could have written, is not the default one.
func TestNoHome(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root does not use its home")
	}

	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	for _, path := range []string{defaultFile(), defaults().Libvirt.TPMDirectory} {
		if !filepath.IsAbs(path) {
			t.Errorf("%q depends on the current directory", path)
		}
	}
}

func TestRelativePathOverrides(t *testing.T) {
	t.Parallel()

	for _, contents := range []string{"{}", `
libvirt: {socket: /run/libvirt/test.sock, tpm_directory: /var/lib/test}
backup: {directory: /var/lib/test}
`} {
		path := configure(t, contents)

		// An empty path would be relative as soon as the name of a file is added to it.
		for _, option := range []string{
			socketOption + "=relative", "-tpm-directory=relative", "-directory=relative",
			socketOption + "=", "-tpm-directory=", "-directory=",
		} {
			values := newSettings(backupName, io.Discard)
			values.addLibvirt()
			values.addBackup()

			err := values.parse([]string{configOption, path, option})
			if err == nil || !errors.Is(err, errUsage) || !strings.Contains(err.Error(), "absolute") {
				t.Errorf("%s with %q: got %v, want an absolute path usage error", option, contents, err)
			}
		}

		values := newSettings(backupName, io.Discard)
		values.addLibvirt()
		values.addBackup()

		err := values.parse(
			[]string{configOption, path, socketOption, "/sock", "-tpm-directory", "/tpm", "-directory", "/work"},
		)
		if err != nil {
			t.Fatal(err)
		}

		if values.Libvirt.Socket != "/sock" || values.Libvirt.TPMDirectory != "/tpm" ||
			values.Backup.Directory != "/work" {
			t.Errorf("absolute overrides lost with %q", contents)
		}
	}
}

func TestScratchReserveCannotBeDisabled(t *testing.T) {
	t.Parallel()

	path := configure(t, "backup: {scratch_reserve: 0}")

	for _, command := range []string{backupName, doctorName} {
		values := newSettings(command, io.Discard)

		err := values.parse([]string{configOption, path})
		if err == nil || !errors.Is(err, errUsage) || !strings.Contains(err.Error(), "scratch") {
			t.Errorf("%s accepted a disabled reserve: %v", command, err)
		}
	}

	values := newSettings(backupName, io.Discard)
	values.addBackup()

	err := values.parse([]string{configOption, configure(t, "{}"), "-scratch-reserve", "0"})
	if !errors.Is(err, errUsage) {
		t.Errorf("the command line disabled the reserve: %v", err)
	}

	// A broken backup configuration must not block recovery.
	err = newSettings(restoreCommandName, io.Discard).parse([]string{configOption, path})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOptionsWinOverSecondary(t *testing.T) {
	t.Parallel()

	const program = "/new/restic"

	values := newSettings(backupName, io.Discard)
	values.addSecondary()

	err := values.parse([]string{
		configOption, configure(t, "secondaries: {usb: {repository: /usb, command: /old/restic}}"),
		resticOption, program, secondaryOption, usbSecondary,
	})
	if err != nil || values.Restic.Command != program || values.Restic.Repository != "/usb" {
		t.Errorf("settings = %+v, %v", values.Restic, err)
	}

	// This is how a replication sees it.
	if usb, _ := values.Secondary(usbSecondary); usb.Command != program {
		t.Errorf("secondary = %+v", usb)
	}
}

// TestReportWithoutTerminal checks that the reason of a failure arrives when nobody can read the log any more.
func TestRepeatedOption(t *testing.T) {
	t.Parallel()

	values := newSettings("test", io.Discard)
	list := values.addList("item", "")

	err := values.parse([]string{"-item=a", "-item=b", configOption, configure(t, "{}")})
	if want := []string{"a", "b"}; err != nil || !slices.Equal(*list, want) {
		t.Errorf("list = %q, %v, want %q", *list, err, want)
	}
}

func TestReportWithoutTerminal(t *testing.T) {
	t.Parallel()

	var received string

	server := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}

		received = string(body)
	}))
	server.Start()

	reader, terminal := io.Pipe()

	err := reader.Close()
	if err != nil {
		t.Fatal(err)
	}

	reports := newReporter(server.URL+"/ping/web", terminal, slog.String("domain", webName))

	err = reports.finish(t.Context(), errNoAnswer)
	if !errors.Is(err, errNoAnswer) || !strings.Contains(received, errNoAnswer.Error()) {
		t.Errorf("the check received %q, %v", received, err)
	}
}

// TestReport checks that each check hears about a backup that cannot even start, and that it receives the reason.
func TestReport(t *testing.T) {
	t.Parallel()

	received := make(chan string, 2)
	server := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}

		received <- request.URL.Path + " " + string(body)
	}))
	server.Start()

	path := configure(t, "backup: {parallel: 2}\nmachines: [{name: web, healthchecks: '"+server.URL+
		"/ping/web'}, {name: db, healthchecks: '"+server.URL+"/ping/db'}]")

	var stderr bytes.Buffer

	code := run(t.Context(), []string{backupName, configOption, path, socketOption, missingFile}, io.Discard, &stderr)
	if code != exitFailure {
		t.Errorf("exit code = %d", code)
	}

	reports := []string{<-received, <-received}
	slices.Sort(reports)

	for index, machine := range []string{"db", webName} {
		if !strings.HasPrefix(reports[index], "/ping/"+machine+"/fail ") ||
			!strings.Contains(reports[index], "connect to libvirt") {
			t.Errorf("the check of %s received %q", machine, reports[index])
		}
	}

	if strings.Contains(stderr.String(), "/ping/") || !strings.HasSuffix(stderr.String(), "up: web, db\n") {
		t.Errorf("stderr:\n%s", &stderr)
	}
}

func warningReceiver(t *testing.T) (string, <-chan notify.Message) {
	t.Helper()

	received := make(chan notify.Message, 1)
	server := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		var message notify.Message

		err := json.UnmarshalRead(request.Body, &message)
		if err != nil {
			t.Error(err)
		}

		received <- message
	}))
	server.Start()

	return server.URL, received
}

func TestMixedBackupFailures(t *testing.T) {
	t.Parallel()

	address, received := warningReceiver(t)
	path := configure(t, "machines: [{name: a}, {name: b}, {name: c}, {name: d}]\n"+
		"notifiers: {hook: {type: webhook, webhook: '"+address+"'}}")
	values := newSettings(backupName, io.Discard)

	err := values.parse([]string{configOption, path})
	if err != nil {
		t.Fatal(err)
	}

	failures := []error{io.ErrUnexpectedEOF, nil, errors.Join(job.ErrBusy), io.ErrClosedPipe}

	err = values.summarize(t.Context(), values.Machines, failures)

	summary, found := errors.AsType[*machinesError](err)
	if !found || !slices.Equal(summary.names, []string{"a", "c", "d"}) || !errors.Is(summary.reasons, job.ErrBusy) {
		t.Fatalf("unexpected backup summary: %v", err)
	}

	select {
	case message := <-received:
		want := "a: " + io.ErrUnexpectedEOF.Error() + "\n\nd: " + io.ErrClosedPipe.Error()
		if message.Event != eventFailed || !strings.HasSuffix(message.Subject, "2 failed backups") ||
			message.Text != want {
			t.Errorf("unexpected warning: %+v", message)
		}
	default:
		t.Error("missing warning for failed backups")
	}
}

// TestWarnings checks what the administrator receives, and that nothing is sent without a problem or a request.
func TestWarnings(t *testing.T) {
	t.Parallel()

	address, received := warningReceiver(t)
	path := configure(t, "machines: [{name: web}]\nnotifiers: {hook: {type: webhook, webhook: '"+address+"'}}")

	cases := []struct {
		event     string
		text      string
		arguments []string
	}{
		{event: "", text: "", arguments: []string{statusName}},
		{event: eventLate, text: "list the snapshots", arguments: []string{statusName, "-notify"}},
		{
			event:     eventFailed,
			text:      "web: connect to libvirt",
			arguments: []string{backupName, socketOption, missingFile},
		},
		{event: eventTest, text: "work", arguments: []string{doctorName, "-notify", socketOption, missingFile}},
	}

	for _, test := range cases {
		arguments := append(slices.Clone(test.arguments), configOption, path, resticOption, missingFile)

		if code := run(t.Context(), arguments, io.Discard, io.Discard); code != exitFailure {
			t.Errorf("%q ended with %d", arguments, code)
		}

		var message notify.Message

		// The program has waited for the answer, so the message is already here.
		select {
		case message = <-received:
		default:
		}

		if message.Event != test.event || !strings.Contains(message.Text, test.text) {
			t.Errorf("%q sent %+v", test.arguments, message)
		}
	}
}

// TestReadDuringCheck asks for what can be answered while "restic check" has the repository for itself.
func TestReadDuringCheck(t *testing.T) {
	t.Parallel()

	program := fakeProgram(t, `case "$*" in
*--no-lock*snapshots*|*--no-lock*dump*|*--no-lock*ls*) ;;
*) echo 'repository is locked' >&2; exit 11 ;;
esac
`+storedBackupScript(2, `"virtkeep","files=2"`))
	path := configure(t, "backup: {max_age: 1000000h}\nretention: {last: 1}\nsecondaries: {usb: {repository: /copy}}")

	for _, arguments := range [][]string{
		{statusName},
		{snapshotsName},
		{inspectName, storedID},
		{config.Consolidate, dryRunOption},
		{restoreCommandName, dryRunOption, storedID, filepath.Join(t.TempDir(), "copy")},
	} {
		var output strings.Builder

		command := slices.Concat(arguments[:1], []string{configOption, path, resticOption, program}, arguments[1:])

		code := run(t.Context(), command, io.Discard, &output)
		if code != 0 {
			t.Errorf("%s: exit code = %d: %s", arguments, code, &output)
		}
	}
}

func TestReporterRetry(t *testing.T) {
	t.Parallel()

	var log strings.Builder

	reports := newReporter("", &log, slog.String("domain", webName))
	first, retry := reports.run, uuid.New()
	reports.start(t.Context(), first)
	reports.start(t.Context(), retry)

	err := reports.finish(t.Context(), errNoAnswer)
	if !errors.Is(err, errNoAnswer) || !strings.Contains(log.String(), "domain=web run="+retry.String()) ||
		strings.Contains(log.String(), first.String()) {
		t.Errorf("retry: %v, %s", err, &log)
	}
}

// TestInOrder has machines that keep working after they get their turn, and one that fails before.
func TestInOrder(t *testing.T) {
	t.Parallel()

	const count, failed = 50, 7

	var (
		mutex sync.Mutex
		turns []int
	)

	finished := make(chan struct{})

	inOrder(count, func(index int, entered func()) {
		mutex.Lock()

		turns = append(turns, index)
		if len(turns) == count {
			close(finished)
		}
		mutex.Unlock()

		if index == failed {
			return
		}

		entered()
		<-finished
	})

	if len(turns) != count || !slices.IsSorted(turns) {
		t.Errorf("the machines took their turns in the order %v", turns)
	}
}

func TestRestoreDryRun(t *testing.T) {
	t.Parallel()

	program := storedBackup(t, 2, `"virtkeep","files=2"`)
	file := configure(t, "{}")
	parent := t.TempDir()
	existing := filepath.Join(parent, "taken")

	err := os.Mkdir(existing, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	testRuns(t, []runCase{
		{
			name:   "machine qcow2",
			stdout: "mode: machine (format=qcow2)\ndisks: vda\n",
			stderr: "",
			arguments: []string{
				restoreCommandName, configOption, file, resticOption, program,
				dryRunOption, storedID, filepath.Join(parent, "fresh"),
			},
			code: 0,
		},
		{
			name:   "meta-only existing destination",
			stdout: "mode: metadata (format=none)\ndisks: none\n",
			stderr: "",
			arguments: []string{
				restoreCommandName, configOption, file, resticOption, program,
				dryRunOption, metaOnlyOption, storedID, existing,
			},
			code: 0,
		},
	})
}

func TestEnrichForecastSpace(t *testing.T) {
	t.Parallel()

	values := newSettings(backupName, io.Discard)
	values.Backup.Directory = t.TempDir()
	values.Backup.ScratchReserve = 1 << 20

	machine := values.Machine(webName)
	backup := values.newBackup(nil, "", machine, nil, slog.New(slog.DiscardHandler))
	forecast := job.Forecast{
		Reason:     "parent s1",
		DiskBytes:  4 << 30,
		WholeBytes: 1 << 30,
		Full:       false,
	}

	got := values.enrichForecast(forecast, machine, backup, false)
	for _, want := range []string{"disks=4GiB whole=1GiB", "workdir_free=", "reserve=1MiB"} {
		if !strings.Contains(got, want) {
			t.Errorf("reason %q does not contain %q", got, want)
		}
	}
}
