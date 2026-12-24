//go:build integration

package integration_test

import (
	"bytes"
	"debug/elf"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// buildCommand compiles the program, unless the environment names one that is already compiled: the machine that runs
// the tests may not have Go.
func buildCommand(t *testing.T) string {
	t.Helper()

	if compiled := os.Getenv("VIRTKEEP_BINARY"); compiled != "" {
		return compiled
	}

	binary := filepath.Join(t.TempDir(), "virtkeep")
	//nolint:gosec // The output path is inside the test directory.
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "../../cmd/virtkeep")

	build.Env = append(os.Environ(), "CGO_ENABLED=0")

	output, err := build.CombinedOutput()
	if err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}

	return binary
}

func TestCommandLine(t *testing.T) {
	t.Parallel()

	binary := buildCommand(t)

	image, err := elf.Open(binary)
	check(t, err)

	libraries, err := image.ImportedLibraries()
	check(t, err)
	check(t, image.Close())

	if len(libraries) != 0 {
		t.Errorf("the binary needs shared libraries: %v", libraries)
	}

	machine := newLab(t)
	machine.write("vdb", 5*regionSize, block, 9)

	report := machine.command(binary, "doctor", configFlag, machine.localConfig())
	if strings.Count("\n"+report, "\nok ") != 7 || !strings.Contains(report, "ok   scratch:") ||
		!strings.Contains(report, "1MiB reserved") {
		t.Errorf("doctor reported:\n%s", report)
	}

	output := strings.Fields(machine.command(binary, machine.backupArguments()...))
	if len(output) != 5 || output[2] != kindFull {
		t.Fatalf("backup printed %q", output)
	}

	restored := filepath.Join(t.TempDir(), "vdb.raw")
	machine.command(binary, "restore", "-disk", "vdb", output[1], restored)

	if fileDigest(t, restored) != machine.digests()["vdb"] {
		t.Error("the restored disk differs")
	}

	directory := filepath.Join(t.TempDir(), "disks")
	machine.command(binary, "restore", "-disk", "vda", "-disk", "vdb", output[1], directory)

	for disk, want := range machine.digests() {
		if fileDigest(t, filepath.Join(directory, disk+".raw")) != want {
			t.Errorf("the restored disk %s differs", disk)
		}
	}
}

// TestKilledProcess ends the real process at different moments. Whatever it was doing, the next run must be an
// incremental that contains every change.
func TestKilledProcess(t *testing.T) {
	t.Parallel()

	const (
		rounds = 12
		step   = 250 * time.Millisecond
	)

	for _, signal := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()

			binary := buildCommand(t)
			machine := newLab(t)
			arguments := machine.backupArguments()

			machine.write("vda", 0, 30*regionSize, 1)
			machine.command(binary, arguments...)

			for round := range rounds {
				machine.write("vda", round*2*regionSize, block, byte(20+round))

				process := machine.process(binary, arguments...)
				check(t, process.Start())
				time.Sleep(time.Duration(round+1) * step)

				finished := process.Process.Signal(signal) != nil
				err := process.Wait()
				t.Logf("%v after %v: finished=%v result=%v", signal, time.Duration(round+1)*step, finished, err)
			}

			output := strings.Fields(machine.command(binary, arguments...))
			if len(output) != 5 || output[2] != kindIncremental {
				t.Fatalf("backup printed %q, want an incremental", output)
			}

			machine.verify(t, output[1], machine.digests())

			if got := machine.checkpoints(); len(got) != 1 {
				t.Errorf("checkpoints = %v, want one", got)
			}
		})
	}
}

// TestClosedOutput loses the program that was reading the log, as when a connection ends.
func TestClosedOutput(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)

	reader, writer, err := os.Pipe()
	check(t, err)
	check(t, reader.Close())

	command := buildCommand(t)

	process := machine.process(command, machine.backupArguments()...)
	process.Stderr = writer

	check(t, process.Run())

	var log bytes.Buffer

	// Nobody receives the result either, but the backup has not failed.
	process = machine.process(command, machine.backupArguments()...)
	process.Stdout, process.Stderr = writer, &log

	err = process.Run()
	if err == nil || strings.Contains(log.String(), "not backed up") {
		t.Errorf("error = %v with this log:\n%s", err, &log)
	}

	check(t, writer.Close())
	requireIncremental(machine, backup, 0)
}

func (l *lab) localConfig() string {
	l.t.Helper()

	path := filepath.Join(l.directory, "local.yaml")
	content := "backup: {directory: " + filepath.Join(l.directory, "work") + ", scratch_reserve: 1MiB}\n"
	check(l.t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

func (l *lab) backupArguments() []string {
	return []string{
		"backup", configFlag, l.localConfig(), "-region-size", strconv.Itoa(regionSize), l.name,
	}
}
