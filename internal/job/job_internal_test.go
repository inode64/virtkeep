package job

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/capture"
	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/region"
	"github.com/inode64/virtkeep/internal/regionfs"
	"github.com/inode64/virtkeep/internal/restic"
)

const (
	testRegion = 10
	testSize   = 45
	testDisk   = "vda"
	testImage  = "original"
	testUUID   = "11111111-1111-4111-8111-111111111111"
	olderRun   = "22222222-2222-4222-8222-222222222222"
	newerRun   = "33333333-3333-4333-8333-333333333333"
	older      = hypervisor.CheckpointPrefix + olderRun
	newer      = hypervisor.CheckpointPrefix + newerRun
)

var errFake = errors.New("fake failure")

// fakeHypervisor implements the calls that the reconciliation needs.
type fakeHypervisor struct {
	Hypervisor

	mergeErr    error
	diskSizeErr error
	checkpoints []string
	capacity    uint64
}

func (h *fakeHypervisor) DiskSize(context.Context, hypervisor.Domain, string) (uint64, error) {
	if h.diskSizeErr != nil {
		return 0, h.diskSizeErr
	}

	return h.capacity, nil
}

func (h *fakeHypervisor) Checkpoints(context.Context, hypervisor.Domain) ([]string, bool, error) {
	return slices.Clone(h.checkpoints), true, nil
}

func (h *fakeHypervisor) DeleteCheckpoint(ctx context.Context, domain hypervisor.Domain, name string) error {
	if h.mergeErr != nil {
		return h.mergeErr
	}

	return h.DiscardCheckpoint(ctx, domain, name)
}

func (h *fakeHypervisor) RetireCheckpoint(ctx context.Context, domain hypervisor.Domain, name string) error {
	return h.DeleteCheckpoint(ctx, domain, name)
}

func (h *fakeHypervisor) DiscardCheckpoint(_ context.Context, _ hypervisor.Domain, name string) error {
	h.checkpoints = slices.DeleteFunc(h.checkpoints, func(other string) bool { return other == name })

	return nil
}

type fakeRepository struct {
	Repository

	err error
	// unreadable is the failure to read a file of a snapshot.
	unreadable error
	manifests  map[string][]byte
	manifest   []byte
	snapshots  []restic.Snapshot
	files      []restic.File
}

func (r fakeRepository) Check(context.Context) error { return r.err }

func (r fakeRepository) Snapshots(context.Context, ...string) ([]restic.Snapshot, error) {
	return r.snapshots, r.err
}

func (r fakeRepository) Files(context.Context, string) ([]restic.File, error) {
	return r.files, nil
}

func (r fakeRepository) Dump(_ context.Context, snapshotID, _ string, output io.Writer) error {
	data := r.manifest
	if len(data) == 0 {
		data = r.manifests[snapshotID]
	}

	_, err := output.Write(data)

	return errors.Join(err, r.unreadable)
}

type fakeDisk struct {
	content capture.Map
	size    uint64
}

func (d fakeDisk) Size() uint64 { return d.size }

func (d fakeDisk) Map(context.Context) (capture.Map, error) { return d.content, nil }

func (fakeDisk) ReadAt(buffer []byte, offset uint64) error {
	binary.BigEndian.PutUint32(buffer, uint32(offset&math.MaxUint32))

	return nil
}

func testDomain(disks ...string) hypervisor.Domain {
	var domain hypervisor.Domain

	domain.Name, domain.UUID, domain.Disks = "vm", uuid.MustParse(testUUID), disks
	domain.Images = map[string]string{testDisk: testImage}

	return domain
}

func testSnapshot(run string, total int) restic.Snapshot {
	return restic.Snapshot{
		ID:     "snapshot-" + run,
		Time:   time.Unix(0, 0),
		Host:   "",
		Parent: "",
		Tags: []string{
			catalog.ProductTag, catalog.DomainTag + "=" + testUUID, catalog.RunTag + "=" + run,
			"files=3", "image-vda=" + testImage,
		},
		Summary: restic.Summary{SnapshotID: "", Changed: 0, Unmodified: 0, Total: total, Stored: 0},
	}
}

// testRepository contains the given snapshots, all with one region of vda, the manifest and the definition.
func testRepository(t *testing.T, snapshots ...restic.Snapshot) fakeRepository {
	t.Helper()

	layout := region.Layout{DiskSize: testSize, RegionSize: testRegion}
	domainUUID := uuid.MustParse(testUUID)
	manifests := make(map[string][]byte, len(snapshots))
	size := uint64(0)

	for _, snapshot := range snapshots {
		runText := snapshot.Tag(catalog.RunTag)

		runID, err := uuid.Parse(runText)
		if err != nil {
			runID = uuid.New()
		}

		data, err := manifest.Manifest{
			LastFrozen: time.Time{},
			WholeRead:  time.Time{},
			Created:    time.Unix(0, 0), Domain: "vm", Checkpoint: hypervisor.CheckpointPrefix + runText,
			Version: manifest.Version,
			Omitted: nil, Disks: []manifest.Disk{manifest.NewDisk(testDisk, layout, region.Set{3: {}})},
			Run: runID, DomainUUID: domainUUID, Full: true, Consistency: manifest.CrashConsistent,
		}.Encode()
		if err != nil {
			t.Fatal(err)
		}

		manifests[snapshot.ID] = data
		size = uint64(len(data))
	}

	return fakeRepository{
		Repository: nil, err: nil, unreadable: nil, manifests: manifests, manifest: nil, snapshots: snapshots,
		files: []restic.File{
			{ModTime: time.Unix(100, 0), Path: "/" + region.Path(testDisk, 3), Size: testRegion},
			{ModTime: time.Unix(200, 0), Path: "/" + manifest.Path, Size: size},
			{ModTime: time.Unix(200, 0), Path: "/" + manifest.DomainPath, Size: 1},
		},
	}
}

func testBackup(checkpoints []string, repository Repository) (*Backup, *fakeHypervisor) {
	machine := &fakeHypervisor{
		Hypervisor: nil, checkpoints: checkpoints, capacity: testSize, mergeErr: nil, diskSizeErr: nil,
	}

	return &Backup{
		Retire: nil, RepositoryID: "",
		FreezeEvery: 0, CompareEvery: 0, Hooks: Hooks{},
		Hypervisor: machine, Repository: repository, Logger: slog.New(slog.DiscardHandler),
		Directory: "", Host: "", RegionSize: testRegion, ScratchReserve: 0,
		Staging: StagingNever, StagingLimit: 0, Timeout: time.Hour, Slots: NewSlots(1, 1),
	}, machine
}

func TestReconcile(t *testing.T) {
	t.Parallel()

	const complete, incomplete = 3, 1

	cases := []struct {
		name        string
		parent      string
		disk        string
		checkpoints []string
		remaining   []string
		snapshots   []restic.Snapshot
	}{
		{name: "first run", parent: "", disk: testDisk, checkpoints: nil, remaining: nil, snapshots: nil},
		{
			name: "normal", parent: older, disk: testDisk, checkpoints: []string{older},
			remaining: []string{older}, snapshots: []restic.Snapshot{testSnapshot(olderRun, complete)},
		},
		{
			name: "killed before the snapshot", parent: older, disk: testDisk,
			checkpoints: []string{older, newer}, remaining: []string{older},
			snapshots: []restic.Snapshot{testSnapshot(olderRun, complete), testSnapshot(newerRun, incomplete)},
		},
		{
			name: "killed before the confirmation", parent: newer, disk: testDisk,
			checkpoints: []string{older, newer}, remaining: []string{newer},
			snapshots: []restic.Snapshot{testSnapshot(olderRun, complete), testSnapshot(newerRun, complete)},
		},
		{
			name: "deleted snapshot", parent: "", disk: testDisk, checkpoints: []string{older}, remaining: nil,
			snapshots: nil,
		},
		{
			name: "other disks", parent: older, disk: "vdb", checkpoints: []string{older}, remaining: []string{older},
			snapshots: []restic.Snapshot{testSnapshot(olderRun, complete)},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			backup, machine := testBackup(test.checkpoints, testRepository(t, test.snapshots...))

			prior, err := backup.reconcile(t.Context(), testDomain(test.disk))
			base := prior.base

			got := ""
			if base != nil {
				got = base.checkpoint
			}

			if got != test.parent || errors.Is(err, errNoParent) != (test.parent == "") {
				t.Errorf("parent = %q, %v, want %q", got, err, test.parent)
			}

			if !slices.Equal(machine.checkpoints, test.remaining) {
				t.Errorf("checkpoints = %v, want %v", machine.checkpoints, test.remaining)
			}
		})
	}
}

// TestReconcileWithoutRecord has a checkpoint of when the disk had another format.
func TestReconcileWithoutRecord(t *testing.T) {
	t.Parallel()

	backup, machine := testBackup([]string{older}, testRepository(t, testSnapshot(olderRun, 3)))
	domain := testDomain(testDisk)
	domain.Whole = domain.Disks

	prior, err := backup.reconcile(t.Context(), domain)
	if err != nil || prior.base == nil || prior.base.fullReason == "" ||
		!slices.Equal(machine.checkpoints, []string{older}) {
		t.Errorf("expected a full backup before retiring the checkpoint: %v, %v", err, machine.checkpoints)
	}
}

func TestReconcileKeepsCheckpointsWithoutRepository(t *testing.T) {
	t.Parallel()

	repository := testRepository(t)
	repository.err = errFake
	backup, machine := testBackup([]string{older}, repository)

	_, err := backup.reconcile(t.Context(), testDomain(testDisk))
	if !errors.Is(err, errFake) || len(machine.checkpoints) != 1 {
		t.Errorf("error = %v with checkpoints %v, want both untouched", err, machine.checkpoints)
	}
}

// fadingRepository only answers the first time.
type fadingRepository struct {
	Repository

	asked *bool
}

func (r fadingRepository) Snapshots(ctx context.Context, tags ...string) ([]restic.Snapshot, error) {
	if *r.asked {
		return nil, errFake
	}

	*r.asked = true

	return r.Repository.Snapshots(ctx, tags...)
}

// failure returns the error of a program that ends like this.
func failure(t *testing.T, script string) error {
	t.Helper()

	//nolint:gosec,wrapcheck // The scripts are the ones of the test, which needs the error as it is.
	return exec.CommandContext(t.Context(), "sh", "-c", script).Run()
}

// TestReconcileUnusableParent tells a snapshot that has lost data, which only a full backup can replace, from a
// repository that cannot be used now.
func TestReconcileUnusableParent(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		change func(repository *fakeRepository)
		fades  bool
		kept   bool
	}{
		"lost manifest":  {func(r *fakeRepository) { r.unreadable = failure(t, "exit 1") }, false, false},
		"other manifest": {func(r *fakeRepository) { r.manifest = []byte(`{"version":99}`) }, false, false},
		"short region":   {func(r *fakeRepository) { r.files[0].Size-- }, false, false},
		"other region": {
			func(r *fakeRepository) { r.files[0].Path = "/" + region.Path(testDisk, 2) },
			false,
			false,
		},
		"empty definition": {func(r *fakeRepository) { r.files[2].Size = 0 }, false, false},
		"no repository":    {func(r *fakeRepository) { r.unreadable = failure(t, "exit 1") }, true, true},
		"locked":           {func(r *fakeRepository) { r.unreadable = failure(t, "exit 11") }, false, true},
		"killed":           {func(r *fakeRepository) { r.unreadable = failure(t, "kill -9 $$") }, false, true},
		"not started": {
			func(r *fakeRepository) {
				r.unreadable = restic.New("/nonexistent", nil).Dump(t.Context(), "snapshot", "/file", io.Discard)
			},
			false,
			true,
		},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fake := testRepository(t, testSnapshot(olderRun, 3))
			test.change(&fake)

			var repository Repository = fake
			if test.fades {
				repository = fadingRepository{Repository: fake, asked: new(false)}
			}

			backup, machine := testBackup([]string{older}, repository)

			_, err := backup.reconcile(t.Context(), testDomain(testDisk))
			if errors.Is(err, errNoParent) == test.kept || (len(machine.checkpoints) == 1) != test.kept {
				t.Errorf("error = %v with checkpoints %v", err, machine.checkpoints)
			}
		})
	}
}

func TestPlanReusesOnlyStoredCleanRegions(t *testing.T) {
	t.Parallel()

	stored, created := time.Unix(100, 0), time.Unix(200, 0)
	layout := region.Layout{DiskSize: testSize, RegionSize: testRegion}
	base := &parent{
		fullReason: "",
		compare:    false,
		latest:     stored, regions: map[string]map[uint64]time.Time{testDisk: {0: stored, 1: stored, 2: stored}},
		checkpoint: "", snapshotID: "", manifest: manifest.Manifest{},
	}
	base.manifest.Disks = []manifest.Disk{manifest.NewDisk(testDisk, layout, region.Set{0: {}, 1: {}, 2: {}})}

	source := fakeDisk{size: testSize, content: capture.Map{
		// Region 0 is clean, 1 was written, 2 was discarded, 3 never had data and 4 is new.
		Data:  []region.Extent{{Offset: 0, Length: 20}, {Offset: 40, Length: 5}},
		Dirty: []region.Extent{{Offset: 15, Length: 1}, {Offset: 20, Length: 10}, {Offset: 40, Length: 5}},
	}}

	var tree plan

	err := tree.addDisk(t.Context(), testDisk, source, base, testRegion, created)
	if err != nil {
		t.Fatal(err)
	}

	if tree.read != 2 || len(tree.files) != 3 {
		t.Fatalf("planned %d files with %d reads, want 3 and 2", len(tree.files), tree.read)
	}

	// The last region is shorter than the others.
	if tree.changed != 16 || tree.size() != testRegion+5 {
		t.Errorf("%d bytes changed and %d would be read, want 16 and %d", tree.changed, tree.size(), testRegion+5)
	}

	if file := tree.files[0]; file.Content != nil || !file.ModTime.Equal(stored) {
		t.Errorf("the clean region would be read: %+v", file)
	}

	if file := tree.files[1]; file.Content == nil || !file.ModTime.Equal(created) {
		t.Errorf("the written region would not be read: %+v", file)
	}

	content, err := tree.files[2].Content()
	if err != nil || len(content) != 5 || content[3] != 40 {
		t.Errorf("the last region = %v, %v, want 5 bytes from 40", content, err)
	}

	if got := tree.disks[0].Present(); got != 3 {
		t.Errorf("the manifest has %d regions, want 3", got)
	}

	source.size++

	err = tree.addDisk(t.Context(), testDisk, source, base, testRegion, created)
	if !errors.Is(err, errLayoutChanged) {
		t.Errorf("a resized disk gave %v, want errLayoutChanged", err)
	}
}

// TestReportProgress reads one of ten files every 30 seconds, after a minute without reading anything.
func TestReportProgress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var output bytes.Buffer

		backup, _ := testBackup(nil, nil)
		backup.Logger = slog.New(slog.NewTextHandler(&output, nil))

		started := time.Now()
		stop := backup.reportProgress(t.Context(), 10, func() int {
			return int((time.Since(started) - time.Minute) / (30 * time.Second))
		})

		synctest.Sleep(3*time.Minute + time.Second)
		stop()
		synctest.Sleep(time.Hour)

		var lines []string

		for line := range strings.Lines(output.String()) {
			_, line, _ = strings.Cut(strings.TrimSpace(line), " level=INFO ")
			lines = append(lines, line)
		}

		want := []string{
			`msg="storing the machine" read=0 of=10`,
			`msg="storing the machine" read=2 of=10 remaining=8m0s`,
			`msg="storing the machine" read=4 of=10 remaining=4m30s`,
		}
		if !slices.Equal(lines, want) {
			t.Errorf("the progress was:\n%s", &output)
		}
	})
}

func TestVerify(t *testing.T) {
	t.Parallel()

	tree := plan{
		cache:    stagingFile{},
		files:    make([]regionfs.File, 3),
		disks:    nil,
		clean:    nil,
		appeared: nil,
		read:     1,
		changed:  0,
	}

	cases := []struct {
		total, unmodified, read int
		valid                   bool
	}{
		{total: 3, unmodified: 2, read: 1, valid: true},
		{total: 2, unmodified: 2, read: 1, valid: false},
		{total: 3, unmodified: 1, read: 1, valid: false},
		{total: 3, unmodified: 2, read: 2, valid: false},
	}

	for index, test := range cases {
		summary := restic.Summary{
			SnapshotID: "", Changed: 0, Unmodified: test.unmodified, Total: test.total, Stored: 0,
		}

		err := verify(summary, tree, test.read)
		if (err == nil) != test.valid {
			t.Errorf("case %d: verify() = %v, want valid = %v", index, err, test.valid)
		}
	}
}

func TestWorkspaceHasOneOwner(t *testing.T) {
	t.Parallel()

	directory, domain, logger := t.TempDir(), testDomain(testDisk), slog.New(slog.DiscardHandler)

	first, err := openWorkspace(directory, domain.UUID.String())
	if err != nil {
		t.Fatal(err)
	}

	_, err = openWorkspace(directory, domain.UUID.String())
	if !errors.Is(err, ErrBusy) {
		t.Errorf("the second owner got %v, want ErrBusy", err)
	}

	first.close(t.Context(), logger)

	second, err := openWorkspace(directory, domain.UUID.String())
	if err != nil {
		t.Fatalf("the lock was not released: %v", err)
	}

	second.close(t.Context(), logger)
}

// TestLockIsReleasedWithCopies keeps a copy of the descriptor, as a process that is being started does until its exec.
func TestLockIsReleasedWithCopies(t *testing.T) {
	t.Parallel()

	backup, _ := testBackup(nil, nil)
	directory, domain := t.TempDir(), testDomain(testDisk)

	first, err := openWorkspace(directory, domain.UUID.String())
	if err != nil {
		t.Fatal(err)
	}

	inherited, err := syscall.Dup(int(first.lock.Fd()))
	if err != nil {
		t.Fatal(err)
	}

	first.close(t.Context(), backup.Logger)

	second, err := openWorkspace(directory, domain.UUID.String())
	if err != nil {
		t.Errorf("the lock is still held: %v", err)
	} else {
		second.close(t.Context(), backup.Logger)
	}

	err = syscall.Close(inherited)
	if err != nil {
		t.Error(err)
	}
}

func TestParentWithoutMatchingImage(t *testing.T) {
	t.Parallel()

	for _, identity := range []string{"", "replacement", testImage} {
		snapshot := testSnapshot(olderRun, 3)
		if identity == testImage {
			// A snapshot from before image tags were introduced.
			snapshot.Tags = snapshot.Tags[:len(snapshot.Tags)-1]
		}

		backup, machine := testBackup([]string{older}, testRepository(t, snapshot))
		domain := testDomain(testDisk)
		domain.Images[testDisk] = identity

		prior, err := backup.reconcile(t.Context(), domain)

		base := prior.base
		if err != nil || base == nil || base.fullReason != "cannot confirm image identity for "+testDisk ||
			!slices.Equal(machine.checkpoints, []string{older}) {
			t.Errorf("image %q: parent %+v, %v, checkpoints %v", identity, base, err, machine.checkpoints)
		}
	}
}

func TestConflictingParentTagsRequireFull(t *testing.T) {
	t.Parallel()

	for _, extra := range []string{"vm=other", "run=other", "files=4", "image-vda=other"} {
		snapshot := testSnapshot(olderRun, 3)
		snapshot.Tags = append(snapshot.Tags, extra)
		backup, _ := testBackup([]string{older}, testRepository(t, snapshot))

		got, err := backup.Preview(t.Context(), testDomain(testDisk), false)
		if err != nil || !got.Full {
			t.Errorf("with %q, expected a full backup, got %+v, %v", extra, got, err)
		}
	}
}

func TestPreviewKeepsCheckpoints(t *testing.T) {
	t.Parallel()

	repository := testRepository(t, testSnapshot(olderRun, 3), testSnapshot(newerRun, 1))
	backup, machine := testBackup([]string{older, newer}, repository)
	domain := testDomain(testDisk)

	check := func(want Forecast) {
		t.Helper()

		got, err := backup.Preview(t.Context(), domain, false)
		if err != nil || got != want {
			t.Errorf("preview = %+v, %v, want %+v", got, err, want)
		}

		if !slices.Equal(machine.checkpoints, []string{older, newer}) {
			t.Fatalf("the preview left checkpoints %v", machine.checkpoints)
		}
	}

	check(Forecast{Full: false, Reason: "parent snapshot-" + olderRun, DiskBytes: testSize, WholeBytes: 0})

	machine.capacity++

	check(Forecast{Full: true, Reason: "size changed for vda", DiskBytes: testSize + 1, WholeBytes: testSize + 1})

	domain.Images[testDisk] = "different"

	check(Forecast{
		Full: true, Reason: "cannot confirm image identity for vda", DiskBytes: testSize + 1, WholeBytes: testSize + 1,
	})

	domain.Whole = domain.Disks

	check(Forecast{Full: true, Reason: "no disk records changes", DiskBytes: testSize + 1, WholeBytes: testSize + 1})

	repository.err = errFake
	backup.Repository = repository

	_, err := backup.Preview(t.Context(), domain, false)
	if !errors.Is(err, errFake) {
		t.Errorf("repository failure: %v", err)
	}
}

func TestPreviewCompareEstimate(t *testing.T) {
	t.Parallel()

	repository := testRepository(t, testSnapshot(olderRun, 3))
	backup, _ := testBackup([]string{older}, repository)
	domain := testDomain(testDisk)

	got, err := backup.Preview(t.Context(), domain, true)

	want := Forecast{
		Full:       false,
		Reason:     "parent snapshot-" + olderRun + ", reading all disks for comparison",
		DiskBytes:  testSize,
		WholeBytes: testSize,
	}
	if err != nil || got != want {
		t.Errorf("compare preview = %+v, %v, want %+v", got, err, want)
	}
}

func TestPreviewDiskSizeFailureHandling(t *testing.T) {
	t.Parallel()

	repository := testRepository(t, testSnapshot(olderRun, 3))
	backup, machine := testBackup([]string{older}, repository)
	machine.diskSizeErr = errFake

	domain := testDomain(testDisk)

	// Size comparison against the parent is required for an incremental forecast.
	_, err := backup.Preview(t.Context(), domain, false)
	if !errors.Is(err, errFake) {
		t.Fatalf("incremental preview error = %v, want errFake", err)
	}

	// Without a checkpointed disk, size estimation is best-effort and must not abort a FULL forecast.
	domain.Whole = domain.Disks

	got, err := backup.Preview(t.Context(), domain, false)
	if err != nil || !got.Full || got.DiskBytes != 0 || got.WholeBytes != 0 {
		t.Errorf("full preview with unavailable size = %+v, %v", got, err)
	}
}

func TestCaptureTime(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()

	for _, offset := range []time.Duration{-time.Minute, 0, time.Minute, 2 * time.Hour} {
		snapshot := testSnapshot(olderRun, 3)
		snapshot.Time = now.Add(offset)
		backup, _ := testBackup([]string{older}, testRepository(t, snapshot))

		prior, err := backup.reconcile(t.Context(), testDomain(testDisk))

		base := prior.base
		if err != nil || base == nil {
			t.Fatalf("parent: %v", err)
		}

		if (base.fullReason != "") != (offset > time.Hour) {
			t.Errorf("offset %v: reason %q", offset, base.fullReason)
		}

		if base.fullReason != "" {
			prior.base = nil
		}

		want := now
		if offset >= 0 && offset <= time.Hour {
			want = snapshot.Time.Truncate(time.Second).Add(time.Second)
		}

		if got := prior.captureTime(now); !got.Equal(want) {
			t.Errorf("after %v: got %v, want %v", snapshot.Time, got, want)
		}
	}
}

func TestReconcileRejectsMismatchedManifest(t *testing.T) {
	t.Parallel()

	runID := uuid.New()
	checkpoint := hypervisor.CheckpointPrefix + runID.String()
	domain := testDomain(testDisk)
	layout := region.Layout{DiskSize: testSize, RegionSize: testRegion}

	for name, mutate := range map[string]func(*manifest.Manifest){
		"other domain":     func(m *manifest.Manifest) { m.DomainUUID = uuid.New() },
		"other run":        func(m *manifest.Manifest) { m.Run = uuid.New() },
		"other checkpoint": func(m *manifest.Manifest) { m.Checkpoint = hypervisor.CheckpointPrefix + uuid.New().String() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			description := manifest.Manifest{
				LastFrozen: time.Time{}, WholeRead: time.Time{},
				Created: time.Unix(0, 0), Domain: domain.Name, Checkpoint: checkpoint, Version: manifest.Version,
				Omitted: nil, Disks: []manifest.Disk{manifest.NewDisk(testDisk, layout, region.Set{3: {}})},
				Run: runID, DomainUUID: domain.UUID, Full: true, Consistency: manifest.CrashConsistent,
			}
			mutate(&description)

			data, err := description.Encode()
			if err != nil {
				t.Fatal(err)
			}

			repository := testRepository(t, testSnapshot(runID.String(), 3))
			repository.manifest = data
			repository.files[1].Size = uint64(len(data))

			backup, _ := testBackup([]string{checkpoint}, repository)

			prior, err := backup.reconcile(t.Context(), domain)
			if prior.base != nil || !errors.Is(err, errNoParent) {
				t.Errorf("%s: parent = %+v, error = %v, want errNoParent", name, prior.base, err)
			}
		})
	}
}

func TestReconcileRequiresMerge(t *testing.T) {
	t.Parallel()

	repository := testRepository(t, testSnapshot(olderRun, 3), testSnapshot(newerRun, 1))
	backup, machine := testBackup([]string{older, newer}, repository)
	machine.mergeErr = errFake

	prior, err := backup.reconcile(t.Context(), testDomain(testDisk))

	base, pending := prior.base, prior.checkpoints
	if base != nil || !errors.Is(err, errNoParent) || !errors.Is(err, errFake) {
		t.Errorf("parent = %+v, error = %v, want a full backup", base, err)
	}

	if !slices.Equal(pending, []string{older, newer}) || !slices.Equal(machine.checkpoints, pending) {
		t.Errorf("pending = %v, remaining = %v, want both", pending, machine.checkpoints)
	}
}
