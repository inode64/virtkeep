//go:build integration

package integration_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// remote is a REST server that listens on a Unix socket, so that parallel tests never compete for a port.
type remote struct {
	machine *lab
	command *exec.Cmd
	socket  string
}

func newRemote(t *testing.T, machine *lab) *remote {
	t.Helper()

	server := &remote{machine: machine, command: nil, socket: filepath.Join(machine.directory, "rest.sock")}
	server.start()
	t.Cleanup(server.stop)

	return server
}

func (r *remote) address() string { return "rest:http+unix://" + r.socket + ":/" }

func (r *remote) start() {
	r.machine.t.Helper()

	r.command = r.machine.process("rest-server", "--no-auth", "--listen", "unix:"+r.socket,
		"--path", filepath.Join(r.machine.directory, "remote"))
	check(r.machine.t, r.command.Start())

	for deadline := time.Now().Add(readyLimit); time.Now().Before(deadline); time.Sleep(pollPeriod) {
		_, err := os.Stat(r.socket)
		if err == nil {
			return
		}
	}

	r.machine.t.Fatal("the REST server did not start")
}

func (r *remote) stop() {
	if r.command == nil {
		return
	}

	check(r.machine.t, r.command.Process.Kill())

	err := r.command.Wait()
	r.machine.t.Logf("the REST server ended: %v", err)
	r.command = nil

	check(r.machine.t, os.Remove(r.socket))
}

func TestRemoteRepositoryFailsDuringTheUpload(t *testing.T) {
	t.Parallel()

	machine := newLab(t)
	server := newRemote(t, machine)
	machine.setEnvironment("RESTIC_REPOSITORY", server.address())
	machine.command("restic", "init", "-q")

	backup := machine.backup()
	machine.write("vda", 0, 4*regionSize, 1)
	machine.run(backup)
	machine.write("vda", regionSize, block, 2)

	failing := *backup
	failing.Hypervisor = writingHypervisor{Hypervisor: machine.client, write: server.stop}

	// Restic insists for minutes when the server disappears, so the caller has to set the limit.
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()

	_, err := failing.Run(ctx, machine.request())
	if err == nil {
		t.Fatal("the backup succeeded without a server")
	}

	server.start()
	machine.write("vda", 2*regionSize, block, 3)
	requireIncremental(machine, backup, 2)
}

// TestStaging stores the backups in a local repository and copies them to the remote one afterwards.
func TestStaging(t *testing.T) {
	t.Parallel()

	machine, backup := prepared(t)
	server := newRemote(t, machine)
	local := filepath.Join(machine.directory, "repository")
	arguments := []string{"-r", server.address(), "--from-repo", local, "--from-insecure-no-password=false"}

	machine.setEnvironment("RESTIC_FROM_PASSWORD", "test")
	machine.command("restic", append([]string{"init", "-q", "--copy-chunker-params"}, arguments[:4]...)...)

	requireIncremental(machine, backup, 1)
	machine.command("restic", append([]string{"copy", "-q"}, arguments[:4]...)...)

	// The copy must be enough on its own, and must be able to continue the series.
	machine.setEnvironment("RESTIC_REPOSITORY", server.address())
	check(t, os.Rename(local, local+".lost"))

	snapshots, err := machine.repository.Snapshots(t.Context(), "virtkeep")
	check(t, err)

	if len(snapshots) != 2 || !snapshots[0].Complete() || !snapshots[1].Complete() {
		t.Fatalf("copied snapshots = %+v, want two complete ones", snapshots)
	}

	machine.verify(t, snapshots[1].ID, machine.digests())

	continued := machine.backup()
	machine.write("vda", 3*regionSize, block, 7)
	requireIncremental(machine, continued, 1)
}
