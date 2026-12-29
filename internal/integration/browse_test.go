//go:build integration

package integration_test

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/mount"
	"github.com/inode64/virtkeep/internal/regionfs"
)

const (
	browsedFile     = "etc-app.conf"
	fileSystemBlock = 4096
	// The two versions of the file have a single letter, repeated.
	firstLetter, secondLetter = 'A', 'B'
	// This stands in for guestmount, which needs its own virtual machine and is not always installed. It works on a copy
	// because fuse2fs wants to write, and guestmount also has a temporary layer for that.
	fakeGuestmount = `#!/bin/sh
for argument; do
	case "$previous $argument" in
	"-a "*) image=${image:-$argument} ;;
	"-m $mounted") echo "$argument is already mounted" >&2; exit 1 ;;
	"-m "*) mounted=$argument ;;
	"-o "*,*) echo "unknown option $argument" >&2; exit 1 ;;
	esac
	previous=$argument
done
copy=$(mktemp "$0.XXXXXX")
cat "$image" >"$copy"
exec fuse2fs -f -o ro "$copy" "$previous"
`
)

// requirePrograms skips the test if any of them is missing.
func requirePrograms(t *testing.T, programs ...string) {
	t.Helper()

	for _, program := range programs {
		_, err := exec.LookPath(program)
		if err != nil {
			t.Skip(err)
		}
	}
}

func toolOutput(t *testing.T, name string, arguments ...string) string {
	t.Helper()

	output, err := exec.CommandContext(t.Context(), name, arguments...).Output() //nolint:gosec // Fixed programs.
	check(t, err)

	return strings.TrimSpace(string(output))
}

// emptyDisk returns the path of a raw image.
func emptyDisk(t *testing.T) string {
	t.Helper()

	raw := filepath.Join(t.TempDir(), "raw")
	check(t, os.WriteFile(raw, nil, 0o600))
	check(t, os.Truncate(raw, diskSize))

	return raw
}

// newLabFrom returns a machine whose first disk is a copy of a raw image.
func newLabFrom(t *testing.T, raw string) *lab {
	t.Helper()

	image := filepath.Join(t.TempDir(), "qcow2")
	toolOutput(t, "qemu-img", "convert", "-O", "qcow2", raw, image)

	machine := newLabWith(t, parts{attributes: "", system: "", devices: "", image: image, script: "", memory: 32})

	disk, err := os.ReadFile(raw) //nolint:gosec // It is a file of the test.
	check(t, err)

	machine.disks["vda"] = disk

	return machine
}

// browsable returns a machine with a file system in its first disk, and the offset of the file in the disk.
func browsable(t *testing.T) (*lab, int) {
	t.Helper()
	requirePrograms(t, "mke2fs", "debugfs")

	content, raw := t.TempDir(), emptyDisk(t)
	check(t, os.WriteFile(filepath.Join(content, browsedFile), bytes.Repeat([]byte{firstLetter}, block), 0o600))

	// Old versions of mke2fs do not create the image.
	toolOutput(t, "mke2fs", "-q", "-t", "ext4", "-b", strconv.Itoa(fileSystemBlock), "-d", content, raw,
		strconv.Itoa(diskSize/fileSystemBlock))

	position, err := strconv.Atoi(toolOutput(t, "debugfs", "-R", "bmap /"+browsedFile+" 0", raw))
	check(t, err)

	return newLabFrom(t, raw), position * fileSystemBlock
}

// session is a running browse command.
type session struct {
	machine   *lab
	command   *exec.Cmd
	directory string
	log       []string
}

// browse waits until the files can be used.
func (l *lab) browse(arguments ...string) *session {
	l.t.Helper()

	return l.browseOn(l.t.TempDir(), arguments...)
}

func (l *lab) browseOn(directory string, arguments ...string) *session {
	l.t.Helper()

	opened := &session{machine: l, command: nil, directory: directory, log: nil}
	opened.command = l.process(program(), append(append([]string{"browse"}, arguments...), opened.directory)...)

	output, err := opened.command.StderrPipe()
	check(l.t, err)
	check(l.t, opened.command.Start())

	for lines := bufio.NewScanner(output); lines.Scan(); {
		opened.log = append(opened.log, lines.Text())

		if strings.Contains(lines.Text(), "the files are ready") {
			return opened
		}
	}

	l.t.Fatalf("browse %s: %v\n%s", arguments, opened.command.Wait(), strings.Join(opened.log, "\n"))

	return nil
}

// end finishes the session as Ctrl+C or the end of the terminal do, and checks that nothing is left behind.
func (s *session) end(signal syscall.Signal) {
	s.machine.t.Helper()

	started := time.Now()

	check(s.machine.t, s.command.Process.Signal(signal))
	check(s.machine.t, s.command.Wait())

	left, err := os.ReadDir(s.directory)
	check(s.machine.t, err)

	if len(left) != 0 || time.Since(started) > 20*time.Second {
		s.machine.t.Errorf("after %v these files are left: %v", time.Since(started), left)
	}
}

func (s *session) requireLetter(letter byte) {
	s.machine.t.Helper()

	content, err := os.ReadFile(filepath.Join(s.directory, browsedFile))
	check(s.machine.t, err)

	if !bytes.Equal(content, bytes.Repeat([]byte{letter}, block)) {
		s.machine.t.Errorf("the file has %d bytes and starts with %.4q, want %c", len(content), content, letter)
	}
}

// TestBrowse opens two backups at the same time, first their disks and then their files.
func TestBrowse(t *testing.T) {
	t.Parallel()

	machine, position := browsable(t)
	backup := machine.backup()

	first, before := machine.run(backup).SnapshotID, machine.digests()

	time.Sleep(time.Second)

	between := time.Now().Format(time.DateTime)

	machine.write("vda", position, block, secondLetter)
	machine.run(backup)

	older, newer := machine.browse("-raw", first[:8]), machine.browse("-raw", machine.name)

	for disk, digest := range before {
		if fileDigest(t, filepath.Join(older.directory, disk+".raw")) != digest {
			t.Errorf("the first backup of %s differs", disk)
		}

		if fileDigest(t, filepath.Join(newer.directory, disk+".raw")) != machine.digests()[disk] {
			t.Errorf("the last backup of %s differs", disk)
		}
	}

	if os.WriteFile(filepath.Join(newer.directory, "vda.raw"), nil, 0o600) == nil {
		t.Error("a backup can be changed")
	}

	// Nobody can delete what is being used.
	if machine.process("restic", "forget", first).Run() == nil {
		t.Error("a snapshot was deleted while somebody was browsing it")
	}

	older.end(syscall.SIGINT)
	newer.end(syscall.SIGHUP)

	machine.provideGuestmount()

	older, newer = machine.browse("-mount", "/dev/sda", "-at", between, machine.name),
		machine.browse("-mount", "/dev/sda", machine.name)
	older.requireLetter(firstLetter)
	newer.requireLetter(secondLetter)

	// Somebody inside must not prevent it from ending.
	inside, err := os.Open(newer.directory)
	check(t, err)

	defer func() { check(t, inside.Close()) }()

	older.end(syscall.SIGINT)
	newer.end(syscall.SIGHUP)

	machine.command("restic", "forget", first)
}

// TestBrowseOnLink uses a link to a directory of another file system, which looks like something mounted.
func TestBrowseOnLink(t *testing.T) {
	t.Parallel()

	target, err := os.MkdirTemp("/dev/shm", "vk") //nolint:usetesting // It has to be another file system.
	check(t, err)
	t.Cleanup(func() { check(t, os.Remove(target)) })

	link := filepath.Join(t.TempDir(), "link")
	check(t, os.Symlink(target, link))

	machine := newLab(t)
	machine.write("vda", 0, block, 1)
	machine.run(machine.backup())

	opened := machine.browseOn(link, "-raw", machine.name)
	if fileDigest(t, filepath.Join(link, "vda.raw")) != machine.digests()["vda"] {
		t.Error("the disk differs")
	}

	opened.end(syscall.SIGINT)
}

// TestBrowseGuest finds the file systems of a Linux system that never stopped writing, so their journals are pending.
func TestBrowseGuest(t *testing.T) {
	t.Parallel()

	machine := startGuest(t, writerScript, "", "guestmount")
	machine.run(machine.backup())

	opened := machine.browse(machine.name)

	release, err := os.ReadFile(filepath.Join(opened.directory, "etc", "os-release"))
	check(t, err)

	if !strings.Contains(string(release), "Alpine") {
		t.Errorf("os-release is:\n%s", release)
	}

	opened.end(syscall.SIGINT)
}

// TestBrowseNTFS reads a file system of Windows. The machine does not have Windows, only a disk like the ones that it
// uses.
func TestBrowseNTFS(t *testing.T) {
	t.Parallel()
	requirePrograms(t, "mkntfs", "ntfscp", "guestmount")

	const accented = "Año nuevo.txt"

	content, raw := filepath.Join(t.TempDir(), "content"), emptyDisk(t)
	check(t, os.WriteFile(content, bytes.Repeat([]byte{firstLetter}, block), 0o600))

	toolOutput(t, "mkntfs", "--quick", "--quiet", "--force", raw)
	toolOutput(t, "ntfscp", "--quiet", raw, content, browsedFile)
	toolOutput(t, "env", "LC_ALL=C.UTF-8", "ntfscp", "--quiet", raw, content, accented)

	machine := newLabFrom(t, raw)
	machine.run(machine.backup())

	opened := machine.browse("-mount", "/dev/sda", machine.name)
	opened.requireLetter(firstLetter)

	information, err := os.Stat(filepath.Join(opened.directory, accented))
	if err != nil || information.Size() != block {
		t.Errorf("the file with an accent is %v, %v", information, err)
	}

	opened.end(syscall.SIGINT)
}

func (l *lab) provideGuestmount() {
	l.t.Helper()

	_, err := exec.LookPath("guestmount")
	if err == nil {
		return
	}

	_, err = exec.LookPath("fuse2fs")
	if err != nil {
		l.t.Skip("neither guestmount nor fuse2fs is installed")
	}

	l.t.Log("guestmount is not installed; fuse2fs takes its place")

	directory := l.t.TempDir()

	// A process that another test started meanwhile would inherit the open file, and the system does not run a program
	// that somebody can still write.
	syscall.ForkLock.RLock()

	//nolint:gosec // It has to be executable.
	err = os.WriteFile(filepath.Join(directory, "guestmount"), []byte(fakeGuestmount), 0o700)

	syscall.ForkLock.RUnlock()
	check(l.t, err)

	l.setEnvironment("PATH", directory+":"+os.Getenv("PATH"))
}

func TestCancelImageServer(t *testing.T) {
	t.Parallel()

	target, source := t.TempDir(), t.TempDir()
	t.Cleanup(func() { check(t, mount.ClearStale(context.WithoutCancel(t.Context()), target)) })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	finished := make(chan error, 1)
	go func() {
		finished <- regionfs.ServeImages(ctx, target, source, nil, func(err error) { t.Error(err) })
	}()

	deadline := time.After(readyLimit)

	for {
		mounted, err := mount.IsPoint(target)
		check(t, err)

		if mounted {
			break
		}

		select {
		case err = <-finished:
			t.Fatalf("image server ended before mounting: %v", err)
		case <-deadline:
			t.Fatal("images did not mount")
		case <-time.After(pollPeriod):
		}
	}

	cancel()

	select {
	case err := <-finished:
		check(t, err)
	case <-time.After(stopLimit):
		t.Fatal("image server did not stop")
	}

	mounted, err := mount.IsPoint(target)
	check(t, err)

	if mounted {
		t.Error("images remain mounted after cancellation")
	}
}

func TestMountCommands(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	machine.write("vda", 0, block, firstLetter)

	point := machine.run(machine.backup())
	directory := filepath.Join(t.TempDir(), "backup copy")
	check(t, os.Mkdir(directory, 0o700))

	binary := program()
	machine.command(binary, "mount", "-limit", "2m", "-raw", machine.name, directory)

	t.Cleanup(func() {
		if t.Failed() {
			err := machine.process(binary, "unmount", directory).Run()
			if err != nil {
				t.Log(err)
			}
		}
	})

	type mountInfo struct {
		Directory string `json:"directory"`
		Machine   string `json:"machine"`
		Snapshot  string `json:"snapshot"`
		Raw       bool   `json:"raw"`
	}

	list := machine.commandList[mountInfo](binary, "mounts", "-json")

	var found bool

	for _, entry := range list {
		if entry.Directory == directory {
			found = entry.Machine == machine.name && entry.Snapshot == point.SnapshotID && entry.Raw
		}
	}

	if !found {
		t.Fatalf("the new mount is missing from %v", list)
	}

	if machine.process(binary, "unmount", filepath.Dir(directory)).Run() == nil {
		t.Fatal("unmount accepted the parent of the mount")
	}

	if fileDigest(t, filepath.Join(directory, "vda.raw")) != machine.digests()["vda"] {
		t.Error("the mounted disk differs")
	}

	machine.command(binary, "unmount", directory)

	if machine.process(binary, "unmount", directory).Run() == nil {
		t.Error("unmount succeeded twice")
	}

	machine.command("restic", "forget", point.SnapshotID)
}
