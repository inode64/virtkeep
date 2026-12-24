//go:build integration

package integration_test

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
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

// browsable returns a machine with a file system in its first disk, and the offset of the file in the disk.
func browsable(t *testing.T) (*lab, int) {
	t.Helper()

	for _, program := range []string{"mke2fs", "debugfs"} {
		_, err := exec.LookPath(program)
		if err != nil {
			t.Skip(err)
		}
	}

	directory := t.TempDir()
	content, raw := filepath.Join(directory, "content"), filepath.Join(directory, "raw")
	check(t, os.Mkdir(content, 0o700))
	check(t, os.WriteFile(filepath.Join(content, browsedFile), bytes.Repeat([]byte{firstLetter}, block), 0o600))

	run := func(name string, arguments ...string) string {
		output, err := exec.CommandContext(t.Context(), name, arguments...).Output() //nolint:gosec // Fixed programs.
		check(t, err)

		return strings.TrimSpace(string(output))
	}

	// Old versions of mke2fs do not create the file.
	check(t, os.WriteFile(raw, nil, 0o600))
	check(t, os.Truncate(raw, diskSize))
	run("mke2fs", "-q", "-t", "ext4", "-b", strconv.Itoa(fileSystemBlock), "-d", content, raw,
		strconv.Itoa(diskSize/fileSystemBlock))

	position, err := strconv.Atoi(run("debugfs", "-R", "bmap /"+browsedFile+" 0", raw))
	check(t, err)

	image := filepath.Join(directory, "qcow2")
	run("qemu-img", "convert", "-O", "qcow2", raw, image)

	machine := newLabWith(t, parts{attributes: "", system: "", devices: "", image: image, script: "", memory: 32})

	disk, err := os.ReadFile(raw) //nolint:gosec // It is a file of the test.
	check(t, err)

	machine.disks["vda"] = disk

	return machine, position * fileSystemBlock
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

	opened := &session{machine: l, command: nil, directory: l.t.TempDir(), log: nil}
	opened.command = l.process(buildCommand(l.t), append(append([]string{"browse"}, arguments...), opened.directory)...)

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

// TestBrowseGuest finds the file systems of a Linux system that never stopped writing, so their journals are pending.
func TestBrowseGuest(t *testing.T) {
	t.Parallel()

	image := os.Getenv("VIRTKEEP_GUEST_IMAGE")
	if image == "" {
		t.Skip("VIRTKEEP_GUEST_IMAGE is not set")
	}

	_, err := exec.LookPath("guestmount")
	if err != nil {
		t.Skip(err)
	}

	machine := newLabWith(t, guest(image, writerScript, ""))
	machine.waitConsole(`guest: stored 5\b`)
	machine.run(machine.backup())

	opened := machine.browse(machine.name)

	release, err := os.ReadFile(filepath.Join(opened.directory, "etc", "os-release"))
	check(t, err)

	if !strings.Contains(string(release), "Alpine") {
		t.Errorf("os-release is:\n%s", release)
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
