package job

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/inode64/virtkeep/internal/regionfs"
)

func TestStages(t *testing.T) {
	t.Parallel()

	const huge = 1 << 62

	cases := map[string]struct {
		err     error
		mode    Staging
		limit   uint64
		reserve uint64
		copying uint64
		want    bool
	}{
		"never":             {nil, StagingNever, 100, 0, 0, false},
		"fits":              {nil, StagingAuto, 100, 0, 0, true},
		"over the limit":    {nil, StagingAuto, 99, 0, 0, false},
		"no space":          {nil, StagingAuto, 100, huge, 0, false},
		"overflow":          {ErrSpace, StagingAlways, 100, math.MaxUint64, 1, false},
		"space for another": {nil, StagingAuto, 100, 0, huge, false},
		"always":            {nil, StagingAlways, 0, 0, 0, true},
		"always, no space":  {ErrSpace, StagingAlways, 0, huge, 0, false},
		"no mode, no limit": {nil, "", 0, 0, 0, false},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			backup, _ := testBackup(nil, nil)
			backup.Staging, backup.StagingLimit, backup.ScratchReserve = test.mode, test.limit, test.reserve

			backup.Slots.copying = test.copying

			target := backup.stagingFile(t.TempDir())

			got, err := backup.reserve(t.Context(), &target, 100)
			if got != test.want || !errors.Is(err, test.err) {
				t.Errorf("staged = %v, error = %v", got, err)
			}

			if reserved := backup.Slots.copying - test.copying; (reserved == 100) != test.want {
				t.Errorf("reserved %d bytes", reserved)
			}
		})
	}
}

// content returns a file that counts how many times the machine is read.
func content(name, data string, reads *int) regionfs.File {
	file := regionfs.File{Name: name, Size: uint64(len(data)), Content: nil, Staged: nil, ModTime: time.Unix(0, 0)}
	if reads != nil {
		file.Content = func() ([]byte, error) {
			*reads++

			return []byte(data), nil
		}
	}

	return file
}

func TestStage(t *testing.T) {
	t.Parallel()

	backup, _ := testBackup(nil, nil)
	backup.Staging = StagingAlways

	reads := 0
	tree := plan{
		cache:    backup.stagingFile(t.TempDir()),
		read:     2,
		changed:  0,
		disks:    nil,
		clean:    nil,
		appeared: nil,
		files: []regionfs.File{
			content("changed", "first", &reads), content("kept", "ignored", nil), content("last", "second!", &reads),
		},
	}

	staged, err := backup.stage(t.Context(), &tree)
	if err != nil || !staged || tree.cache.file == nil {
		t.Fatalf("staging failed: %v", err)
	}

	for index, want := range map[int]string{0: "first", 2: "second!"} {
		// Restic can read a file more than once.
		for range 2 {
			got := make([]byte, len(want))

			_, readErr := tree.files[index].Staged.ReadAt(got, 0)
			if readErr != nil || string(got) != want {
				t.Errorf("file %d = %q, %v, want %q", index, got, readErr, want)
			}
		}
	}

	if size := tree.size(); size != uint64(len("first")+len("second!")) {
		t.Errorf("the size after the copy is %d", size)
	}

	if tree.files[1].Content != nil || tree.files[1].Staged != nil || reads != 2 {
		t.Errorf("the machine was read %d times, or an unchanged file became readable", reads)
	}

	err = tree.cache.file.Close()
	if err != nil {
		t.Error(err)
	}
}

func TestStageStops(t *testing.T) {
	t.Parallel()

	backup, _ := testBackup(nil, nil)
	backup.Staging = StagingAlways

	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errFake)

	reads := 0

	_, err := backup.stage(ctx, &plan{
		cache: backup.stagingFile(t.TempDir()),
		clean: nil, appeared: nil,
		read: 1, changed: 0, disks: nil, files: []regionfs.File{content("changed", "x", &reads)},
	})
	if !errors.Is(err, errFake) || reads != 0 {
		t.Errorf("error = %v after %d reads", err, reads)
	}
}

func TestComparisonSharesStaging(t *testing.T) {
	t.Parallel()

	backup, _ := testBackup(nil, nil)
	backup.Staging = StagingAlways

	var tree plan

	tree.cache = backup.stagingFile(t.TempDir())
	reads := 0
	tree.files = []regionfs.File{content("unexpected", "first", &reads), content("changed", "next", &reads)}
	backup.Slots.copying = math.MaxUint64

	_, err := tree.checkRegion(&tree.files[0], true, false)
	if !errors.Is(err, ErrSpace) || tree.cache.file != nil {
		t.Fatalf("comparison ignored another backup's reservation: %v", err)
	}

	backup.Slots.copying = 0

	_, err = tree.checkRegion(&tree.files[0], true, false)
	if err != nil || tree.cache.file == nil {
		t.Fatalf("cache the new region: %v", err)
	}

	file := tree.cache.file

	staged, err := backup.stage(t.Context(), &tree)
	if err != nil || !staged || file != tree.cache.file || reads != 3 || backup.Slots.copying != 0 {
		t.Fatalf("staging reused the cache: %t, %d reads, %v", file == tree.cache.file, reads, err)
	}

	buffer := make([]byte, 9)
	_, err = file.ReadAt(buffer, 0)
	err = errors.Join(err, file.Close())

	if err != nil || string(buffer) != "firstnext" {
		t.Errorf("shared file: %q, %v", buffer, err)
	}
}
