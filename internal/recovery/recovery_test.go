package recovery_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/region"
	"github.com/inode64/virtkeep/internal/restic"
)

var errDump = errors.New("dump failed")

type entry struct {
	name string
	data string
}

type fakeRepository struct {
	err      error
	files    []restic.File
	manifest []byte
	entries  []entry
}

func (r fakeRepository) Files(context.Context, string) ([]restic.File, error) { return r.files, r.err }

func (r fakeRepository) Dump(_ context.Context, _, path string, output io.Writer) error {
	if path == "/"+manifest.Path {
		_, err := output.Write(r.manifest)

		return err //nolint:wrapcheck // The fake returns the error as it is.
	}

	archive := tar.NewWriter(output)

	for _, item := range r.entries {
		if !strings.HasPrefix("/"+item.name, path) {
			continue
		}

		var header tar.Header

		header.Typeflag, header.Name, header.Size, header.Mode = tar.TypeReg, item.name, int64(len(item.data)), 0o600

		err := errors.Join(archive.WriteHeader(&header))
		if err != nil {
			return err
		}

		_, err = io.WriteString(archive, item.data)
		if err != nil {
			return err //nolint:wrapcheck // The fake returns the error as it is.
		}
	}

	return errors.Join(archive.Close(), r.err)
}

// repository describes a disk of 10 bytes in regions of 4, where only the first and the last one are stored.
func repository(t *testing.T, dumpErr error, entries ...entry) fakeRepository {
	t.Helper()

	layout := region.Layout{DiskSize: 10, RegionSize: 4}

	data, err := manifest.Manifest{
		LastFrozen:  time.Time{},
		WholeRead:   time.Time{},
		Consistency: manifest.CrashConsistent,
		Created:     time.Unix(0, 0), Domain: "vm", Checkpoint: "", Version: manifest.Version,
		Omitted: nil, Disks: []manifest.Disk{manifest.NewDisk("vda", layout, region.Set{0: {}, 2: {}})},
		Run: uuid.New(), DomainUUID: uuid.New(), Full: true,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}

	return fakeRepository{err: dumpErr, manifest: data, entries: entries, files: nil}
}

const (
	firstRegion = "abcd"
	smallDomain = "<domain><devices><disk device='disk'><target dev='vda'/></disk></devices></domain>"
)

// manifestOnly fails if somebody asks for the content of a disk.
type manifestOnly struct{ fakeRepository }

func (r manifestOnly) Dump(ctx context.Context, snapshotID, path string, output io.Writer) error {
	if path != "/"+manifest.Path {
		return errDump
	}

	return r.fakeRepository.Dump(ctx, snapshotID, path, output)
}

// TestDiskWithoutConverter must not read a whole disk to find out at the end that nothing can convert it.
func TestDiskWithoutConverter(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	request := rawDisk(filepath.Join(t.TempDir(), "disk"))
	request.Format = recovery.FormatQCOW2

	err := recovery.Disk(t.Context(), manifestOnly{repository(t, nil)}, request)
	if !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("error = %v, want the missing program", err)
	}
}

func rawDisk(destination string) recovery.DiskRequest {
	return recovery.DiskRequest{
		Snapshot: "snapshot", Disk: "vda", Destination: destination, Format: recovery.FormatRaw,
	}
}

func rawDisks(directory string, more ...string) recovery.DisksRequest {
	disk := rawDisk(directory)

	return recovery.DisksRequest{
		Snapshot: disk.Snapshot, Disks: append(more, disk.Disk), Directory: directory, Format: disk.Format,
	}
}

func rawMachine(directory string) recovery.MachineRequest {
	return recovery.MachineRequest{Snapshot: "snapshot", Directory: directory, Format: recovery.FormatRaw, Name: ""}
}

func TestDisk(t *testing.T) {
	t.Parallel()

	destination := filepath.Join(t.TempDir(), "vda.raw")
	source := repository(t, nil, entry{region.Path("vda", 2), "yz"}, entry{region.Path("vda", 0), firstRegion})

	err := recovery.Disk(t.Context(), source, rawDisk(destination))
	if err != nil {
		t.Fatal(err)
	}

	got, err := fs.ReadFile(os.DirFS(filepath.Dir(destination)), filepath.Base(destination))
	if err != nil {
		t.Fatal(err)
	}

	if want := []byte("abcd\x00\x00\x00\x00yz"); !bytes.Equal(got, want) {
		t.Fatalf("restored %q, want %q", got, want)
	}

	err = recovery.Disk(t.Context(), source, rawDisk(destination))
	if !errors.Is(err, os.ErrExist) {
		t.Errorf("error = %v, want one that protects the existing file", err)
	}
}

func TestDisks(t *testing.T) {
	t.Parallel()

	first := entry{region.Path("vda", 0), firstRegion}
	source := repository(t, nil, first, entry{region.Path("vda", 2), "yz"})
	directory := filepath.Join(t.TempDir(), "disks")

	err := recovery.Disks(t.Context(), source, rawDisks(directory))
	if err != nil {
		t.Fatal(err)
	}

	got, err := fs.ReadFile(os.DirFS(directory), "vda.raw")
	if want := "abcd\x00\x00\x00\x00yz"; err != nil || string(got) != want {
		t.Errorf("restored %q, %v, want %q", got, err, want)
	}

	err = recovery.Disks(t.Context(), source, rawDisks(directory))
	if !errors.Is(err, os.ErrExist) {
		t.Errorf("error = %v, want one that protects the existing directory", err)
	}

	directory = filepath.Join(t.TempDir(), "disks")

	for name, err := range map[string]error{
		"incomplete":   recovery.Disks(t.Context(), repository(t, nil, first), rawDisks(directory)),
		"unknown disk": recovery.Disks(t.Context(), source, rawDisks(directory, "vdb")),
	} {
		if err == nil {
			t.Errorf("%s: the restore succeeded", name)
		}
	}

	_, err = os.Stat(directory)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an unfinished restore was left behind: %v", err)
	}
}

func TestDiskRejectsWrongContent(t *testing.T) {
	t.Parallel()

	first, last := entry{region.Path("vda", 0), firstRegion}, entry{region.Path("vda", 2), "yz"}
	cases := map[string]fakeRepository{
		"missing region":   repository(t, nil, first),
		"duplicate region": repository(t, nil, first, first, last),
		"absent region":    repository(t, nil, first, entry{region.Path("vda", 1), "efgh"}, last),
		"past the end":     repository(t, nil, first, last, entry{region.Path("vda", 3), ""}),
		"short region":     repository(t, nil, entry{region.Path("vda", 0), "abc"}, last),
		"other disk":       repository(t, nil, first, entry{"disks/vda2/00000/00000002", "yz"}, last),
		"path traversal":   repository(t, nil, first, last, entry{"disks/vda/00000/../../../etc/passwd", "yz"}),
		"failed dump":      repository(t, errDump, first, last),
	}

	for name, source := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			destination := filepath.Join(t.TempDir(), "vda.raw")

			err := recovery.Disk(t.Context(), source, rawDisk(destination))
			if err == nil {
				t.Error("the restore succeeded")
			}

			_, err = os.Stat(destination)
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("an unfinished image was left behind: %v", err)
			}
		})
	}
}

func TestMachine(t *testing.T) {
	t.Parallel()

	disk := []entry{{region.Path("vda", 0), firstRegion}, {region.Path("vda", 2), "yz"}}
	state := []entry{{"meta/domain.xml", smallDomain}, {"meta/tpm/tpm2/x", "state"}}
	valid := repository(t, nil, slices.Concat(disk, state)...)
	directory := filepath.Join(t.TempDir(), "machine")

	restored, err := recovery.Machine(t.Context(), valid, rawMachine(directory))
	if err != nil {
		t.Fatal(err)
	}

	files := os.DirFS(directory)

	for name, want := range map[string]string{
		"vda.raw": "abcd\x00\x00\x00\x00yz", "tpm/tpm2/x": "state",
		"domain.original.xml": smallDomain, "domain.xml": restored.Definition,
	} {
		got, readErr := fs.ReadFile(files, name)
		if readErr != nil || string(got) != want {
			t.Errorf("%s = %q, %v, want %q", name, got, readErr, want)
		}
	}

	if !strings.Contains(restored.Definition, filepath.Join(directory, "vda.raw")) ||
		restored.TPM != filepath.Join(directory, "tpm") || len(restored.Missing) != 0 {
		t.Errorf("restored = %+v", restored)
	}

	_, err = recovery.Machine(t.Context(), valid, rawMachine(directory))
	if !errors.Is(err, os.ErrExist) {
		t.Errorf("error = %v, want one that protects the existing directory", err)
	}

	for _, name := range []string{"meta/../../escape", "meta//etc/passwd", "meta/vda.raw", "metadata"} {
		destination := filepath.Join(t.TempDir(), "machine")

		_, err := recovery.Machine(
			t.Context(), repository(t, nil, slices.Concat(disk, []entry{{name, "x"}})...), rawMachine(destination),
		)
		if err == nil {
			t.Errorf("the file %s was accepted", name)
		}

		_, err = os.Stat(destination)
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: an unfinished restore was left behind: %v", name, err)
		}
	}
}

func TestInspect(t *testing.T) {
	t.Parallel()

	const complete = "regions of vda"

	file := func(disk string, index, size uint64) restic.File {
		return restic.File{ModTime: time.Time{}, Path: "/" + region.Path(disk, index), Size: size}
	}
	metadata := restic.File{ModTime: time.Time{}, Path: "/" + manifest.Path, Size: 1}
	definition := restic.File{ModTime: time.Time{}, Path: "/" + manifest.DomainPath, Size: 1}
	malformed := restic.File{ModTime: time.Time{}, Path: "/disks/vda/00000/2", Size: 2}

	cases := map[string]struct {
		message string
		files   []restic.File
	}{
		"complete":      {"", []restic.File{metadata, definition, file("vda", 0, 4), file("vda", 2, 2)}},
		"no definition": {manifest.DomainPath, []restic.File{metadata, file("vda", 0, 4), file("vda", 2, 2)}},
		"malformed": {
			"invalid region path",
			[]restic.File{metadata, definition, file("vda", 0, 4), file("vda", 2, 2), malformed},
		},
		"missing":      {complete, []restic.File{metadata, file("vda", 0, 4)}},
		"empty":        {complete, nil},
		"short":        {"has 1 bytes", []restic.File{file("vda", 0, 4), file("vda", 2, 1)}},
		"unannounced":  {"unexpected file", []restic.File{file("vda", 0, 4), file("vda", 1, 4), file("vda", 2, 2)}},
		"past the end": {"unexpected file", []restic.File{file("vda", 3, 4)}},
		"unknown disk": {"vdb", []restic.File{file("vda", 0, 4), file("vda", 2, 2), file("vdb", 0, 4)}},
	}

	for name, test := range cases {
		source := repository(t, nil)
		source.files = test.files

		_, _, err := recovery.Inspect(t.Context(), source, "snapshot")
		if (err == nil) != (test.message == "") || (err != nil && !strings.Contains(err.Error(), test.message)) {
			t.Errorf("%s: error = %v, want %q", name, err, test.message)
		}
	}
}

func TestTrialRejectsSizeOverflow(t *testing.T) {
	t.Parallel()

	var description manifest.Manifest

	description.Version = manifest.Version

	for _, disk := range []struct {
		name string
		size uint64
	}{{"vda", math.MaxInt64}, {"vdb", math.MaxInt64}, {"vdc", 2}} {
		layout := region.Layout{DiskSize: disk.size, RegionSize: disk.size}
		description.Disks = append(description.Disks, manifest.NewDisk(disk.name, layout, region.Set{0: {}}))
	}

	data, err := description.Encode()
	if err != nil {
		t.Fatal(err)
	}

	source := repository(t, nil)
	source.manifest = data

	_, err = recovery.Trial(t.Context(), source, "snapshot", t.TempDir(), 0)
	if err == nil || !strings.Contains(err.Error(), "not enough free space") {
		t.Errorf("error = %v, want a failure before writing disks", err)
	}
}

func TestTrialOfDiskWithoutSize(t *testing.T) {
	t.Parallel()

	var description manifest.Manifest

	description.Version = manifest.Version
	description.Disks = []manifest.Disk{
		manifest.NewDisk("vda", region.Layout{DiskSize: 0, RegionSize: 4}, region.Set{}),
	}

	data, err := description.Encode()
	if err != nil {
		t.Fatal(err)
	}

	source := repository(t, nil, entry{manifest.DomainPath, smallDomain})
	source.manifest = data

	size, err := recovery.Trial(t.Context(), source, "snapshot", t.TempDir(), 0)
	if err != nil || size != 0 {
		t.Errorf("size = %d, error = %v, want an empty disk", size, err)
	}
}

func TestTrial(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	source := repository(
		t, nil, entry{region.Path("vda", 2), "yz"}, entry{region.Path("vda", 0), firstRegion},
		entry{manifest.DomainPath, smallDomain},
	)

	// A trial that was killed left its files.
	err := os.MkdirAll(filepath.Join(base, "trial", "machine", "old"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	size, err := recovery.Trial(t.Context(), source, "snapshot", base, 0)
	if err != nil || size != 6 {
		t.Errorf("size = %d, error = %v, want 6 bytes", size, err)
	}

	_, err = recovery.Trial(t.Context(), source, "snapshot", base, math.MaxUint64)
	if err == nil || !strings.Contains(err.Error(), "not enough free space") {
		t.Errorf("error = %v, want one about the reserve", err)
	}

	// QEMU has to go through a working directory that a trial creates before the first backup.
	base = filepath.Join(base, "new")

	_, err = recovery.Trial(t.Context(), source, "snapshot", base, 0)
	if err != nil {
		t.Error(err)
	}

	information, err := os.Stat(base)
	if err != nil || information.Mode().Perm() != 0o711 {
		t.Errorf("the working directory is %v, %v", information, err)
	}

	left, err := os.ReadDir(filepath.Join(base, "trial"))
	if err != nil || len(left) != 0 {
		t.Errorf("the trials left %v, %v", left, err)
	}
}

func TestExplicitTPMSource(t *testing.T) {
	t.Parallel()

	for kind, path := range map[string]string{"dir": "/state", "file": "/state/x"} {
		tpm := "<tpm><backend type='emulator'><source type='" + kind + "' path='" + path + "'/></backend></tpm>"
		definition := strings.Replace(smallDomain, "</devices>", tpm+"</devices>", 1)
		source := repository(t, nil, entry{region.Path("vda", 0), firstRegion}, entry{region.Path("vda", 2), "yz"},
			entry{manifest.DomainPath, definition}, entry{"meta/tpm/x", "tpm-data"})
		directory := filepath.Join(t.TempDir(), "machine")

		restored, err := recovery.Machine(t.Context(), source, rawMachine(directory))
		if err != nil {
			t.Fatal(err)
		}

		for name, want := range map[string]fs.FileMode{restored.TPM: 0o711, filepath.Join(restored.TPM, "x"): 0o600} {
			info, statErr := os.Stat(name)
			if statErr != nil {
				t.Fatal(statErr)
			}

			if info.Mode().Perm() != want {
				t.Errorf("source %s: %s has mode %o, want %o", kind, name, info.Mode().Perm(), want)
			}
		}
	}
}

func TestDiagnose(t *testing.T) {
	t.Parallel()
	source := repository(t, nil)
	source.files = []restic.File{
		{Path: "/" + manifest.DomainPath, Size: 1, ModTime: time.Time{}},
		{Path: "/" + region.Path("vda", 0), Size: 3, ModTime: time.Time{}},
	}

	report, err := recovery.Diagnose(t.Context(), source, "snapshot")
	if err != nil {
		t.Fatal(err)
	}

	disk := report.Disks["vda"]
	if report.Problem == nil || disk.Missing != 1 || disk.Invalid != 1 || disk.Recoverable {
		t.Errorf("wrong diagnosis: %+v, %v", disk, report.Problem)
	}

	source.files = append(source.files, source.files[1])

	_, err = recovery.Diagnose(t.Context(), source, "snapshot")
	if err == nil {
		t.Error("accepted a duplicate region")
	}
}

func TestDiagnoseInterleavedDisks(t *testing.T) {
	t.Parallel()

	source := repository(t, nil)

	description, err := manifest.Decode(source.manifest)
	if err != nil {
		t.Fatal(err)
	}

	second := manifest.NewDisk("vdb", region.Layout{DiskSize: 4, RegionSize: 4}, region.Set{0: {}})
	description.Disks = append(description.Disks, second)

	source.manifest, err = description.Encode()
	if err != nil {
		t.Fatal(err)
	}

	source.files = []restic.File{
		{Path: region.Path("vda", 2), Size: 2, ModTime: time.Time{}},
		{Path: "/" + region.Path("vdb", 0), Size: 3, ModTime: time.Time{}},
		{Path: manifest.DomainPath, Size: 1, ModTime: time.Time{}},
		{Path: region.Path("vda", 0), Size: 4, ModTime: time.Time{}},
	}

	report, err := recovery.Diagnose(t.Context(), source, "snapshot")
	if err != nil {
		t.Fatal(err)
	}

	if !report.Disks["vda"].Recoverable || report.Disks["vdb"].Invalid != 1 ||
		report.Problem == nil || !strings.Contains(report.Problem.Error(), source.files[1].Path) {
		t.Errorf("disks = %+v, problem = %v", report.Disks, report.Problem)
	}
}

type noDisksRepository struct{ fakeRepository }

func (r noDisksRepository) Dump(ctx context.Context, snapshotID, path string, output io.Writer) error {
	if strings.HasPrefix(path, "/"+region.Root) {
		return errDump
	}

	return r.fakeRepository.Dump(ctx, snapshotID, path, output)
}

func TestMetadata(t *testing.T) {
	t.Parallel()

	source := noDisksRepository{
		repository(
			t,
			nil,
			entry{manifest.DomainPath, smallDomain},
			entry{manifest.Path, `{"version":2}`},
			entry{manifest.FirmwarePath, "nvram-data"},
			entry{manifest.TPMPath + "/tpm2/state", "tpm-secret"},
		),
	}
	directory := filepath.Join(t.TempDir(), "meta")

	request := rawMachine(directory)
	request.Format = recovery.FormatQCOW2
	request.Name = "clone"

	restored, err := recovery.Metadata(t.Context(), source, request)
	if err != nil {
		t.Fatalf("Metadata failed: %v", err)
	}

	if !strings.Contains(restored.Definition, "<name>clone</name>") ||
		!strings.Contains(restored.Definition, "vda.qcow2") {
		t.Errorf("adapted definition = %s", restored.Definition)
	}

	for _, name := range []string{
		manifest.DomainFile, "domain.original.xml", "manifest.json", manifest.FirmwareFile, "tpm/tpm2/state",
	} {
		_, statErr := os.Stat(filepath.Join(directory, name))
		if statErr != nil {
			t.Errorf("missing restored metadata %s: %v", name, statErr)
		}
	}

	_, statErr := os.Stat(filepath.Join(directory, "vda.qcow2"))
	if !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("disk image should not be created: %v", statErr)
	}
}

func TestEstimate(t *testing.T) {
	t.Parallel()

	const firstDisk = "sda"

	description := manifest.Manifest{
		Version:     manifest.Version,
		Created:     time.Unix(0, 0),
		LastFrozen:  time.Time{},
		WholeRead:   time.Time{},
		Domain:      "web",
		Checkpoint:  "virtkeep-1",
		Consistency: manifest.CrashConsistent,
		DomainUUID:  uuid.New(),
		Run:         uuid.New(),
		Full:        true,
		Omitted:     nil,
		Disks: []manifest.Disk{
			// 3 regions (10+10+5=25 bytes), regions 0 and 2 present (region 1 absent) -> 15 bytes present.
			manifest.NewDisk(firstDisk, region.Layout{DiskSize: 25, RegionSize: 10}, region.Set{0: {}, 2: {}}),
			// 2 regions (10+10=20 bytes), both present -> 20 bytes present.
			manifest.NewDisk("sdb", region.Layout{DiskSize: 20, RegionSize: 10}, region.Set{0: {}, 1: {}}),
		},
	}

	rawAll, err := recovery.Estimate(description, nil, recovery.FormatRaw)
	if err != nil || !slices.Equal(rawAll.Disks, []string{firstDisk, "sdb"}) ||
		rawAll.VirtualBytes != 45 || rawAll.DataBytes != 35 || rawAll.PeakBytes != 35 {
		t.Errorf("raw all = %+v, %v", rawAll, err)
	}

	qcow2All, err := recovery.Estimate(description, nil, recovery.FormatQCOW2)
	if err != nil || qcow2All.DataBytes != 35 || qcow2All.PeakBytes != 55 {
		t.Errorf("qcow2 all = %+v, %v", qcow2All, err)
	}

	single, err := recovery.Estimate(description, []string{firstDisk}, recovery.FormatQCOW2)
	if err != nil || !slices.Equal(single.Disks, []string{firstDisk}) ||
		single.VirtualBytes != 25 || single.DataBytes != 15 || single.PeakBytes != 30 {
		t.Errorf("single qcow2 = %+v, %v", single, err)
	}

	_, err = recovery.Estimate(description, []string{"sdc"}, recovery.FormatRaw)
	if err == nil {
		t.Error("expected error for unknown disk")
	}
}
