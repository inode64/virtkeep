package job

import (
	"context"
	"errors"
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

			got, err := backup.reserve(t.TempDir(), 100)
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
	space := &workspace{path: t.TempDir(), lock: nil}
	tree := plan{cache: comparisonCache{}, read: 2, disks: nil, clean: nil, appeared: nil, files: []regionfs.File{
		content("changed", "first", &reads), content("kept", "ignored", nil), content("last", "second!", &reads),
	}}

	file, err := backup.stage(t.Context(), space, tree)
	if err != nil {
		t.Fatal(err)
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

	if tree.files[1].Content != nil || tree.files[1].Staged != nil || reads != 2 {
		t.Errorf("the machine was read %d times, or an unchanged file became readable", reads)
	}

	err = file.Close()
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
	space := &workspace{path: t.TempDir(), lock: nil}

	_, err := backup.stage(ctx, space, plan{
		cache: comparisonCache{},
		clean: nil, appeared: nil,
		read: 1, disks: nil, files: []regionfs.File{content("changed", "x", &reads)},
	})
	if !errors.Is(err, errFake) || reads != 0 {
		t.Errorf("error = %v after %d reads", err, reads)
	}
}
