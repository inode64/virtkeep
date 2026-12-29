//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/hypervisor"
)

// listMachines writes a configuration with these machines and returns its path.
func (l *lab) listMachines(names ...string) string {
	l.t.Helper()

	path := filepath.Join(l.directory, "virtkeep.yaml")
	check(l.t, os.WriteFile(path, fmt.Appendf(nil,
		"backup: {region_size: 1MiB, scratch_reserve: 1MiB, directory: %s/work}\nmachines: [{name: %s}]\n",
		l.directory, strings.Join(names, "}, {name: ")), 0o600))

	return path
}

// defineOff adds a machine that is not running and returns its name and its image.
func (l *lab) defineOff() (string, string) {
	l.t.Helper()

	name := l.name + "-off"
	image := filepath.Join(l.directory, "off.qcow2")

	l.command("qemu-img", "create", "-q", "-f", "qcow2", image, "3M")
	l.define(name, `<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='`+image+`'/>
<target dev='vda'/></disk>`)

	return name, image
}

func (l *lab) define(name, disks string) {
	l.t.Helper()

	definition := filepath.Join(l.directory, name+".xml")
	check(l.t, os.WriteFile(definition, fmt.Appendf(nil, `<domain type='kvm'><name>%s</name>
<memory unit='MiB'>32</memory><os><type arch='x86_64' machine='q35'>hvm</type></os><devices>%s</devices></domain>`,
		name, disks), 0o600))
	l.command("virsh", "define", definition)
	l.t.Cleanup(func() {
		l.command("sh", "-c", "virsh destroy "+name+" || true")
		l.command("virsh", "undefine", name, "--checkpoints-metadata")
	})
}

type listedMachine struct {
	Name       string            `json:"name"`
	Disks      []hypervisor.Disk `json:"disks"`
	Running    bool              `json:"running"`
	Configured bool              `json:"configured"`
}

func TestMachineList(t *testing.T) {
	t.Parallel()

	binary := program()
	machine := newLab(t)
	off, image := machine.defineOff()
	diskless := machine.name + "-without"
	machine.define(diskless, "")
	path := machine.listMachines(machine.name)

	listed := machine.commandList[listedMachine](binary, "list", configFlag, path, "-json")

	// As root the daemon has the machines of the other tests too.
	listed = slices.DeleteFunc(listed, func(entry listedMachine) bool {
		return !strings.HasPrefix(entry.Name, machine.name)
	})
	if len(listed) != 3 {
		t.Fatalf("listed %+v", listed)
	}

	if got := listed[0]; got.Name != machine.name || !got.Running || !got.Configured || len(got.Disks) != 2 ||
		got.Disks[1].Size != diskSize {
		t.Errorf("listed %+v", got)
	}

	if got := listed[1]; got.Name != off || got.Running || got.Configured || got.Disks[0].Size != 3<<20 ||
		got.Disks[0].Source != image {
		t.Errorf("listed %+v", got)
	}

	machine.requireAssistant(binary, path, "list_machines", nil, `"name":"`+off+`"`)

	table := machine.command(binary, "list", "-config", path)
	if !strings.Contains(table, "MACHINE") || !strings.Contains(table, "64MiB") || !strings.Contains(table, diskless) {
		t.Errorf("the table is:\n%s", table)
	}
}

func TestBackupStatus(t *testing.T) {
	t.Parallel()

	binary := program()
	machine := newLab(t)
	path := machine.listMachines(machine.name)

	machine.requireStatus(binary, path, catalog.StateNever)

	pings := make(chan string, 2)
	checks := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}

		pings <- request.URL.Path + " " + string(body)
	}))
	checks.Start()

	first := machine.loggedBackup(binary, machine.listMachines(machine.name+", healthchecks: '"+checks.URL+"/key'"))

	if start, end := <-pings, <-pings; start != "/key/start " || !strings.HasPrefix(end, "/key ") ||
		!strings.Contains(end, "snapshot="+first[1]) {
		t.Errorf("Healthchecks received %q and %q", start, end)
	}

	path = machine.listMachines(machine.name)
	second := strings.Fields(machine.command(binary, "backup", "-config", path))

	got := machine.requireStatus(binary, path, catalog.StateRecent)[0]
	if got.Snapshot != second[1] || got.Complete != 2 || got.Incomplete != 0 || got.LatestResult != "ok" {
		t.Errorf("status = %+v, want the snapshot %s", got, second[1])
	}

	path = machine.listMachines(machine.name, "other")
	statuses := machine.requireStatus(binary, path, catalog.StateNever, catalog.StateRecent)

	if statuses[0].Machine != "other" {
		t.Errorf("status = %+v", statuses)
	}

	machine.checkHistory(binary, path, first[1], second[1])
}

func (l *lab) checkHistory(binary, path, first, second string) {
	t := l.t
	t.Helper()

	points := l.commandList[catalog.Point](binary, "snapshots", configFlag, path, "-json", l.name)

	if len(points) != 2 || points[0].Snapshot != first || !points[0].Full || points[1].Full ||
		points[0].Machine != l.name || points[1].Snapshot != second || points[1].Result != "ok" {
		t.Errorf("snapshots = %+v", points)
	}

	table := l.command(binary, "snapshots", "-config", path)
	if strings.Count(table, " complete") != 2 || strings.Count(table, " ok") != 2 {
		t.Errorf("the table is:\n%s", table)
	}
}

// loggedBackup checks that every line of the log identifies the run, and returns what the backup printed.
func (l *lab) loggedBackup(binary, path string) []string {
	l.t.Helper()

	var log bytes.Buffer

	process := l.process(binary, "backup", "-config", path)
	process.Stderr = &log

	output, err := process.Output()
	if err != nil {
		l.t.Fatalf("back up: %v\n%s", err, &log)
	}

	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	run := regexp.MustCompile(` run=[0-9a-f-]{36} `).FindString(lines[0])

	for _, line := range lines {
		if len(lines) < 2 || run == "" || !strings.Contains(line, run) {
			l.t.Errorf("the log does not identify the run:\n%s", &log)
		}
	}

	return strings.Fields(string(output))
}

// requireStatus checks the states, and that the command fails when one of them is not good.
func (l *lab) requireStatus(binary, path string, states ...catalog.State) []catalog.Status {
	l.t.Helper()

	output, err := l.process(binary, "status", "-config", path, "-json").Output()
	if slices.Contains(states, catalog.StateNever) != (err != nil) {
		l.t.Errorf("status with %v returned %v", states, err)
	}

	var statuses []catalog.Status

	check(l.t, json.Unmarshal(output, &statuses))

	got := make([]catalog.State, 0, len(statuses))
	for _, status := range statuses {
		got = append(got, status.State)
	}

	if !slices.Equal(got, states) {
		l.t.Fatalf("status = %+v, want %v", statuses, states)
	}

	return statuses
}

// requireAssistant asks for data as an assistant does, through the standard input of the program.
func (l *lab) requireAssistant(binary, path, tool string, arguments any, want string) {
	l.t.Helper()

	var (
		program mcp.Implementation
		server  mcp.CommandTransport
		call    mcp.CallToolParams
	)

	program.Name, program.Version = "test", "1"
	server.Command = l.process(binary, "mcp", "-config", path)
	call.Name, call.Arguments = tool, arguments

	session, err := mcp.NewClient(&program, nil).Connect(l.t.Context(), &server, nil)
	check(l.t, err)

	answer, err := session.CallTool(l.t.Context(), &call)
	check(l.t, err)
	check(l.t, session.Close())

	content, err := json.Marshal(answer.StructuredContent)
	check(l.t, err)

	if answer.IsError || !strings.Contains(string(content), want) {
		l.t.Errorf("the assistant received %s", content)
	}
}

func TestRenamedMachine(t *testing.T) {
	t.Parallel()

	binary := program()
	machine := newLab(t)
	path := machine.listMachines(machine.name)
	first := strings.Fields(machine.command(binary, "backup", configFlag, path))[1]
	second := strings.Fields(machine.command(binary, "backup", configFlag, path))[1]

	// libvirt only renames inactive domains without checkpoints.
	machine.command("virsh", "checkpoint-delete", machine.name, machine.checkpoints()[0])
	machine.command("virsh", "destroy", machine.name, "--graceful")
	renamed := machine.name + "-renamed"
	machine.command("virsh", "domrename", machine.name, renamed)
	machine.name = renamed
	path = machine.listMachines(renamed + ", retention: {last: 1}")

	got := machine.requireStatus(binary, path, catalog.StateRecent)[0]
	if got.Machine != renamed || got.Snapshot != second || got.Complete != 2 {
		t.Errorf("status after renaming = %+v", got)
	}

	if verified := machine.command(binary, "verify", configFlag, path); !strings.Contains(verified, second) {
		t.Errorf("verified:\n%s", verified)
	}

	deleted := machine.command(binary, "consolidate", configFlag, path, "-dry-run")
	if !strings.Contains(deleted, first) || strings.Contains(deleted, second) {
		t.Errorf("would delete:\n%s", deleted)
	}

	secondary := filepath.Join(machine.directory, "secondary")
	machine.command("restic", "init", "-q", "--repo", secondary)
	check(
		t,
		os.WriteFile(path, fmt.Appendf(readFile(t, path), "secondaries: {copy: {repository: %s}}\n", secondary), 0o600),
	)

	copied := machine.command(binary, "replicate", configFlag, path)
	if !strings.Contains(copied, first) || !strings.Contains(copied, second) {
		t.Errorf("copied:\n%s", copied)
	}

	machine.command("virsh", "start", renamed)
	third := strings.Fields(machine.command(binary, "backup", configFlag, path))[1]
	check(t, os.WriteFile(path, append(readFile(t, path), "libvirt: {socket: /nonexistent}\n"...), 0o600))

	offline := machine.requireStatus(binary, path, catalog.StateRecent)[0]
	if offline.UUID != got.UUID || offline.Machine != renamed || offline.Complete != 3 || offline.Snapshot != third {
		t.Errorf("status without libvirt = %+v", offline)
	}
}

func TestUnlistedMachine(t *testing.T) {
	t.Parallel()

	binary := program()
	machine := newLab(t)
	off, _ := machine.defineOff()
	path := machine.listMachines(machine.name)
	machine.command(binary, "backup", "-config", path)

	for _, excluded := range []bool{false, true} {
		if excluded {
			data := readFile(t, path)
			check(t, os.WriteFile(filepath.Join(machine.directory, "virtkeep.yaml"),
				fmt.Appendf(data, "exclude_machines: [%s]\n", off), 0o600))
		}

		for _, command := range []string{"status", "doctor"} {
			output, err := machine.process(binary, command, "-config", path).CombinedOutput()
			check(t, err)

			if strings.Contains(string(output), fmt.Sprintf("%q is missing from machines", off)) == excluded {
				t.Errorf("%s, excluded %t: %s", command, excluded, output)
			}
		}
	}
}

func TestInspectSnapshot(t *testing.T) {
	t.Parallel()

	machine := newConfiguredLab(t)
	machine.configure()

	data := strings.Replace(string(readFile(t, machine.file)), "exclude:", "region_size: 2MiB, exclude:", 1)
	check(t, os.WriteFile(machine.file, []byte(data), 0o600))
	snapshot := machine.backUp(kindFull)

	text := machine.command(machine.binary, "inspect", configFlag, machine.file, snapshot[:catalog.MinIdentifier])
	if !strings.Contains(text, "crash-consistent") || !strings.Contains(text, "vda") {
		t.Errorf("inspect: %s", text)
	}

	var detail struct {
		Snapshot string `json:"snapshot"`
		Disks    []struct {
			RegionsRead *uint64 `json:"regions_read"`
			Name        string  `json:"name"`
			RegionSize  uint64  `json:"region_size"`
		} `json:"disks"`
	}

	output := machine.command(machine.binary, "inspect", configFlag, machine.file, "-json", snapshot)
	check(t, json.Unmarshal([]byte(output), &detail))

	if detail.Snapshot != snapshot || len(detail.Disks) == 0 || detail.Disks[0].Name != "vda" ||
		detail.Disks[0].RegionSize != 2<<20 || detail.Disks[0].RegionsRead == nil {
		t.Errorf("inspect: %s", output)
	}

	machine.requireAssistant(machine.binary, machine.file, "inspect_snapshot",
		map[string]string{"snapshot": snapshot}, `"consistency":"crash-consistent"`)
}
