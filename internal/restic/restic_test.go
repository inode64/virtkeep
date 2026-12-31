package restic_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/restic"
)

const report = `{"message_type":"status","percent_done":0.5}
{"message_type":"summary","files_new":1,"files_changed":2,"files_unmodified":3,"total_files_processed":6,` +
	`"data_added":900,"data_added_packed":400,"snapshot_id":"abc"}
`

// fake returns a repository whose command prints a fixed output and records its arguments.
func fake(t *testing.T, output, script string) (*restic.Repository, func() []string) {
	t.Helper()

	binary, arguments := fakeProgram(t, output, script)

	return restic.New(binary, os.Environ()), arguments
}

func fakeProgram(t *testing.T, output, script string) (string, func() []string) {
	t.Helper()

	directory := t.TempDir()
	binary := filepath.Join(directory, "restic")
	files := map[string]string{
		binary: "#!/bin/sh\nprintf '%s\\n' \"$@\" >\"$0.arguments\"\ncat \"$0.output\"\n" + script,
		filepath.Join(directory, "restic.output"): output,
	}

	// A process that another test started meanwhile would inherit the open file, and the system does not run a program
	// that somebody can still write.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	for path, content := range files {
		err := os.WriteFile(path, []byte(content), 0o700) //nolint:gosec // The test has to run this script.
		if err != nil {
			t.Fatal(err)
		}
	}

	return binary, func() []string {
		content, err := os.ReadFile(binary + ".arguments") //nolint:gosec // The path is inside the test directory.
		if err != nil {
			t.Fatal(err)
		}

		return strings.Fields(string(content))
	}
}

func request(t *testing.T, parent string) restic.BackupRequest {
	t.Helper()

	return restic.BackupRequest{
		Directory: t.TempDir(),
		Host:      "host",
		Parent:    parent,
		Tags:      []string{"files=6"},
		Time:      time.Date(2026, 10, 25, 2, 30, 59, 1, time.FixedZone("", 7200)),
	}
}

func TestLimit(t *testing.T) {
	t.Parallel()

	repository, arguments := fake(t, "", "")
	repository.Limit(3<<20, 100)

	err := repository.Forget(t.Context(), "id")
	if err != nil {
		t.Fatal(err)
	}

	// Restic measures in KiB.
	got := strings.Join(arguments(), " ")
	if !strings.Contains(got, "--limit-upload 3072") || !strings.Contains(got, "--limit-download 1 ") ||
		!strings.HasSuffix(got, "forget id") {
		t.Errorf("arguments: %s", got)
	}
}

func TestBackupArguments(t *testing.T) {
	t.Parallel()

	repository, arguments := fake(t, report, "")

	summary, err := repository.Backup(t.Context(), request(t, "parent"))
	if err != nil {
		t.Fatal(err)
	}

	want := restic.Summary{SnapshotID: "abc", Changed: 2, Unmodified: 3, Total: 6, Stored: 400}
	if summary != want {
		t.Errorf("summary = %+v, want %+v", summary, want)
	}

	got := strings.Join(arguments(), " ")
	if !strings.Contains(got, "--parent parent") || strings.Contains(got, "--force") {
		t.Errorf("incremental arguments: %s", got)
	}

	_, err = repository.Backup(t.Context(), request(t, ""))
	if err != nil {
		t.Fatal(err)
	}

	if got := arguments(); !slices.Contains(got, "--force") || slices.Contains(got, "--parent") ||
		!strings.Contains(strings.Join(got, " "), "--time 2026-10-25 00:31:00") {
		t.Errorf("full arguments: %s", got)
	}
}

func TestIncompleteBackupIsAnError(t *testing.T) {
	t.Parallel()

	repository, _ := fake(t, report, "echo 'cannot read' >&2\nexit 3\n")

	summary, err := repository.Backup(t.Context(), request(t, ""))
	if !errors.Is(err, restic.ErrIncomplete) || !strings.Contains(err.Error(), "cannot read") {
		t.Errorf("error = %v, want ErrIncomplete with the diagnostics", err)
	}

	if summary.SnapshotID != "abc" {
		t.Errorf("the unusable snapshot is not identified: %+v", summary)
	}
}

func TestBackupWithoutSummaryIsAnError(t *testing.T) {
	t.Parallel()

	for _, output := range []string{"", `{"message_type":"status"}`, "not json"} {
		repository, _ := fake(t, output, "")

		_, err := repository.Backup(t.Context(), request(t, ""))
		if err == nil {
			t.Errorf("output %q was accepted", output)
		}
	}
}

// TestHostIsNotLimited sets the variable that makes restic show only the snapshots of one computer.
func TestHostIsNotLimited(t *testing.T) {
	t.Parallel()

	binary, _ := fakeProgram(t, "[]", `printf '%s' "$RESTIC_HOST" >&2; [ -z "$RESTIC_HOST" ]`)
	repository := restic.New(binary, append(os.Environ(), "RESTIC_HOST=other"))

	_, err := repository.Snapshots(t.Context(), "virtkeep")
	if err != nil {
		t.Errorf("restic only sees some of the snapshots: %v", err)
	}
}

func TestSnapshots(t *testing.T) {
	t.Parallel()

	repository, arguments := fake(t, `[
		{"id":"a","tags":["virtkeep","run=1","files=6"],"summary":{"total_files_processed":6}},
		{"id":"b","tags":["virtkeep","run=2","files=6"],"summary":{"total_files_processed":5}},
		{"id":"c","tags":["virtkeep","run=3"],"summary":{"total_files_processed":0}},
		{"id":"d","tags":["virtkeep","run=4","files=6"]}
	]`, "")

	snapshots, err := repository.Snapshots(t.Context(), "virtkeep", "vm=1")
	if err != nil || len(snapshots) != 4 {
		t.Fatalf("Snapshots() = %v, %v, want 4", snapshots, err)
	}

	if !slices.Contains(arguments(), "virtkeep,vm=1") {
		t.Errorf("arguments = %v, want both tags required", arguments())
	}

	for index, complete := range []bool{true, false, false, false} {
		if got := snapshots[index].Complete(); got != complete {
			t.Errorf("snapshot %s: Complete() = %v, want %v", snapshots[index].ID, got, complete)
		}
	}

	if got := snapshots[1].Tag("run"); got != "2" {
		t.Errorf("Tag(run) = %q, want 2", got)
	}
}

func TestConflictingFileCounts(t *testing.T) {
	t.Parallel()

	const correct = "files=3"

	var snapshot restic.Snapshot

	snapshot.Summary.Total = 3

	for _, other := range []string{"4", "", "invalid"} {
		for _, tags := range [][]string{{correct, "files=" + other}, {"files=" + other, correct}} {
			snapshot.Tags = tags
			if snapshot.ExpectedFiles() != 0 || snapshot.Complete() || snapshot.Partial() {
				t.Errorf("conflicting counts %q were trusted or marked for deletion", tags)
			}
		}
	}

	snapshot.Tags = []string{correct, "other=4", correct}
	if !snapshot.Complete() {
		t.Error("identical counts were treated as a conflict")
	}
}

func TestUnusableFileCount(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"", "-1", "unknown", "18446744073709551616"} {
		var snapshot restic.Snapshot

		snapshot.Tags = []string{restic.Tag(restic.FilesTag, value)}
		snapshot.Summary.Total = 2

		if snapshot.ExpectedFiles() != 0 || snapshot.Complete() || snapshot.Partial() {
			t.Errorf("files=%q was trusted or marked for deletion", value)
		}
	}
}

func TestSnapshotNeedsMetadata(t *testing.T) {
	t.Parallel()

	for _, count := range []int{0, 1} {
		var snapshot restic.Snapshot

		snapshot.Tags = []string{"files=" + strconv.Itoa(count)}
		snapshot.Summary.Total = count

		if snapshot.Complete() || snapshot.Partial() {
			t.Errorf("files=%d was trusted or marked for deletion", count)
		}
	}
}

func TestFilesSkipsOtherEntries(t *testing.T) {
	t.Parallel()

	repository, _ := fake(t, `{"struct_type":"snapshot","id":"a"}
{"struct_type":"node","type":"dir","path":"/disks"}
{"struct_type":"node","type":"file","path":"/disks/x","size":7,"mtime":"2026-01-02T03:04:05.000000006Z"}
`, "")

	files, err := repository.Files(t.Context(), "a")
	if err != nil || len(files) != 1 {
		t.Fatalf("Files() = %v, %v, want one file", files, err)
	}

	if got := files[0]; got.Path != "/disks/x" || got.Size != 7 || got.ModTime.Nanosecond() != 6 {
		t.Errorf("Files() = %+v", got)
	}
}

func TestChanged(t *testing.T) {
	t.Parallel()

	repository, arguments := fake(t, `{"message_type":"change","path":"/disks/a","modifier":"M"}
{"message_type":"change","path":"/disks/b","modifier":"U"}
{"message_type":"change","path":"/disks/c","modifier":"+"}
{"message_type":"statistics","source_snapshot":"old","changed_files":1}`, "")

	changed, err := repository.Changed(t.Context(), "old", "new")
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(changed, []string{"/disks/a"}) {
		t.Errorf("changed = %q", changed)
	}

	if got := arguments(); !slices.Equal(got, []string{"diff", "--json", "old:vm", "new:vm"}) {
		t.Errorf("arguments = %q", got)
	}
}

func TestFetch(t *testing.T) {
	t.Parallel()

	path, arguments := fakeProgram(t, "", "env | sort >\"$0.environment\"")

	source := restic.New(path, []string{
		"RESTIC_REPOSITORY=/main", "RESTIC_PASSWORD_FILE=/p", "RESTIC_KEY_HINT=k", "RESTIC_CACHE_DIR=/c",
	})
	target := restic.New(path, []string{
		"PATH=" + os.Getenv("PATH"), "RESTIC_REPOSITORY=/usb", "RESTIC_PASSWORD=x",
		"RESTIC_FROM_PASSWORD=old", "RESTIC_FROM_PASSWORD_COMMAND=old", "RESTIC_FROM_REPOSITORY_FILE=/old",
	})

	err := target.Fetch(t.Context(), source, "id")
	if err != nil {
		t.Fatal(err)
	}

	environment, err := os.ReadFile(path + ".environment") //nolint:gosec // The path is inside the test directory.
	if err != nil {
		t.Fatal(err)
	}

	var variables []string

	for line := range strings.Lines(string(environment)) {
		if strings.HasPrefix(line, "RESTIC_") {
			variables = append(variables, strings.TrimSpace(line))
		}
	}

	want := []string{
		"RESTIC_FROM_KEY_HINT=k", "RESTIC_FROM_PASSWORD_FILE=/p", "RESTIC_FROM_REPOSITORY=/main",
		"RESTIC_PASSWORD=x", "RESTIC_REPOSITORY=/usb",
	}
	if got := arguments(); !slices.Equal(got, []string{"copy", "id"}) || !slices.Equal(variables, want) {
		t.Errorf("it ran %q with %q, want %q", got, variables, want)
	}
}

// TestDumpAfterWaiting gives what a program receives when restic had to wait for the repository.
func TestDumpAfterWaiting(t *testing.T) {
	t.Parallel()

	repository, _ := fake(t, "", `case "$*" in *--quiet*) ;; *) echo 'repo already locked, waiting' ;; esac; echo data`)
	repository.WaitForLock(time.Minute)

	var output strings.Builder

	err := repository.Dump(t.Context(), "id", "/file", &output)
	if err != nil || output.String() != "data\n" {
		t.Errorf("it wrote %q, %v", &output, err)
	}
}

// TestForgetMany deletes more snapshots than the system accepts in the arguments of one program.
func TestForgetMany(t *testing.T) {
	t.Parallel()

	binary, _ := fakeProgram(t, "", "printf '%s\\n' \"$@\" >>\"$0.all\"\n")
	identifiers := make([]string, 40_000)

	for index := range identifiers {
		identifiers[index] = fmt.Sprintf("%064x", index)
	}

	err := restic.New(binary, os.Environ()).Forget(t.Context(), identifiers...)
	if err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(binary + ".all") //nolint:gosec // The path is inside the test directory.
	if err != nil {
		t.Fatal(err)
	}

	deleted := slices.DeleteFunc(strings.Fields(string(content)), func(word string) bool { return word == "forget" })
	if !slices.Equal(deleted, identifiers) {
		t.Errorf("deleted %d snapshots, want %d in the same order", len(deleted), len(identifiers))
	}
}

func TestForgetNothingRunsNothing(t *testing.T) {
	t.Parallel()

	err := restic.New("/nonexistent", nil).Forget(t.Context())
	if err != nil {
		t.Errorf("Forget() without snapshots = %v", err)
	}
}

func TestLocal(t *testing.T) {
	t.Parallel()

	cases := map[string]bool{
		"/srv/restic": true, "restic": true, "local:/srv/restic": true, "/srv/a:b": true, "copies/2026:01": true,
		"rest:https://backup.example/": false, "sftp:backup:/srv": false, "s3:s3.example/bucket": false, "": false,
	}

	for location, want := range cases {
		environment := []string{"RESTIC_REPOSITORY=rest:http://old/", "RESTIC_REPOSITORY=" + location}
		if got := restic.New("restic", environment).Local(); got != want {
			t.Errorf("Local(%q) = %t, want %t", location, got, want)
		}
	}

	if restic.New("restic", []string{"RESTIC_REPOSITORY_FILE=/file"}).Local() {
		t.Error("a repository that is not known was taken for a local one")
	}
}

// TestAddressIsNotShown uses addresses that restic would repeat, with the password, because it cannot read them.
// TestAddressWithoutHost has the mistakes that restic accepts and then shows with the password.
func TestAddressWithoutHost(t *testing.T) {
	t.Parallel()

	program, _ := fakeProgram(t, "[]", "")

	for address, valid := range map[string]bool{
		"rest:user:secret@backup.example.org/":         false,
		"rest:https//user:secret@backup.example.org/":  false,
		"rest:http:/user:secret@backup.example.org/":   false,
		"rest:https://user:secret@backup.example.org/": true,
		"rest:http+unix:///run/rest.sock:/web/":        true,
		"/srv/backup":                                  true,
	} {
		_, err := restic.New(program, []string{"RESTIC_REPOSITORY=" + address}).Snapshots(t.Context())
		if (err == nil) != valid || err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v, valid = %t", address, err, valid)
		}
	}
}

func TestAddressIsNotShown(t *testing.T) {
	t.Parallel()

	const password = "must-not/be-shown"

	address := "rest:http://user:" + password + "@backup.example.org/"
	file := filepath.Join(t.TempDir(), "address")

	err := os.WriteFile(file, []byte(address+"\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	for _, variable := range []string{"RESTIC_REPOSITORY=" + address, "RESTIC_REPOSITORY_FILE=" + file} {
		// The program does what restic does.
		program, _ := fakeProgram(t, "", "echo '"+address+" is wrong' >&2; exit 1")
		repository := restic.New(program, []string{variable})

		_, err = repository.Snapshots(t.Context())
		if err == nil || strings.Contains(err.Error(), "be-shown") {
			t.Errorf("%s: %v", variable, err)
		}

		err = restic.New("/nonexistent", nil).Fetch(t.Context(), repository, "s1")
		if err == nil || !strings.Contains(err.Error(), "address") {
			t.Errorf("as a source: %v", err)
		}
	}
}
