//go:build integration

package integration_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"uuid"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/region"
	"github.com/inode64/virtkeep/internal/restic"
)

const (
	salvageFlag    = "-allow-incomplete"
	salvageKey     = "allow_incomplete"
	goodDisk       = "vda"
	badDisk        = "vdb"
	diskOption     = "-disk"
	salvageRestore = "restore"
)

// Build the damaged input before handing it to Restic. The repository itself stays consistent.
func (l *lab) salvageSnapshot(moment time.Time, first, second []byte) string {
	t := l.t
	t.Helper()

	directory := t.TempDir()
	write := func(path string, data []byte) {
		t.Helper()

		target := filepath.Join(directory, restic.Root, path)
		check(t, os.MkdirAll(filepath.Dir(target), 0o700))
		check(t, os.WriteFile(target, data, 0o600))
	}

	var description manifest.Manifest

	description.Version, description.Full, description.Created = manifest.Version, true, moment
	description.DomainUUID, description.Domain, description.Run = l.domain().UUID, l.name, uuid.New()
	description.Consistency = manifest.CrashConsistent
	layout := region.Layout{DiskSize: block, RegionSize: block}

	for _, disk := range []string{goodDisk, badDisk} {
		description.Disks = append(description.Disks, manifest.NewDisk(disk, layout, region.Set{0: {}}))
	}

	data, err := description.Encode()
	check(t, err)
	write(manifest.Path, data)
	write(manifest.DomainPath, readFile(t, filepath.Join(l.directory, manifest.DomainFile)))
	write(region.Path(goodDisk, 0), first)

	if second != nil {
		write(region.Path(badDisk, 0), second)
	}

	summary, err := l.repository.Backup(t.Context(), restic.BackupRequest{
		Directory: directory, Time: moment, Host: "rescue", Parent: "",
		Tags: []string{
			catalog.ProductTag, restic.Tag(catalog.DomainTag, description.DomainUUID.String()),
			restic.Tag(catalog.NameTag, l.name), restic.Tag(catalog.RunTag, description.Run.String()), "files=4",
		},
	})
	check(t, err)

	return summary.SnapshotID
}

func TestSalvage(t *testing.T) {
	t.Parallel()
	machine := newLab(t)
	file := machine.localConfig()
	root := filepath.Join(t.TempDir(), "rescue")
	check(t, os.Mkdir(root, 0o700))
	client := machine.assistant(file, root)
	start := time.Now().Add(-time.Hour)
	oldData, newData := bytes.Repeat([]byte{firstLetter}, block), bytes.Repeat([]byte{secondLetter}, block)
	complete := machine.salvageSnapshot(start, oldData, newData)
	broken := machine.salvageSnapshot(start.Add(time.Minute), newData, nil)

	answer := client.call(t, salvageRestore, map[string]any{
		machineKey: machine.name, "latest": true, disksKey: []string{goodDisk}, destinationKey: "old.raw",
	})
	if !strings.Contains(answer, complete) || !strings.Contains(answer, broken) ||
		!strings.Contains(
			answer,
			`"warnings":["skipped`,
		) || !bytes.Equal(readFile(t, filepath.Join(root, "old.raw")), oldData) {
		t.Fatalf("silent or wrong fallback: %s", answer)
	}

	answer = client.call(t, "inspect_snapshot", map[string]any{snapshotKey: broken, salvageKey: true})
	if !strings.Contains(answer, `"missing_files":1`) || !strings.Contains(answer, `"missing_regions":1`) {
		t.Fatalf("missing diagnosis: %s", answer)
	}

	machine.rejectSalvage(file, broken)
	machine.mountDamaged(file, broken, newData)

	answer = client.call(t, salvageRestore, map[string]any{
		snapshotKey: broken[:8], salvageKey: true, disksKey: []string{goodDisk}, destinationKey: "new.raw",
	})
	if !strings.Contains(answer, `"warnings":["salvage`) ||
		!bytes.Equal(readFile(t, filepath.Join(root, "new.raw")), newData) {
		t.Fatalf("wrong salvage: %s", answer)
	}

	// The catalog sees the right number of files. A short region must still stop automatic recovery.
	short := machine.salvageSnapshot(start.Add(2*time.Minute), newData, oldData[:1])
	target := filepath.Join(root, "wrong.raw")

	request := machine.process(program(), salvageRestore, configFlag, file, "-latest", diskOption,
		goodDisk, machine.name, target)

	output, err := request.CombinedOutput()
	if err == nil || !bytes.Contains(output, []byte(short)) {
		t.Fatalf("did not stop at the damaged snapshot: %s", output)
	}

	_, err = os.Stat(target)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected destination after preflight: %v", err)
	}

	machine.mountDamaged(file, short, newData)
}

func (l *lab) rejectSalvage(file, snapshot string) {
	t := l.t
	t.Helper()
	target := filepath.Join(t.TempDir(), "refused")

	for _, options := range [][]string{
		{diskOption, goodDisk, snapshot},
		{salvageFlag, snapshot},
		{salvageFlag, "-define", diskOption, goodDisk, snapshot},
		{salvageFlag, diskOption, badDisk, snapshot},
		{salvageFlag, diskOption, goodDisk, diskOption, badDisk, snapshot},
		{salvageFlag, diskOption, goodDisk, l.name},
		{salvageFlag, diskOption, goodDisk, "-latest", snapshot},
	} {
		args := append([]string{salvageRestore, configFlag, file}, options...)
		if l.process(program(), append(args, target)...).Run() == nil {
			t.Errorf("accepted %v", options)
		}

		_, err := os.Stat(target)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected destination for %v: %v", options, err)
		}
	}
}

func (l *lab) mountDamaged(file, snapshot string, expected []byte) {
	t := l.t
	t.Helper()
	directory := t.TempDir()
	args := []string{"mount", configFlag, file, "-limit", "2m", "-raw"}

	output, err := l.process(program(), append(args, salvageFlag, snapshot, directory)...).CombinedOutput()
	if err != nil {
		t.Fatalf("cannot mount: %v: %s", err, output)
	}
	defer l.command(program(), "unmount", directory)

	if !bytes.Contains(output, []byte("WARNING: salvage")) ||
		!bytes.Equal(readFile(t, filepath.Join(directory, "vda.raw")), expected) {
		t.Fatalf("wrong mount or missing warning: %s", output)
	}

	_, err = fs.ReadFile(os.DirFS(directory), "vdb.raw")
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("read a damaged region without EIO: %v", err)
	}
}

func TestSalvageRetention(t *testing.T) {
	t.Parallel()
	machine := newLab(t)
	now := time.Now()
	data := bytes.Repeat([]byte{firstLetter}, block)
	complete := machine.salvageSnapshot(now.Add(-72*time.Hour), data, data)
	expired := machine.salvageSnapshot(now.Add(-48*time.Hour), data, nil)
	recent := machine.salvageSnapshot(now.Add(-time.Hour), data, nil)

	file := machine.localConfig()
	check(t, os.WriteFile(file, []byte("retention: {last: 1, keep_incomplete: 24h}\n"), 0o600))

	preview := machine.command(program(), "consolidate", configFlag, file, "-dry-run")
	if !strings.Contains(preview, expired) || strings.Contains(preview, recent) || strings.Contains(preview, complete) {
		t.Fatalf("unexpected deletion plan: %s", preview)
	}

	removed := machine.command(program(), "consolidate", configFlag, file, "-prune=false")
	if removed != preview {
		t.Fatalf("deleted %q, planned %q", removed, preview)
	}

	kept := machine.commandList[catalog.Point](program(), "snapshots", configFlag, file, "-json")
	if len(kept) != 2 || kept[0].Snapshot != complete || kept[1].Snapshot != recent {
		t.Fatalf("unexpected remaining points: %v", kept)
	}
}
