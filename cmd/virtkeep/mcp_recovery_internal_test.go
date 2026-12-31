package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/recovery"
)

func TestRecoveryBoundary(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "recovery")

	err := os.Mkdir(root, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	outside := t.TempDir()

	err = os.Symlink(outside, filepath.Join(root, "link"))
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"", ".", "..", "/", "link", "vm/guest", "../vm", outside, root + "/../escape"} {
		_, err = recoveryPath(root, name)
		if !errors.Is(err, errDestination) {
			t.Errorf("destination %q: %v", name, err)
		}
	}

	target := filepath.Join(root, "disk.raw")

	for _, name := range []string{"disk.raw", target} {
		got, pathErr := recoveryPath(root, name)
		if pathErr != nil || got != target {
			t.Errorf("destination %q: %q, %v", name, got, pathErr)
		}
	}
}

// TestFailedMountLeavesNothing keeps the directories that already existed.
func TestFailedMountLeavesNothing(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	err := os.Mkdir(filepath.Join(root, "old"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	values := newSettings(mcpName, t.Output())

	err = values.parse([]string{configOption, configure(t, "{}"), resticOption, fakeProgram(t, "exit 1")})
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"new", "old"} {
		var input mountInput

		input.Machine, input.Directory = webName, name

		_, err = values.mountBackup(t.Context(), root, browseName, input)
		if err == nil {
			t.Fatal("it mounted a backup that does not exist")
		}
	}

	left, err := os.ReadDir(root)
	if err != nil || len(left) != 1 || left[0].Name() != "old" {
		t.Errorf("the recovery directory has %v, %v", left, err)
	}
}

// archive writes what restic dump gives for a directory.
func archive(t *testing.T, files map[string]string) string {
	t.Helper()

	var content bytes.Buffer

	writer := tar.NewWriter(&content)

	for name, text := range files {
		var header tar.Header

		header.Name, header.Typeflag, header.Mode, header.Size = name, tar.TypeReg, 0o600, int64(len(text))

		err := writer.WriteHeader(&header)
		if err == nil {
			_, err = io.WriteString(writer, text)
		}

		if err != nil {
			t.Fatal(err)
		}
	}

	path := filepath.Join(t.TempDir(), "archive.tar")

	err := errors.Join(writer.Close(), os.WriteFile(path, content.Bytes(), 0o600))
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func TestRestoreRejectsEmptyDisks(t *testing.T) {
	t.Parallel()

	session := connectAssistant(t, "libvirt: {socket: /nonexistent}", "echo '[]'", true)

	for _, disks := range []any{[]string{}, nil, []string{""}, []string{"vda", ""}} {
		text, failed := ask(t, session, restoreCommandName, map[string]any{
			snapshotField: storedID, destinationField: "copy", "disks": disks,
		})
		if !failed || !strings.Contains(text, "disks") && !strings.Contains(text, "empty") {
			t.Errorf("disks %#v: %s", disks, text)
		}
	}

	for _, fileSystems := range []any{nil, []string{""}, []string{"/dev/sda1", ""}} {
		text, failed := ask(t, session, browseName, map[string]any{
			machineField: webName, directoryField: mountDirectory, "file_systems": fileSystems,
		})
		if !failed || (!strings.Contains(text, "file_systems") && !strings.Contains(text, "empty")) {
			t.Errorf("file_systems %#v: %s", fileSystems, text)
		}
	}
}

// TestRestoreWarnsTheAssistant restores a machine that needs files of the original host. An assistant sees no log.
func TestRestoreWarnsTheAssistant(t *testing.T) {
	t.Parallel()

	state := archive(t, map[string]string{
		"meta/tpm/tpm2/state": "secret",
		"meta/domain.xml": `<domain type='kvm'><name>web</name><uuid>12345678-1000-4000-8000-0123456789ab</uuid>
<os><type>hvm</type><kernel>/boot/web.kernel</kernel><initrd>/boot/web.initrd</initrd><dtb>/boot/web.dtb</dtb></os>
<devices><disk type='file' device='disk'><source file='/old.raw'/><target dev='vda'/></disk>
<tpm><backend type='emulator'><encryption secret='12345678-3000-4000-8000-0123456789ab'/></backend></tpm>
</devices></domain>`,
	})
	session := connectAssistant(t, "libvirt: {socket: /nonexistent}", `case "$*" in
*"cat config"*) ;;
*dump*/meta) cat `+state+` ;;
*dump*/disks*) cat `+archive(t, nil)+` ;;
*) exec `+storedBackup(t, 2, `"files=2"`)+` "$@" ;;
esac`, true)

	for _, test := range []struct {
		directory string
		failure   string
		define    bool
	}{
		{"manual", "", false},
		// The files stay, and they can be defined by hand.
		{"refused", "/refused, but the machine is not defined: connect to libvirt", true},
	} {
		answer, failed := ask(t, session, restoreCommandName, map[string]any{
			snapshotField:    storedID,
			destinationField: test.directory,
			"format":         recovery.FormatRaw,
			"define":         test.define,
		})
		if failed != test.define {
			t.Fatalf("%s: %s", test.directory, answer)
		}

		for _, warning := range []string{
			test.failure, "web.kernel", "web.initrd", "web.dtb", "secret that encrypts", "virsh define alone will not install",
		} {
			if !strings.Contains(answer, warning) {
				t.Errorf("%s: there is no %q in %s", test.directory, warning, answer)
			}
		}
	}

	metaOnly, failed := ask(t, session, restoreCommandName, map[string]any{
		snapshotField: storedID, destinationField: "meta-only", "meta_only": true,
	})
	if failed || !strings.Contains(metaOnly, "meta-only") {
		t.Errorf("meta-only restore failed: %s", metaOnly)
	}

	dryRun, failed := ask(t, session, restoreCommandName, map[string]any{
		snapshotField: storedID, destinationField: "preview", "dry_run": true,
	})
	if failed || !strings.Contains(dryRun, "peak_size:") || !strings.Contains(dryRun, "fits=yes") {
		t.Errorf("dry-run restore failed: %s", dryRun)
	}
}

func TestRecoveryRootOptions(t *testing.T) {
	t.Parallel()

	file := configure(t, "{}")
	testRuns(t, []runCase{
		{
			name: "relative", arguments: []string{mcpName, configOption, file, "-recovery-root", "."},
			stdout: "", stderr: "absolute", code: exitUsage,
		},
		{
			name: "empty", arguments: []string{mcpName, configOption, file, "-recovery-root="},
			stdout: "", stderr: "empty", code: exitUsage,
		},
	})
}
