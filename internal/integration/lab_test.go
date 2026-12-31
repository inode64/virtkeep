//go:build integration

// Package integration_test runs complete backups against a private libvirt daemon. It needs KVM, QEMU, libvirt, FUSE
// and restic, but not root: nothing outside the temporary directory of each test is used.
//
// As root it uses the system daemon that tools/test-system.sh starts in a private namespace, where QEMU runs as another
// user. It refuses to use the real one.
package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/restic"
)

const (
	diskSize   = 64 << 20
	regionSize = 1 << 20
	block      = 64 << 10
	readyLimit = 10 * time.Second
	stopLimit  = 5 * time.Second
	pollPeriod = 20 * time.Millisecond

	// What the program prints.
	kindFull        = "full"
	kindIncremental = "incremental"

	// The namespace that tools/test-system.sh prepares contains this file.
	systemMarker = "/etc/libvirt/virtkeep-lab"

	domainTemplate = `<domain type='kvm'><name>%[2]s</name><memory unit='MiB'>%[3]d</memory><vcpu>1</vcpu>
<os%[4]s><type arch='x86_64' machine='q35'>hvm</type>%[6]s</os><features><acpi/></features><devices>%[5]s
<disk type='file' device='disk'><driver name='qemu' type='qcow2' discard='unmap'/>
<source file='%[1]s/vda.qcow2'/><target dev='vda' bus='virtio'/></disk>
<disk type='file' device='disk'><driver name='qemu' type='qcow2' discard='unmap'/>
<source file='%[1]s/vdb.qcow2'/><target dev='vdb' bus='virtio'/></disk>
</devices></domain>`
)

// lab is a virtual machine without an operating system. The test writes to its disks through the virtio devices and
// keeps the expected content in memory.
type lab struct {
	t           *testing.T
	disks       map[string][]byte
	client      *hypervisor.Client
	repository  *restic.Repository
	name        string
	directory   string
	runtime     string
	environment []string
}

// parts selects what the machine has besides two empty disks.
type parts struct {
	// attributes and system go in the os element of the definition.
	attributes string
	system     string
	devices    string
	// image is copied to the first disk.
	image string
	// script runs in the guest, if the image has cloud-init.
	script string
	memory int
}

func newLab(t *testing.T) *lab {
	t.Helper()

	return newLabWith(t, parts{attributes: "", system: "", devices: "", image: "", script: "", memory: 32})
}

func newLabWith(t *testing.T, options parts) *lab {
	t.Helper()

	// The path of a Unix socket is limited to 107 bytes, which t.TempDir can exceed.
	directory, err := os.MkdirTemp("/tmp", "vk") //nolint:usetesting // See above.
	check(t, err)
	t.Cleanup(func() { check(t, os.RemoveAll(directory)) })

	machine := &lab{
		t: t, client: nil, repository: nil, name: filepath.Base(directory), directory: directory,
		runtime: filepath.Join(directory, "libvirt"),
		disks:   map[string][]byte{"vda": make([]byte, diskSize), "vdb": make([]byte, diskSize)},
		environment: append(
			os.Environ(),
			"XDG_RUNTIME_DIR="+directory, "XDG_CONFIG_HOME="+directory+"/config", "XDG_DATA_HOME="+directory+"/data",
			"XDG_CACHE_HOME="+directory+"/cache", "LIBVIRT_DEFAULT_URI=qemu:///session", "LC_ALL=C",
			"RESTIC_REPOSITORY="+directory+"/repository", "RESTIC_PASSWORD=test",
		),
	}

	if isSystem() {
		machine.useSystem()
	}

	for disk := range machine.disks {
		machine.command("qemu-img", "create", "-q", "-f", "qcow2", machine.image(disk), strconv.Itoa(diskSize))
	}

	if options.image != "" {
		machine.command("cp", options.image, machine.image("vda"))
		machine.seed(options.script)
	}

	definition := filepath.Join(directory, "domain.xml")
	content := fmt.Appendf(nil, domainTemplate, directory, machine.name, options.memory, options.attributes,
		strings.ReplaceAll(options.devices, "@directory@", directory), options.system)
	check(t, os.WriteFile(definition, content, 0o600))

	t.Cleanup(machine.stop)
	machine.command("virsh", "define", definition)
	machine.command("virsh", "start", machine.name)
	machine.command("restic", "init", "-q")
	machine.client = machine.dial()

	t.Cleanup(func() { check(t, machine.client.Close()) })

	machine.repository = restic.New("restic", machine.environment)

	return machine
}

func isSystem() bool { return os.Geteuid() == 0 }

func (l *lab) useSystem() {
	l.t.Helper()

	_, err := os.Stat(systemMarker)
	if err != nil {
		l.t.Fatalf("as root, run these tests with tools/test-system.sh: %v", err)
	}

	l.runtime = "/run/libvirt"
	l.environment = append(l.environment, "LIBVIRT_DEFAULT_URI=qemu:///system")
	//nolint:gosec // QEMU runs as another user and has to reach the images.
	check(l.t, os.Chmod(l.directory, 0o711))
}

func (l *lab) dial() *hypervisor.Client {
	l.t.Helper()

	uri, tpmDirectory := "qemu:///session", filepath.Join(l.directory, "config", "libvirt", "qemu", "swtpm")
	if isSystem() {
		uri, tpmDirectory = "qemu:///system", "/var/lib/libvirt/swtpm"
	}

	client, err := hypervisor.Connect(filepath.Join(l.runtime, "virtqemud-sock"), uri, tpmDirectory)
	check(l.t, err)

	return client
}

func (l *lab) image(disk string) string { return filepath.Join(l.directory, disk+".qcow2") }

// setEnvironment changes a variable for the commands and the repository of the lab.
func (l *lab) setEnvironment(name, value string) {
	l.environment = append(l.environment, name+"="+value)
	l.repository = restic.New("restic", l.environment)
}

func (l *lab) backup() *job.Backup {
	return &job.Backup{
		Retire: nil, RepositoryID: "", Hooks: job.Hooks{},
		Hypervisor: l.client, Repository: l.repository, Logger: slog.New(slog.NewTextHandler(l.t.Output(), nil)),
		Directory: filepath.Join(l.directory, "work"), Host: "lab", RegionSize: regionSize,
		ScratchReserve: 0, Staging: job.StagingNever, StagingLimit: 0, Timeout: time.Hour, Slots: job.NewSlots(2, 2),
		FreezeEvery: 0, CompareEvery: 0,
	}
}

func (l *lab) request() job.Request {
	return job.Request{
		Machine: l.name, Disks: hypervisor.DiskSelection{}, Run: uuid.New(), Freeze: job.FreezeNever, Started: nil,
		Entered: nil, PoweredOff: job.PoweredOffFail, Compare: false,
	}
}

func (l *lab) run(backup *job.Backup) job.Result {
	l.t.Helper()

	result, err := backup.Run(l.t.Context(), l.request())
	check(l.t, err)

	return result
}

// process prepares a command that also works while the test is being cleaned up.
func (l *lab) process(name string, arguments ...string) *exec.Cmd {
	//nolint:gosec // The tests choose the commands.
	command := exec.CommandContext(context.WithoutCancel(l.t.Context()), name, arguments...)
	command.Env = l.environment

	return command
}

func (l *lab) command(name string, arguments ...string) string {
	l.t.Helper()

	var diagnostics bytes.Buffer

	process := l.process(name, arguments...)
	process.Stderr = &diagnostics

	output, err := process.Output()
	if err != nil {
		l.t.Fatalf("%s %s: %v\n%s%s", name, strings.Join(arguments, " "), err, output, &diagnostics)
	}

	return string(output)
}

func (l *lab) commandList[Item any](name string, arguments ...string) []Item {
	l.t.Helper()

	var result []Item

	check(l.t, json.Unmarshal([]byte(l.command(name, arguments...)), &result))

	return result
}

// write fills blocks of a disk as the guest would, and updates the expected content.
func (l *lab) write(disk string, offset, length int, pattern byte) {
	l.t.Helper()
	l.device(disk, fmt.Sprintf("write -P %d %d %d", pattern, offset, length))
	copy(l.disks[disk][offset:], bytes.Repeat([]byte{pattern}, length))
}

func (l *lab) discard(disk string, offset, length int) {
	l.t.Helper()
	l.device(disk, fmt.Sprintf("discard %d %d", offset, length))
	clear(l.disks[disk][offset : offset+length])
}

func (l *lab) device(disk, operation string) {
	l.t.Helper()

	index := int(disk[len(disk)-1] - 'a')
	path := fmt.Sprintf("/machine/peripheral/virtio-disk%d/virtio-backend", index)
	output := l.command("virsh", "qemu-monitor-command", l.name, "--hmp",
		fmt.Sprintf("qemu-io -d %s %q", path, operation))

	if strings.TrimSpace(output) != "" {
		l.t.Fatalf("%s on %s: %s", operation, disk, output)
	}
}

// digest stands for the content of a disk. Whole copies of the disks of all the parallel tests exhaust the memory,
// because the race detector multiplies it.
type digest [sha256.Size]byte

func (l *lab) digests() map[string]digest {
	digests := make(map[string]digest, len(l.disks))
	for disk, content := range l.disks {
		digests[disk] = sha256.Sum256(content)
	}

	return digests
}

// verify restores every disk of a snapshot and compares it with the expected content.
func (l *lab) verify(t *testing.T, snapshotID string, expected map[string]digest) {
	t.Helper()

	for disk, want := range expected {
		path := filepath.Join(t.TempDir(), disk+".raw")
		check(t, recovery.Disk(t.Context(), l.repository, recovery.DiskRequest{
			Snapshot: snapshotID, Disk: disk, Destination: path, Format: recovery.FormatRaw,
		}))

		if fileDigest(t, path) != want {
			t.Errorf("snapshot %s: the restored %s differs from the disk", snapshotID, disk)
		}
	}
}

func fileDigest(t *testing.T, path string) digest {
	t.Helper()

	//nolint:gosec // The test chooses the path.
	file, err := os.Open(path)
	check(t, err)

	hash := sha256.New()
	_, err = io.Copy(hash, file)
	check(t, errors.Join(err, file.Close()))

	return digest(hash.Sum(nil))
}

func (l *lab) domain() hypervisor.Domain {
	l.t.Helper()

	domain, err := l.client.Domain(l.t.Context(), l.name, hypervisor.DiskSelection{})
	check(l.t, err)

	return domain
}

func (l *lab) checkpoints() []string {
	l.t.Helper()

	return strings.Fields(l.command("virsh", "checkpoint-list", l.name, "--name"))
}

func (l *lab) killQEMU() {
	l.t.Helper()
	l.signal(l.pidFile(), syscall.SIGKILL)
	l.waitState("shut off")
}

func (l *lab) pidFile() string {
	if isSystem() {
		return filepath.Join(l.runtime, "qemu", l.name+".pid")
	}

	return filepath.Join(l.runtime, "qemu", "run", l.name+".pid")
}

func (l *lab) waitState(state string) {
	l.t.Helper()

	for deadline := time.Now().Add(readyLimit); time.Now().Before(deadline); time.Sleep(pollPeriod) {
		if strings.TrimSpace(l.command("virsh", "domstate", l.name)) == state {
			return
		}
	}

	l.t.Fatalf("the domain did not reach the state %q", state)
}

func (l *lab) signal(pidFile string, signal syscall.Signal) int {
	l.t.Helper()

	_, err := os.Stat(pidFile)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(readFile(l.t, pidFile))))
	check(l.t, err)
	check(l.t, syscall.Kill(pid, signal))

	return pid
}

// stop ends the processes of this test, which libvirt started in the background.
func (l *lab) stop() {
	l.command("sh", "-c", "virsh destroy "+l.name+" || true")

	if isSystem() {
		// The daemon is shared with the other tests and ends with the namespace.
		return
	}

	for _, daemon := range []string{"virtqemud", "virtstoraged", "virtlogd"} {
		pid := l.signal(filepath.Join(l.runtime, daemon+".pid"), syscall.SIGTERM)
		for deadline := time.Now().Add(stopLimit); pid != 0 && time.Now().Before(deadline); time.Sleep(pollPeriod) {
			if syscall.Kill(pid, 0) != nil {
				break
			}
		}
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()

	content, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	check(t, err)

	return content
}

func check(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}
