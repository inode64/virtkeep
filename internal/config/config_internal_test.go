package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/notify"
)

func TestExampleIsValid(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("../../examples/virtkeep.yaml")
	if err != nil {
		t.Fatal(err)
	}

	got := defaults()

	err = got.decode(data)
	if err != nil {
		t.Fatal(err)
	}

	err = got.Backup.Validate()
	if err != nil {
		t.Error(err)
	}

	want := Backup{
		Directory: "/var/lib/virtkeep", RegionSize: 4 << 20, ScratchReserve: 1 << 30, Timeout: 24 * time.Hour,
		MaxAge: 26 * time.Hour, Freeze: job.FreezeTry, PoweredOff: job.PoweredOffFail,
		Staging: job.StagingAuto, StagingLimit: 16 << 30, Parallel: 1, ParallelFull: 1,
		FreezeEvery: 0, CompareEvery: 720 * time.Hour, Hooks: job.Hooks{},
	}
	if got.Backup != want {
		t.Errorf("the backup section was read as %+v", got.Backup)
	}

	database := got.Machine("database")
	if len(got.Machines) != 2 || !slices.Equal(got.Machine("web").Disks.Include, []string{"vda"}) ||
		!slices.Equal(database.Disks.Exclude, []string{"vdb"}) ||
		database.Freeze != job.FreezeRequire || database.PoweredOff != job.PoweredOffStart ||
		database.MaxAge != 2*time.Hour ||
		got.Notifiers["ops-email"].Type != notify.TypeEmail {
		t.Errorf("the example was read as %+v", got)
	}
}

// defaults has the paths that every command sets before it reads the file.
func defaults() Config {
	var values Config

	values.Libvirt.Socket, values.Libvirt.TPMDirectory = "/run/socket", "/var/lib/tpm"
	values.Backup.Directory = "/var/lib/work"

	return values
}

func TestDecodeKeepsWhatIsNotSet(t *testing.T) {
	t.Parallel()

	got := defaults()

	got.Backup.Directory, got.Backup.Timeout = "/default", time.Hour

	err := got.decode([]byte("backup: {timeout: 2h}\nlibvirt:\n"))
	if err != nil {
		t.Fatal(err)
	}

	if got.Backup.Directory != "/default" || got.Backup.Timeout != 2*time.Hour {
		t.Errorf("backup = %+v", got.Backup)
	}

	other := got.Machine("other")
	if other.Name != "other" || other.Disks.Include != nil || other.Disks.Exclude != nil {
		t.Errorf("a machine that is not configured has the settings %+v", other)
	}
}

func TestBackupMachines(t *testing.T) {
	t.Parallel()

	values := defaults()

	err := values.decode([]byte(`
machines:
  - {name: first, include: [vda]}
  - {name: second, staging: never, region_size: 2MiB}
`))
	if err != nil {
		t.Fatal(err)
	}

	scheduled := slices.Clone(values.Machines)
	selected := values.BackupMachines([]string{"second", "extra", "first", "extra", "second"})
	want := []Machine{scheduled[1], values.Machine("extra"), scheduled[0]}

	if !reflect.DeepEqual(selected, want) {
		t.Errorf("selection = %+v, want %+v", selected, want)
	}

	if !reflect.DeepEqual(values.BackupMachines(nil), scheduled) || values.Configured("extra") {
		t.Error("a named backup changed the scheduled selection")
	}
}

func TestInvalidDiskSelection(t *testing.T) {
	t.Parallel()

	for _, option := range []string{
		"include: []", "include: null", "include: [' ']", "include: [vda, vda]",
		"exclude: [/dev/vdb]", "exclude: ['vd*']", "exclude: [vda, vda]",
		"include: [vda, null]", "exclude: [null]", "exclude: null",
		"exclude: ['vda,vdb']", `exclude: ["vdb\0"]`, "include: [vda;vdb]",
	} {
		got := defaults()

		err := got.decode([]byte("machines: [{name: db, " + option + "}]"))
		if !errors.Is(err, errInvalid) {
			t.Errorf("%s: error = %v, want errInvalid", option, err)
		}
	}
}

func TestDiskTargetNames(t *testing.T) {
	t.Parallel()

	got := defaults()

	err := got.decode([]byte("machines: [{name: db, include: [ioemu:hda, xvda_1, nvme0n1p2], exclude: [vds]}]"))
	if err != nil {
		t.Fatal(err)
	}
}

func TestNullMachineSelection(t *testing.T) {
	t.Parallel()

	for _, data := range []string{
		"machines: null",
		"machines:\n  # - name: db\n",
		"machines: [null]",
		"machines: [{name: db}, null]",
	} {
		got := defaults()

		err := got.decode([]byte(data))
		if !errors.Is(err, errInvalid) {
			t.Errorf("decoded %q with error %v, want errInvalid", data, err)
		}
	}
}

func TestRetentionValues(t *testing.T) {
	t.Parallel()

	for data, want := range map[string]error{
		"retention: {last: 1, daily: null}":                                     errInvalid,
		"retention:\n  last: 1\n  keep_incomplete: # 24h\n":                     errInvalid,
		"machines: [{name: web, retention: {daily: 2, weekly: ~}}]":             errInvalid,
		"machines: [{name: web, retention: {daily: 2, keep_incomplete: null}}]": errInvalid,
		"retention: {last: 1, daily: 0, keep_incomplete: 0s}":                   nil,
		"machines: [{name: web, retention: {}}]":                                nil,
	} {
		got := defaults()

		err := got.decode([]byte(data))
		if !errors.Is(err, want) {
			t.Errorf("decoded %q with error %v, want %v", data, err, want)
		}
	}
}

func TestHooksConfiguration(t *testing.T) {
	t.Parallel()

	valid := defaults()

	err := valid.decode([]byte(`
backup:
  hooks:
    pre: {command: ["/usr/local/sbin/quiesce", "--start"], timeout: 1m}
    post: {command: ["/usr/local/sbin/quiesce", "--stop"]}
machines:
  - name: db
    hooks:
      pre: {command: ["/usr/local/sbin/db-freeze"], timeout: 30s}
`))
	if err != nil {
		t.Fatalf("valid hooks rejected: %v", err)
	}

	effective := valid.Machine("db").Hooks.Effective(valid.Backup.Hooks)
	if effective.Pre == nil || effective.Pre.Command[0] != "/usr/local/sbin/db-freeze" ||
		effective.Post == nil || effective.Post.Command[0] != "/usr/local/sbin/quiesce" {
		t.Errorf("effective hooks = %+v", effective)
	}

	for name, data := range map[string]string{
		"null backup hooks":      "backup: {hooks: null}",
		"null pre hook":          "backup: {hooks: {pre: null}}",
		"null hook command":      "backup: {hooks: {pre: {command: null}}}",
		"null hook command item": "backup: {hooks: {pre: {command: [/bin/true, null]}}}",
		"null hook timeout":      "backup: {hooks: {pre: {command: [/bin/true], timeout: null}}}",
		"relative executable":    "machines: [{name: db, hooks: {pre: {command: [script.sh]}}}]",
		"negative timeout":       "machines: [{name: db, hooks: {post: {command: [/bin/true], timeout: -1s}}}]",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := defaults()

			err := got.decode([]byte(data))
			if !errors.Is(err, errInvalid) {
				t.Errorf("error = %v, want errInvalid", err)
			}
		})
	}
}

func TestNullBackupAndMachineValues(t *testing.T) {
	t.Parallel()

	for name, data := range map[string]string{
		"null freeze":         "machines: [{name: db, freeze: null}]",
		"null powered_off":    "machines: [{name: db, powered_off: null}]",
		"null machine region": "machines: [{name: db, region_size: null}]",
		"null machine freeze": "machines: [{name: db, freeze_every: null}]",
		"null machine age":    "machines: [{name: db, max_age: null}]",
		"null backup freeze":  "backup: {freeze: null}",
		"null backup staging": "backup: {staging: null}",
		"null backup off":     "backup: {powered_off: null}",
		"null backup reserve": "backup: {scratch_reserve: null}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := defaults()

			err := got.decode([]byte(data))
			if !errors.Is(err, errInvalid) {
				t.Errorf("error = %v, want errInvalid", err)
			}
		})
	}
}

func TestDecodeRejects(t *testing.T) {
	t.Parallel()

	//nolint:gosec // None of them is a real password.
	cases := map[string]string{
		"empty file":            "# nothing\n",
		"unknown key":           "backup: {time_out: 1h}",
		"repeated key":          "backup: {timeout: 1h, timeout: 2h}",
		"two documents":         "backup: {}\n---\nbackup: {}",
		"time without unit":     "backup: {timeout: 5}",
		"small machine region":  "machines: [{name: db, region_size: 0}]",
		"large machine region":  "machines: [{name: db, region_size: 33MiB}]",
		"unknown unit":          "backup: {region_size: 4MB}",
		"negative size":         "backup: {region_size: -1}",
		"relative directory":    "backup: {directory: work}",
		"relative repository":   "restic: {repository: copies}",
		"colon in local path":   "restic: {repository: 'copies/2026:01'}",
		"relative local":        "restic: {repository: 'local:copies'}",
		"relative password":     "restic: {password_file: password}",
		"two passwords":         "restic: {password_file: /p, password_command: pass}",
		"password in variables": "restic: {environment: {RESTIC_PASSWORD: x}}",
		"wrong variable":        "restic: {environment: {A=B: x}}",
		"unprotected primary":   "restic: {protect_pending: false}",
		"unnamed machine":       "machines: [{exclude: [vdb]}]",
		"excluded twice":        "exclude_machines: [a, a]",
		"excluded configured":   "machines: [{name: a}]\nexclude_machines: [a]",
		"repeated machine":      "machines: [{name: web}, {name: web}]",
		"machine without key":   "machines: [web]",
		"wrong check":           "machines: [{name: web, healthchecks: hc.example.org/ping/x}]",
		"wrong staging":         "backup: {staging: sometimes}",
		"machine staging":       "machines: [{name: db, staging: sometimes}]",
		"null staging":          "machines: [{name: db, staging: null}]",
		"empty staging":         "machines: [{name: db, staging: ''}]",
		"wrong freeze":          "backup: {freeze: sometimes}",
		"wrong notifier":        "notifiers: {ops: {type: slack}}",
		"negative freeze":       "machines: [{name: vm, freeze_every: -1s}]",
		"negative age":          "machines: [{name: web, max_age: -1h}]",
		"negative retention":    "retention: {daily: -1}",
		"wrong own retention":   "machines: [{name: web, retention: {last: -1}}]",
		"valueless retention":   "retention: {last: 1}\nmachines:\n  - name: web\n    retention:\n    # last: 9\n",
		"unknown period":        "retention: {minutely: 1}",
		"unnamed secondary":     "secondaries: {'': {repository: /copies}}",
		"null secondaries":      "secondaries: null",
		"null secondary":        "secondaries: {usb: null}",
		"empty secondary":       "secondaries: {offsite: {password_file: /p}}",
		"relative secondary":    "secondaries: {offsite: {repository: copies}}",
		"unknown command":       "healthchecks: {backup: 'https://hc.example.org/ping/x'}",
		"wrong command check":   "healthchecks: {consolidate: hc.example.org/ping/x}",
	}

	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := defaults()

			err := got.decode([]byte(data))
			if !errors.Is(err, errInvalid) {
				t.Errorf("error = %v, want errInvalid", err)
			}
		})
	}
}

// TestEmptyPaths has paths that would be relative as soon as the name of a file is added to them.
func TestEmptyPaths(t *testing.T) {
	t.Parallel()

	got, want := defaults(), defaults()

	err := got.decode([]byte("libvirt: {socket: '', tpm_directory: ''}\nbackup: {directory: ''}"))
	if err != nil || got.Libvirt != want.Libvirt || got.Backup.Directory != want.Backup.Directory {
		t.Errorf("libvirt = %+v, directory = %q, %v", got.Libvirt, got.Backup.Directory, err)
	}

	// The repository has no default path. Leaving it blank could select a different one.
	for name, data := range map[string]string{
		"empty local path": "restic: {repository: 'local:'}",
		"null restic":      "restic: null",
		"null repository":  "restic: {repository: null}",
		"empty repository": "restic: {repository: ''}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			values := defaults()

			err := values.decode([]byte(data))
			if !errors.Is(err, errInvalid) {
				t.Errorf("repository without a path: error = %v, want errInvalid", err)
			}
		})
	}
}

func TestErrorsDoNotShowCredentials(t *testing.T) {
	t.Parallel()

	const value = "must-not-be-shown"

	for _, data := range []string{
		`restic: {environment: {"KEY=` + value + `": ""}}`,
		"restic: {environment: {KEY: [" + value + "]}}",
		"restic: {environment: [KEY=" + value + "]}",
		"restic: {environment: {RESTIC_PASSWORD: " + value + "}}",
		"restic: {environment: {KEY: '" + value + "}}",
	} {
		got := defaults()

		err := got.decode([]byte(data))
		if err == nil || strings.Contains(err.Error(), value) {
			t.Errorf("%s gave %v", data, err)
		}
	}
}

func TestLoadChecksWhoHasAccess(t *testing.T) {
	t.Parallel()

	cases := []struct {
		want error
		mode os.FileMode
	}{{nil, 0o600}, {nil, 0o640}, {errMode, 0o644}, {errMode, 0o660}, {errMode, 0o602}}

	for _, test := range cases {
		path := filepath.Join(t.TempDir(), "virtkeep.yaml")

		err := errors.Join(os.WriteFile(path, []byte("backup: {}"), 0o600), os.Chmod(path, test.mode))
		if err != nil {
			t.Fatal(err)
		}

		got := defaults()

		err = got.Load(path)
		if !errors.Is(err, test.want) {
			t.Errorf("mode %04o gave %v, want %v", test.mode, err, test.want)
		}
	}
}

func TestEnviron(t *testing.T) {
	t.Parallel()

	base := []string{
		"PATH=/bin", "RESTIC_REPOSITORY_FILE=/old", "RESTIC_PASSWORD=old", "RESTIC_REST_USERNAME=old",
	}

	for _, data := range []string{"{}", "restic: {}", "restic: {command: restic}"} {
		values := defaults()

		err := values.decode([]byte(data))
		if err != nil {
			t.Fatal(err)
		}

		if got := values.Restic.Environ(base); !slices.Equal(got, base) {
			t.Errorf("%s changed the environment to %q", data, got)
		}
	}

	configured := Restic{
		UploadLimit: nil, DownloadLimit: nil, Rotation: nil, ProtectPending: nil,
		Environment: map[string]string{"RESTIC_CACHE_DIR": "/cache"},
		Command:     "", Repository: "/new", PasswordFile: "", PasswordCommand: "pass show x",
	}
	want := []string{
		"PATH=/bin", "RESTIC_REST_USERNAME=old", "RESTIC_REPOSITORY=/new", "RESTIC_PASSWORD_COMMAND=pass show x",
		"RESTIC_CACHE_DIR=/cache",
	}

	if got := configured.Environ(base); !slices.Equal(got, want) {
		t.Errorf("environment = %q, want %q", got, want)
	}
}

func TestSize(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]Size{
		"0": 0, "1000": 1000, "1048576": 1 << 20, "4MiB": 4 << 20, "64 KiB": 64 << 10, "1536MiB": 1536 << 20,
		"2TiB": 2 << 40,
	} {
		var got, again Size

		err := got.UnmarshalText([]byte(text))
		if err != nil || got != want {
			t.Errorf("%q = %d, %v, want %d", text, got, err, want)
		}

		err = again.UnmarshalText([]byte(got.String()))
		if err != nil || again != want {
			t.Errorf("%q was written as %q, which is %d, %v", text, got, again, err)
		}
	}

	for _, text := range []string{"", "MiB", "4MB", "4mib", "1.5GiB", "-1", "0x10", "17179869184GiB"} {
		var got Size

		err := got.UnmarshalText([]byte(text))
		if !errors.Is(err, errSize) {
			t.Errorf("%q gave %d, %v, want errSize", text, got, err)
		}
	}
}

func TestSecondary(t *testing.T) {
	t.Parallel()

	const main = "/usr/bin/restic"

	got := defaults()

	err := got.decode([]byte(`
restic: {command: ` + main + `, repository: /main, password_file: /p, upload_limit: 1MiB, environment: {A: "1", B: "1"}}
secondaries:
  usb: {repository: /usb}
  offsite: {repository: 'rest:https://backup.example.org/', password_command: pass, upload_limit: 0,
    environment: {B: "2"}}
`))
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]Restic{
		"usb": {
			Environment:     map[string]string{"A": "1", "B": "1"},
			Command:         main,
			Repository:      "/usb",
			PasswordFile:    "/p",
			PasswordCommand: "",
			UploadLimit:     new(Size(1 << 20)),
			DownloadLimit:   nil,
			Rotation:        nil, ProtectPending: nil,
		},
		"offsite": {
			Environment: map[string]string{"A": "1", "B": "2"}, Command: main,
			Repository: "rest:https://backup.example.org/", PasswordFile: "", PasswordCommand: "pass",
			UploadLimit: new(Size(0)), DownloadLimit: nil, Rotation: nil, ProtectPending: nil,
		},
	}

	for name, want := range cases {
		secondary, found := got.Secondary(name)
		if !found || !reflect.DeepEqual(secondary, want) {
			t.Errorf("%s = %+v, want %+v", name, secondary, want)
		}
	}

	if _, found := got.Secondary("other"); found {
		t.Error("it found a repository that is not configured")
	}
}

func TestHealthchecksPrune(t *testing.T) {
	t.Parallel()

	got := defaults()

	err := got.decode([]byte("healthchecks: {prune: 'https://hc.example.org/ping/0000'}\n"))
	if err != nil {
		t.Fatalf("prune healthcheck rejected: %v", err)
	}
}
