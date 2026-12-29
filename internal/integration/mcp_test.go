//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	snapshotKey    = "snapshot"
	machineKey     = "machine"
	destinationKey = "destination"
	disksKey       = "disks"
)

// TestMCPOperations uses the same stdio boundary as a remote assistant, with a private
// hypervisor, a disposable Restic repository and no notification channels.
func TestMCPOperations(t *testing.T) {
	t.Parallel()

	const firstDrive = "vda"

	machine := newLab(t)
	machine.write(firstDrive, 0, block, firstLetter)

	file := machine.listMachines(machine.name + ", retention: {last: 1}")
	secondary := filepath.Join(machine.directory, "secondary")
	machine.command("restic", "init", "-q", "--repo", secondary)
	check(
		t,
		os.WriteFile(file, fmt.Appendf(readFile(t, file), "secondaries: {usb: {repository: %s}}\n", secondary), 0o600),
	)

	root := filepath.Join(t.TempDir(), "recovery")
	check(t, os.Mkdir(root, 0o700))

	client := machine.assistant(file, root)
	machines := map[string]any{"machines": []string{machine.name}}

	client.call(t, "doctor", nil)
	client.call(t, "preview_backup", machines)
	client.call(t, backupCommand, machines)

	first := machine.commandList[struct {
		Snapshot string `json:"snapshot"`
	}](program(), "snapshots", configFlag, file, "-json", machine.name)[0].Snapshot

	client.recover(machine, root, first)
	client.recoverByDate(machine, file, root, machines)

	client.call(t, "replicate", machines)

	if !strings.Contains(client.call(t, "list_snapshots", map[string]string{"secondary": copyName}), machine.name) {
		t.Error("the secondary did not receive the backups")
	}

	if !strings.Contains(client.call(t, "preview_consolidation", machines), first) {
		t.Error("the first backup was not selected")
	}

	machines["confirm"], machines["prune"] = true, false
	client.call(t, "consolidate", machines)

	if strings.Contains(client.call(t, "list_snapshots", nil), first) {
		t.Error("the first backup is still in the repository")
	}
}

type assistant struct{ session *mcp.ClientSession }

func (l *lab) assistant(file, root string) assistant {
	l.t.Helper()

	var (
		transport   mcp.CommandTransport
		programInfo mcp.Implementation
	)

	transport.Command = l.process(program(), "mcp", configFlag, file, "-allow-write", "-recovery-root", root)
	programInfo.Name, programInfo.Version = "test", "1"

	session, err := mcp.NewClient(&programInfo, nil).Connect(l.t.Context(), &transport, nil)
	check(l.t, err)
	l.t.Cleanup(func() { check(l.t, session.Close()) })

	return assistant{session: session}
}

func (client assistant) call(t *testing.T, name string, input any) string {
	t.Helper()

	var params mcp.CallToolParams

	params.Name, params.Arguments = name, input

	answer, err := client.session.CallTool(t.Context(), &params)
	check(t, err)

	text, ok := answer.Content[0].(*mcp.TextContent)
	if !ok || answer.IsError {
		t.Fatalf("%s: %+v", name, text)
	}

	return text.Text
}

func (client assistant) recover(machine *lab, root, first string) {
	t := machine.t
	t.Helper()

	const (
		firstDrive     = "vda"
		mountDirectory = "mounted"
		rawKey         = "raw"
	)

	client.call(t, "verify", map[string]any{snapshotKey: first, "restore": true})
	client.call(
		t,
		"mount",
		map[string]any{machineKey: machine.name, "directory": mountDirectory, rawKey: true, "limit": "2m"},
	)

	if !strings.Contains(client.call(t, "list_mounts", nil), first) {
		t.Error("the session was not listed")
	}

	if fileDigest(t, filepath.Join(root, mountDirectory, "vda.raw")) != machine.digests()[firstDrive] {
		t.Error("the mounted disk differs")
	}

	client.call(t, "unmount", map[string]any{"directory": mountDirectory})
	client.call(
		t,
		"restore",
		map[string]any{snapshotKey: first, destinationKey: "recovered.raw", disksKey: []string{firstDrive}},
	)

	if fileDigest(t, filepath.Join(root, "recovered.raw")) != machine.digests()[firstDrive] {
		t.Error("the restored disk differs")
	}
}

func (client assistant) recoverByDate(machine *lab, file, root string, machines map[string]any) {
	const firstDrive = "vda"

	t := machine.t
	t.Helper()

	original := machine.digests()[firstDrive]
	between := time.Now().Format(time.RFC3339Nano)

	time.Sleep(time.Second)

	machine.write(firstDrive, 0, block, secondLetter)
	client.call(t, backupCommand, machines)

	client.call(t, "restore", map[string]any{
		machineKey: machine.name, "at": between, destinationKey: "earlier.raw", disksKey: []string{firstDrive},
	})

	if fileDigest(t, filepath.Join(root, "earlier.raw")) != original {
		t.Error("restoring by date chose the wrong backup")
	}

	last := filepath.Join(root, "last.raw")
	machine.command(program(), "restore", configFlag, file, "-latest", "-disk", firstDrive, machine.name, last)

	if fileDigest(t, last) != machine.digests()[firstDrive] {
		t.Error("restoring the latest disk chose the wrong backup")
	}
}
