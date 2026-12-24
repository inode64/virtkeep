//go:build integration

package integration_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/recovery"
)

const (
	agentDevice = "<channel type='unix'><target type='virtio' name='org.qemu.guest_agent.0'/></channel>"

	// The image has no agent, but it has Python. This one obeys the first freeze as the agent of QEMU does, and rejects
	// the two next ones. Then it does not know either of the orders, and the last freeze takes too long.
	agentScript = `#!/bin/sh
modprobe virtio_console
cat >/agent.py <<'END'
import fcntl, glob, json, os, time

FREEZE, THAW = 0xC0045877, 0xC0045878
names = [path for path in glob.glob("/sys/class/virtio-ports/*/name") if "guest_agent" in open(path).read()]
channel = os.open("/dev/" + names[0].split("/")[-2], os.O_RDWR)
places, frozen, orders, pending = [os.open(path, os.O_RDONLY) for path in ("/data", "/")], [], 0, b""
while True:
    data = os.read(channel, 4096)
    if not data:
        time.sleep(0.1)
    *lines, pending = (pending + data).split(b"\n")
    for line in lines:
        order = json.loads(line.replace(b"\xff", b""))
        name, mark = order["execute"], b""
        answer = {"return": {}}
        if name.startswith("guest-sync"):
            answer = {"return": order["arguments"]["id"]}
            mark = b"\xff" if name == "guest-sync-delimited" else b""
        elif name == "guest-fsfreeze-freeze":
            orders += 1
            if orders in (1, 5):
                for place in places:
                    fcntl.ioctl(place, FREEZE, 0)
                    frozen.append(place)
                if orders == 5:
                    time.sleep(8)
                answer = {"return": len(frozen)}
            else:
                answer = {"error": {"class": "GenericError", "desc": "the guest refuses"}}
        elif orders == 4:
            answer = {"error": {"class": "CommandNotFound", "desc": "unknown order"}}
        elif name == "guest-fsfreeze-thaw":
            answer = {"return": len(frozen)}
            while frozen:
                fcntl.ioctl(frozen.pop(), THAW, 0)
        os.write(channel, mark + json.dumps(answer).encode() + b"\n")
END
(while ! grep -q ' /data ' /proc/mounts; do sleep 0.1; done; exec python3 /agent.py >/dev/ttyS0 2>&1) &
`
)

// TestFrozenGuest freezes the file systems of a Linux system that never stops writing.
func TestFrozenGuest(t *testing.T) {
	t.Parallel()

	image := os.Getenv("VIRTKEEP_GUEST_IMAGE")
	if image == "" {
		t.Skip("VIRTKEEP_GUEST_IMAGE is not set")
	}

	machine := newLabWith(t, guest(image, agentScript+writerScript, agentDevice))

	machine.waitConsole(`guest: stored 5\b`)

	backup, request := machine.backup(), machine.request()
	request.Freeze = job.FreezeRequire

	result, err := backup.Run(t.Context(), request)
	check(t, err)
	machine.requireConsistency(result.SnapshotID, manifest.FilesystemConsistent)
	machine.requireWriting()

	request = machine.request()
	request.Freeze = job.FreezeRequire

	_, err = backup.Run(t.Context(), request)
	if err == nil || !strings.Contains(err.Error(), "the guest refuses") {
		t.Errorf("error = %v, want the one of the guest", err)
	}

	for _, guest := range []string{"refuses", "does not know the order", "answers late"} {
		// It is less than what the last one needs. By default there is no limit.
		machine.command("virsh", "guest-agent-timeout", machine.name, "--timeout", "5")

		request = machine.request()
		request.Freeze = job.FreezeTry

		result, err = backup.Run(t.Context(), request)
		if err != nil {
			t.Fatalf("the guest %s: %v", guest, err)
		}

		if result.Full {
			t.Error("the rejected backup lost the checkpoint")
		}

		machine.requireConsistency(result.SnapshotID, manifest.CrashConsistent)
		machine.requireWriting()
	}
}

// requireConsistency compares what the snapshot says with what the file system says: ext4 has a mark while it has
// changes that are only in its journal.
func (l *lab) requireConsistency(snapshotID string, want manifest.Consistency) {
	l.t.Helper()

	var encoded bytes.Buffer

	check(l.t, l.repository.Dump(l.t.Context(), snapshotID, "/"+manifest.Path, &encoded))

	description, err := manifest.Decode(encoded.Bytes())
	check(l.t, err)

	if description.Consistency != want {
		l.t.Errorf("the snapshot says that it is %q, want %q", description.Consistency, want)
	}

	path := filepath.Join(l.t.TempDir(), "vdb.raw")
	check(l.t, recovery.Disk(l.t.Context(), l.repository, recovery.DiskRequest{
		Snapshot: snapshotID, Disk: "vdb", Destination: path, Format: recovery.FormatRaw,
	}))

	const (
		incompatibleFeatures = 1024 + 0x60
		needsRecovery        = 0x4
	)

	pending := binary.LittleEndian.Uint32(readFile(l.t, path)[incompatibleFeatures:])&needsRecovery != 0
	if pending != (want == manifest.CrashConsistent) {
		l.t.Errorf("the journal has pending changes = %v in a %s snapshot", pending, want)
	}
}

// requireWriting waits until the guest stores something else.
func (l *lab) requireWriting() {
	l.t.Helper()
	l.waitConsole(`guest: stored ` + strconv.Itoa(l.stored()+2) + `\b`)
}
