package browse

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionControl(t *testing.T) {
	// All session discovery uses this process's temporary directory.
	parent := t.TempDir()
	t.Setenv("TMPDIR", parent)

	work := filepath.Join(parent, workPrefix+"1")
	requireOK(t, os.Mkdir(work, 0o700))

	var active control

	session := Session{Machine: "vm", Snapshot: "12345678", Directory: parent, Raw: true, Until: time.Now()}

	listener, err := active.listen(work, session)
	requireOK(t, err)

	defer func() { requireOK(t, listener.Close()) }()

	all, err := Sessions(t.Context())
	requireOK(t, err)

	if len(all) != 1 || all[0].Directory != parent || all[0].Snapshot != session.Snapshot {
		t.Fatalf("sessions = %v", all)
	}

	err = Unmount(t.Context(), work)
	if !errors.Is(err, errNotMounted) {
		t.Fatalf("a different directory: %v", err)
	}

	go func() {
		<-active.done
		active.confirm(errNotClosed)
	}()

	err = Unmount(t.Context(), parent)
	if !errors.Is(err, errNotClosed) {
		t.Fatalf("no confirmation: %v", err)
	}
}

func TestSessionSkipsStaleSockets(t *testing.T) {
	parent := t.TempDir()
	t.Setenv("TMPDIR", parent)

	work := filepath.Join(parent, workPrefix+"2")
	requireOK(t, os.Mkdir(work, 0o700))

	name, err := controlName()
	requireOK(t, err)

	address := &net.UnixAddr{Name: filepath.Join(work, name), Net: "unix"}

	listener, err := net.ListenUnix("unix", address)
	requireOK(t, err)
	listener.SetUnlinkOnClose(false)
	requireOK(t, listener.Close())

	list, err := Sessions(t.Context())
	requireOK(t, err)

	if len(list) != 0 {
		t.Fatalf("stale session in %v", list)
	}
}

func requireOK(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}
