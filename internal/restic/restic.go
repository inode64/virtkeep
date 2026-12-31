// Package restic runs the restic command.
package restic

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// FilesTag holds the number of files that a complete snapshot contains.
	FilesTag string = "files"
	// Root is the directory that contains the files of every snapshot.
	Root string = "vm"

	exitFailure    = 1
	exitIncomplete = 3
	exitLocked     = 11
	interruptGrace = 30 * time.Second
	maxDiagnostic  = 4 << 10
	decimal        = 10
	// The system limits the arguments of a program, and an identifier has 64 characters.
	forgetBatch = 1000

	repositoryEnv     = "RESTIC_REPOSITORY"
	fromRepositoryEnv = "RESTIC_FROM_REPOSITORY"
)

var (
	// ErrIncomplete reports that restic stored a snapshot without some of its files.
	ErrIncomplete = errors.New("restic could not read every file and stored an incomplete snapshot")

	errNoSummary = errors.New("restic did not report a summary")
	errNotRun    = errors.New("restic did not run")
	errAddress   = errors.New("the address of the repository is not valid: write the special characters of the user " +
		"and the password as in a URL, such as %2F for /")
)

// Unfinished reports whether restic ended for a reason that says nothing about what it was reading: it could not start,
// somebody killed it, the repository was locked or the password was wrong. They have their own codes.
func Unfinished(err error) bool {
	exitErr, found := errors.AsType[*exec.ExitError](err)

	return errors.Is(err, errNotRun) || found && exitErr.ExitCode() != exitFailure
}

// Locked reports whether restic opened the repository, but another program had it for itself.
func Locked(err error) bool {
	exitErr, found := errors.AsType[*exec.ExitError](err)

	return found && exitErr.ExitCode() == exitLocked
}

// Repository runs restic against the repository that the environment selects.
type Repository struct {
	medium      *Medium
	binary      string
	environment []string
	// options go before the arguments of every command.
	options []string
}

// New returns a repository. The environment must contain the restic variables, such as RESTIC_REPOSITORY.
func New(binary string, environment []string) *Repository {
	// It would hide the snapshots of any other computer, and nobody could tell that from an empty repository.
	environment = slices.DeleteFunc(slices.Clone(environment), func(variable string) bool {
		return strings.HasPrefix(variable, "RESTIC_HOST=")
	})

	return &Repository{medium: nil, binary: binary, environment: environment, options: nil}
}

// WaitForLock makes every command wait this time for the others that are using the repository, instead of failing.
func (r *Repository) WaitForLock(limit time.Duration) {
	r.options = append(r.options, "--retry-lock", limit.String())
}

// SkipLock makes the commands that only read work while another program has the repository for itself.
func (r *Repository) SkipLock() {
	r.options = append(r.options, "--no-lock")
}

// Limit sets the largest number of bytes per second that each process of restic sends and receives. Zero means that
// there is no limit.
func (r *Repository) Limit(upload, download uint64) {
	const kibibyte = 1024

	for option, limit := range map[string]uint64{"--limit-upload": upload, "--limit-download": download} {
		if limit != 0 {
			r.options = append(r.options, option, strconv.FormatUint(max(1, limit/kibibyte), decimal))
		}
	}
}

// Local reports whether automatic staging should skip a directory on local storage.
func (r *Repository) Local() bool {
	path, local := LocalPath(r.location())
	if !local {
		return false
	}

	var stat unix.Statfs_t

	// Keep the directory default when the filesystem is unknown. Restic reports inaccessible repositories.
	err := unix.Statfs(path, &stat)

	return err != nil || !networkFilesystem(stat.Type)
}

func networkFilesystem(kind int64) bool {
	// SSHFS shares its magic with local FUSE mounts. Both benefit from releasing QEMU before a slow upload.
	switch kind {
	case unix.NFS_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC,
		unix.FUSE_SUPER_MAGIC:
		return true
	default:
		return false
	}
}

// LocalPath distinguishes a backend prefix from a colon inside a directory name.
func LocalPath(location string) (string, bool) {
	if path, found := strings.CutPrefix(location, "local:"); found {
		return path, true
	}

	prefix, _, found := strings.Cut(location, ":")

	return location, location != "" && (!found || strings.Contains(prefix, "/"))
}

// BackupRequest describes a new snapshot.
type BackupRequest struct {
	// Time is the instant of the content.
	Time time.Time
	// Directory is the one that contains Root. It must not be inside a file system that this process serves: Go
	// suspends a thread until the new process has entered it, and that can stop the threads that would answer.
	Directory string
	Host      string
	// Parent is the snapshot whose unchanged files are reused. Without it every file is read.
	Parent string
	Tags   []string
}

// Summary is the result of a backup.
type Summary struct {
	SnapshotID string `json:"snapshot_id"`
	// Changed and Unmodified count the files that the parent also had.
	Changed    int `json:"files_changed"`
	Unmodified int `json:"files_unmodified"`
	Total      int `json:"total_files_processed"`
	// Stored is what the backup added to the repository, once compressed.
	Stored uint64 `json:"data_added_packed"`
}

// Snapshot is a snapshot of the repository.
type Snapshot struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	Host string    `json:"hostname"`
	// Parent is empty when no snapshot was reused.
	Parent  string   `json:"parent"`
	Tags    []string `json:"tags"`
	Summary Summary  `json:"summary"`
}

// Tag returns the tag that keeps a value under a key.
func Tag(key, value string) string { return key + "=" + value }

// Tag returns the value of a key, or an empty string if it is absent or ambiguous.
func (s Snapshot) Tag(key string) string {
	prefix := Tag(key, "")
	value, seen := "", false

	for _, tag := range s.Tags {
		current, found := strings.CutPrefix(tag, prefix)
		if !found {
			continue
		}

		// Tag order must never decide whether a backup can be deleted or used as a parent.
		if seen && current != value {
			return ""
		}

		value, seen = current, true
	}

	return value
}

// ExpectedFiles returns zero when the snapshot has no usable file count.
func (s Snapshot) ExpectedFiles() int {
	count, err := strconv.Atoi(s.Tag(FilesTag))
	if err != nil {
		return 0
	}

	return max(0, count)
}

// Partial reports whether files are missing for certain. A snapshot that was changed by another program can be neither
// complete nor partial.
func (s Snapshot) Partial() bool {
	return s.Summary.Total > 0 && s.Summary.Total < s.ExpectedFiles()
}

// Complete reports whether the snapshot contains the number of files announced in its tag.
func (s Snapshot) Complete() bool {
	// Even a machine with only empty disks has a manifest and a domain definition.
	const minimumFiles = 2

	return s.Summary.Total >= minimumFiles && s.Summary.Total == s.ExpectedFiles()
}

// File is a regular file of a snapshot.
type File struct {
	ModTime time.Time
	Path    string
	Size    uint64
}

// Version returns the version line of the command.
func (r *Repository) Version(ctx context.Context) (string, error) {
	output, err := r.output(ctx, "version")

	return strings.TrimSpace(string(output)), err
}

// Check opens the repository, which proves that it exists and that the password is right.
func (r *Repository) Check(ctx context.Context) error {
	_, err := r.output(ctx, "cat", "config")

	return err
}

// Backup stores the Root directory. With ErrIncomplete the summary still identifies the unusable snapshot.
func (r *Repository) Backup(ctx context.Context, request BackupRequest) (Summary, error) {
	arguments := []string{
		"backup", "--json", "--no-scan", "--ignore-inode", "--host", request.Host, "--time", formatTime(request.Time),
	}
	if request.Parent == "" {
		// Without --force restic would choose a parent on its own.
		arguments = append(arguments, "--force")
	} else {
		arguments = append(arguments, "--parent", request.Parent)
	}

	for _, tag := range request.Tags {
		arguments = append(arguments, "--tag", tag)
	}

	var stdout bytes.Buffer

	command, stderr := r.command(ctx, append(arguments, Root)...)
	command.Dir = request.Directory
	// The time in the arguments has no zone.
	command.Env = append(command.Env, "TZ=UTC")
	command.Stdout = &stdout

	runErr := run(command, stderr)
	summary, parseErr := parseSummary(stdout.Bytes())

	exitErr, found := errors.AsType[*exec.ExitError](runErr)
	if found && exitErr.ExitCode() == exitIncomplete {
		return summary, errors.Join(ErrIncomplete, parseErr, runErr)
	}

	return summary, errors.Join(runErr, parseErr)
}

// formatTime rounds up to the next second, so that this snapshot is later than the previous one.
func formatTime(instant time.Time) string {
	return instant.Add(time.Second - 1).UTC().Format(time.DateTime)
}

// Snapshots lists the snapshots that carry all the tags.
func (r *Repository) Snapshots(ctx context.Context, tags ...string) ([]Snapshot, error) {
	output, err := r.output(ctx, "snapshots", "--json", "--tag", strings.Join(tags, ","))
	if err != nil {
		return nil, err
	}

	var snapshots []Snapshot

	err = json.Unmarshal(output, &snapshots)
	if err != nil {
		return nil, fmt.Errorf("decode the snapshot list: %w", err)
	}

	return snapshots, nil
}

// Files lists the regular files of a snapshot.
func (r *Repository) Files(ctx context.Context, snapshotID string) ([]File, error) {
	output, err := r.output(ctx, "ls", "--json", inside(snapshotID))
	if err != nil {
		return nil, err
	}

	type entry struct {
		ModTime time.Time `json:"mtime"`
		Type    string    `json:"type"`
		Path    string    `json:"path"`
		Size    uint64    `json:"size"`
	}

	var files []File

	err = eachMessage(output, func(found entry) {
		if found.Type == "file" {
			files = append(files, File{Path: found.Path, Size: found.Size, ModTime: found.ModTime})
		}
	})
	if err != nil {
		return nil, fmt.Errorf("decode the file list: %w", err)
	}

	return files, nil
}

// Forget removes snapshots, in this order, without freeing their space.
func (r *Repository) Forget(ctx context.Context, snapshotIDs ...string) error {
	for batch := range slices.Chunk(snapshotIDs, forgetBatch) {
		_, err := r.output(ctx, append([]string{"forget"}, batch...)...)
		if err != nil {
			return err
		}
	}

	return nil
}

// Mount serves the files of the snapshots with these tags until the context ends. Each snapshot is in a directory with
// its identifier. Meanwhile nobody can delete snapshots from the repository.
func (r *Repository) Mount(ctx context.Context, directory string, tags ...string) error {
	command, stderr := r.command(ctx, "mount", "--path-template", "%I", "--tag", strings.Join(tags, ","), directory)
	// A Ctrl+C in the terminal must not end it while its files are in use.
	separate(command)

	err := run(command, stderr)
	if err != nil && ctx.Err() != nil {
		return nil //nolint:nilerr // It was asked to end.
	}

	return err
}

// Unlock removes the locks of programs that no longer exist. Restic never removes the others.
func (r *Repository) Unlock(ctx context.Context) error {
	_, err := r.output(ctx, "unlock")

	return err
}

// Locks returns the identifiers of the locks of the programs that are using the repository.
func (r *Repository) Locks(ctx context.Context) ([]string, error) {
	output, err := r.output(ctx, "list", "locks", "--no-lock")

	return strings.Fields(string(output)), err
}

// Prune frees the space that no snapshot uses. Meanwhile nobody else can use the repository.
func (r *Repository) Prune(ctx context.Context) error {
	_, err := r.output(ctx, "prune")

	return err
}

// Verify looks for errors in the whole repository. It also reads a part of the data, such as "5%", when the subset is
// not empty. Meanwhile nobody can delete or store backups.
func (r *Repository) Verify(ctx context.Context, subset string) error {
	arguments := []string{"check"}
	if subset != "" {
		arguments = append(arguments, "--read-data-subset", subset)
	}

	_, err := r.output(ctx, arguments...)

	return err
}

// Fetch copies a snapshot from another repository. Restic reaches both with the variables of this one, so the
// credentials of their backends cannot be different.
func (r *Repository) Fetch(ctx context.Context, source *Repository, snapshotID string) error {
	command, stderr := r.command(ctx, "copy", snapshotID)

	err := source.checkAddress()
	if err != nil {
		command.Err = err
	}

	// Inherited source options can conflict with the ones set for this copy.
	command.Env = slices.DeleteFunc(command.Env, func(variable string) bool {
		return strings.HasPrefix(variable, "RESTIC_FROM_")
	})

	for _, variable := range source.environment {
		name, value, _ := strings.Cut(variable, "=")

		// Restic selects the source with these variables, which cannot be mixed with the ones of another source.
		for _, prefix := range []string{"REPOSITORY", "PASSWORD", "KEY_HINT"} {
			if strings.HasPrefix(name, "RESTIC_"+prefix) {
				command.Env = append(command.Env, "RESTIC_FROM_"+strings.TrimPrefix(name, "RESTIC_")+"="+value)
			}
		}
	}

	source.medium.attach(command, fromRepositoryEnv)

	return run(command, stderr)
}

// Changed lists the files whose content is not the same in two snapshots. It does not read their content.
func (r *Repository) Changed(ctx context.Context, older, newer string) ([]string, error) {
	output, err := r.output(ctx, "diff", "--json", inside(older), inside(newer))
	if err != nil {
		return nil, err
	}

	type change struct {
		Path     string `json:"path"`
		Modifier string `json:"modifier"`
	}

	var changed []string

	err = eachMessage(output, func(found change) {
		if strings.Contains(found.Modifier, "M") {
			changed = append(changed, found.Path)
		}
	})
	if err != nil {
		return nil, fmt.Errorf("decode the differences: %w", err)
	}

	return changed, nil
}

// Dump writes a file, or a directory as a tar archive.
func (r *Repository) Dump(ctx context.Context, snapshotID, path string, output io.Writer) error {
	// When restic has waited for a lock, it says so in front of the content. The other commands print JSON, without it.
	command, stderr := r.command(ctx, "dump", "--quiet", "--archive", "tar", inside(snapshotID), path)
	command.Stdout = output

	return run(command, stderr)
}

// location returns the address of the repository, or nothing if it is not known.
func (r *Repository) location() string {
	location := ""

	for _, variable := range r.environment {
		if value, found := strings.CutPrefix(variable, repositoryEnv+"="); found {
			location = value
		}

		if path, found := strings.CutPrefix(variable, repositoryEnv+"_FILE="); found {
			//nolint:gosec // The administrator chooses the file.
			content, err := os.ReadFile(path)
			if err != nil {
				// Restic itself will complain.
				continue
			}

			location = strings.TrimSpace(string(content))
		}
	}

	return location
}

// checkAddress rejects an address that restic would not understand: its message would show the password.
func (r *Repository) checkAddress() error {
	address, found := strings.CutPrefix(r.location(), "rest:")
	if !found {
		return nil
	}

	parsed, err := url.Parse(address)
	// Without a host, restic takes the user and the password for a part of the path. Only a local socket has none.
	if err != nil || parsed.Host == "" && parsed.Scheme != "http+unix" {
		return errAddress
	}

	return nil
}

func (r *Repository) output(ctx context.Context, arguments ...string) ([]byte, error) {
	var stdout bytes.Buffer

	command, stderr := r.command(ctx, arguments...)
	command.Stdout = &stdout
	err := run(command, stderr)

	return stdout.Bytes(), err
}

func (r *Repository) command(ctx context.Context, arguments ...string) (*exec.Cmd, *tail) {
	stderr := &tail{}

	//nolint:gosec // The administrator chooses the binary, and no shell interprets the arguments.
	command := exec.CommandContext(ctx, r.binary, slices.Concat(r.options, arguments)...)
	command.Env = slices.Clone(r.environment)
	command.Stderr = stderr
	command.Cancel = func() error { return interrupt(command) }
	command.WaitDelay = interruptGrace

	err := r.checkAddress()
	if err != nil {
		command.Err = err
	}

	if len(arguments) != 0 && arguments[0] != "version" {
		r.medium.attach(command, repositoryEnv)
	}

	return command, stderr
}

// inside makes the paths of a snapshot relative to Root.
func inside(snapshotID string) string {
	return snapshotID + ":" + Root
}

// tail keeps the end of the diagnostics, where restic explains the failure.
type tail struct {
	data []byte
}

func (t *tail) Write(data []byte) (int, error) {
	t.data = append(t.data, data...)
	if excess := len(t.data) - maxDiagnostic; excess > 0 {
		t.data = t.data[excess:]
	}

	return len(data), nil
}

// run waits for the end of restic, and adds what it said to its failure.
func run(command *exec.Cmd, stderr *tail) error {
	err := command.Run()

	switch diagnostic := bytes.TrimSpace(stderr.data); {
	case err == nil:
	case command.ProcessState == nil:
		err = fmt.Errorf("%w: %w", errNotRun, err)
	case len(diagnostic) == 0:
		err = fmt.Errorf("restic: %w", err)
	default:
		err = fmt.Errorf("restic: %w: %s", err, diagnostic)
	}

	return err
}

func parseSummary(output []byte) (Summary, error) {
	type message struct {
		*Summary

		Type string `json:"message_type"`
	}

	var summary *Summary

	err := eachMessage(output, func(report message) {
		if report.Type == "summary" {
			summary = report.Summary
		}
	})
	if err != nil {
		return Summary{}, fmt.Errorf("decode the backup report: %w", err)
	}

	if summary == nil {
		return Summary{}, errNoSummary
	}

	return *summary, nil
}

// eachMessage decodes the messages that restic prints one after another.
func eachMessage[Message any](output []byte, visit func(Message)) error {
	decoder := jsontext.NewDecoder(bytes.NewReader(output))

	for {
		var message Message

		err := json.UnmarshalDecode(decoder, &message)
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read a message: %w", err)
		}

		visit(message)
	}
}
