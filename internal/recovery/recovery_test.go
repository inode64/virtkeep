package recovery_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/recovery"
	"github.com/inode64/virtkeep/internal/region"
)

var errDump = errors.New("dump failed")

type entry struct {
	name string
	data string
}

type fakeRepository struct {
	err      error
	manifest []byte
	entries  []entry
}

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
		WholeRead:   time.Time{},
		Consistency: manifest.CrashConsistent,
		Created:     time.Unix(0, 0), Domain: "vm", Checkpoint: "", Version: manifest.Version,
		Omitted: nil, Disks: []manifest.Disk{manifest.NewDisk("vda", layout, region.Set{0: {}, 2: {}})},
		Run: uuid.New(), DomainUUID: uuid.New(), Full: true,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}

	return fakeRepository{err: dumpErr, manifest: data, entries: entries}
}

const (
	firstRegion = "abcd"
	smallDomain = "<domain><devices><disk device='disk'><target dev='vda'/></disk></devices></domain>"
)

func rawDisk(destination string) recovery.DiskRequest {
	return recovery.DiskRequest{
		Snapshot: "snapshot", Disk: "vda", Destination: destination, Format: recovery.FormatRaw,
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
