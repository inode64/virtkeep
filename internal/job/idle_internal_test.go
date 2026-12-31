package job

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/restic"
)

// poweredOffHypervisor has machines that are off, and fails when their backup has lasted an hour.
type poweredOffHypervisor struct {
	Hypervisor

	// running are the machines that are on, and looks how many times a backup has looked for each one.
	running map[string]bool
	looks   map[string]int
	// stopsLater is a machine that its user turns off after the first look.
	stopsLater string
	begun      []string
	// most is the largest number of machines that were on at the same time.
	most  int
	mutex sync.Mutex
}

// poweredOff returns the machines, of which only these are on.
func poweredOff(running ...string) *poweredOffHypervisor {
	machines := &poweredOffHypervisor{
		Hypervisor: nil, mutex: sync.Mutex{}, running: make(map[string]bool), looks: make(map[string]int),
		stopsLater: "", begun: nil, most: 0,
	}

	for _, name := range running {
		machines.running[name] = true
	}

	return machines
}

func (*poweredOffHypervisor) UUID(_ context.Context, name string) (string, error) {
	return namedDomain(name).UUID.String(), nil
}

func (*poweredOffHypervisor) Reconnect(context.Context) error { return nil }

func (h *poweredOffHypervisor) Domain(
	_ context.Context,
	name string,
	_ hypervisor.DiskSelection,
) (hypervisor.Domain, error) {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	h.looks[name]++
	if name == h.stopsLater && h.looks[name] > 1 {
		delete(h.running, name)
	}

	if !h.running[name] {
		return hypervisor.Domain{}, hypervisor.ErrInactive
	}

	return namedDomain(name), nil
}

func (h *poweredOffHypervisor) StartIdle(
	_ context.Context,
	name, _ string,
	_ hypervisor.DiskSelection,
) (hypervisor.Domain, error) {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	h.running[name] = true
	h.most = max(h.most, len(h.running))

	if name == h.stopsLater {
		h.stopsLater = ""
	}

	return namedDomain(name), nil
}

func (h *poweredOffHypervisor) StopIdle(_ context.Context, domain hypervisor.Domain) (bool, error) {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	delete(h.running, domain.Name)

	return false, nil
}

func (*poweredOffHypervisor) Idle(context.Context, hypervisor.Domain) (bool, error) { return true, nil }

func (*poweredOffHypervisor) ActiveBackup(context.Context, hypervisor.Domain) (string, error) {
	return "", nil
}

func (*poweredOffHypervisor) Busy(context.Context, hypervisor.Domain) (bool, error) {
	return false, nil
}

func (*poweredOffHypervisor) Checkpoints(context.Context, hypervisor.Domain) ([]string, bool, error) {
	return nil, true, nil
}

func (h *poweredOffHypervisor) BeginBackup(
	_ context.Context, domain hypervisor.Domain, _ hypervisor.BackupRequest,
) error {
	h.mutex.Lock()

	if h.running[domain.Name] {
		h.begun = append(h.begun, domain.Name)
	}

	h.mutex.Unlock()
	time.Sleep(time.Hour)

	return errFake
}

func (h *poweredOffHypervisor) isOn(name string) bool {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	return h.running[name]
}

// namedDomain returns a machine whose UUID depends on its name.
func namedDomain(name string) hypervisor.Domain {
	domain := testDomain(testDisk)
	domain.Name, domain.UUID = name, uuid.UUID{0: name[0]}

	return domain
}

type emptyRepository struct{ Repository }

func (emptyRepository) Check(context.Context) error { return nil }

func (emptyRepository) Snapshots(context.Context, ...string) ([]restic.Snapshot, error) {
	return []restic.Snapshot{}, nil
}

// TestMachinesWaitTurnedOff makes the first backup of several machines that are off. They must not be started until
// their turn, which can take hours.
func TestMachinesWaitTurnedOff(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()

	synctest.Test(t, func(t *testing.T) {
		names := []string{"a", "b", "c", "d", "e"}
		machines := poweredOff()
		startAll(t, machines, directory, NewSlots(2, 1), names).Wait()

		// One is being read, and another one can be finding out that it has to wait.
		if machines.most > 2 || !slices.Equal(slices.Sorted(slices.Values(machines.begun)), names) {
			t.Errorf("%d machines were on at the same time, and the backups were %v", machines.most, machines.begun)
		}

		if len(machines.running) != 0 {
			t.Errorf("these machines are still on: %v", machines.running)
		}
	})
}

// TestOmittedRunStartsNothing finds that another process has the machine, which is off while it waits for its turn.
func TestOmittedRunStartsNothing(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()

	synctest.Test(t, func(t *testing.T) {
		machines := poweredOff()

		wait := startAll(t, machines, directory, NewSlots(2, 1), []string{"a", "b"})

		backup, _ := testBackup(nil, emptyRepository{Repository: nil})
		backup.Hypervisor, backup.Directory = machines, directory

		_, err := backup.Run(t.Context(), Request{
			Machine: "b", PoweredOff: PoweredOffStart, Freeze: FreezeNever, Run: uuid.New(),
			Started: nil, Entered: nil, Disks: hypervisor.DiskSelection{}, Compare: false,
		})
		if !errors.Is(err, ErrBusy) {
			t.Errorf("error = %v, want ErrBusy", err)
		}

		if !machines.isOn("a") {
			t.Error("the omitted run interrupted the first backup")
		}

		if machines.isOn("b") {
			t.Error("the omitted run left the machine on")
		}

		wait.Wait()
	})
}

// TestTurnedOffWhileWaiting turns off a machine while it waits for another one.
func TestTurnedOffWhileWaiting(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()

	synctest.Test(t, func(t *testing.T) {
		names := []string{"a", "b"}
		machines := poweredOff("b")
		machines.stopsLater = "b"

		startAll(t, machines, directory, NewSlots(2, 1), names).Wait()

		if !slices.Equal(machines.begun, names) || len(machines.running) != 0 {
			t.Errorf("the backups were %v, and these machines are still on: %v", machines.begun, machines.running)
		}
	})
}

func TestOfflineRepositoryKeepsMachineOff(t *testing.T) {
	t.Parallel()

	machines := poweredOff()
	repository := testRepository(t)
	repository.err = errFake
	backup, _ := testBackup(nil, repository)
	backup.Hypervisor, backup.Directory = machines, t.TempDir()

	_, err := backup.Run(t.Context(), Request{
		Machine: "a", PoweredOff: PoweredOffStart, Freeze: FreezeNever, Run: uuid.New(),
		Started: nil, Entered: nil, Disks: hypervisor.DiskSelection{}, Compare: false,
	})
	if !errors.Is(err, errFake) || machines.most != 0 {
		t.Errorf("error = %v, machines started = %d", err, machines.most)
	}
}

// replacedHypervisor resolves the name to a different machine immediately after locking.
type replacedHypervisor struct{ *poweredOffHypervisor }

func (*replacedHypervisor) UUID(context.Context, string) (string, error) {
	return namedDomain("a").UUID.String(), nil
}

func TestReplacedAfterLock(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()

	synctest.Test(t, func(t *testing.T) {
		machines := poweredOff("b")
		backup, _ := testBackup(nil, emptyRepository{Repository: nil})
		backup.Hypervisor, backup.Directory, backup.Timeout = &replacedHypervisor{machines}, directory, 2*time.Hour

		_, err := backup.Run(t.Context(), Request{
			Machine: "b", PoweredOff: PoweredOffStart, Freeze: FreezeNever, Run: uuid.New(),
			Started: nil, Entered: nil, Disks: hypervisor.DiskSelection{}, Compare: false,
		})
		if !errors.Is(err, hypervisor.ErrReplaced) || len(machines.begun) != 0 || !machines.isOn("b") {
			t.Errorf("error = %v, backups = %v, replacement running = %t", err, machines.begun, machines.isOn("b"))
		}
	})
}

func TestReplacedWhileWaiting(t *testing.T) {
	t.Parallel()

	machines := poweredOff("b")
	backup, _ := testBackup(nil, nil)
	backup.Hypervisor = machines

	var request Request

	request.Machine = "b"

	_, err := backup.refresh(t.Context(), request, namedDomain("a"), nil)
	if !errors.Is(err, hypervisor.ErrReplaced) || !machines.isOn("b") {
		t.Errorf("error = %v, replacement running = %t", err, machines.isOn("b"))
	}
}

// restartedHypervisor has lost its connection.
type restartedHypervisor struct {
	*poweredOffHypervisor

	connected bool
}

func (h *restartedHypervisor) Reconnect(context.Context) error {
	h.connected = true

	return nil
}

func (h *restartedHypervisor) Domain(
	ctx context.Context, name string, selection hypervisor.DiskSelection,
) (hypervisor.Domain, error) {
	if !h.connected {
		return hypervisor.Domain{}, hypervisor.ErrDisconnected
	}

	return h.poweredOffHypervisor.Domain(ctx, name, selection)
}

func TestReconnectsAfterWaiting(t *testing.T) {
	t.Parallel()

	backup, _ := testBackup(nil, nil)
	backup.Hypervisor = &restartedHypervisor{poweredOffHypervisor: poweredOff("a"), connected: false}

	var request Request

	request.Machine = "a"

	_, err := backup.inspect(t.Context(), request, namedDomain("a").UUID.String())
	if err != nil {
		t.Error(err)
	}
}

// startAll lets each machine reach the full backup queue before the next one starts.
// Entered alone only guarantees a general slot, so a later machine could get the full slot first.
func startAll(t *testing.T, machines Hypervisor, directory string, slots *Slots, names []string) *sync.WaitGroup {
	t.Helper()

	backup, _ := testBackup(nil, emptyRepository{Repository: nil})
	backup.Hypervisor, backup.Directory, backup.Slots, backup.Timeout = machines, directory, slots, 2*time.Hour

	wait := new(sync.WaitGroup)

	for _, name := range names {
		wait.Go(func() {
			_, err := backup.Run(t.Context(), Request{
				Machine: name, PoweredOff: PoweredOffStart, Freeze: FreezeNever, Run: uuid.New(),
				Started: nil, Entered: nil, Disks: hypervisor.DiskSelection{}, Compare: false,
			})
			if !errors.Is(err, errFake) {
				t.Errorf("machine %s: %v", name, err)
			}
		})
		synctest.Wait()
	}

	return wait
}
