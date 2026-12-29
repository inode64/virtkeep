package main

import (
	"context"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/manifest"
)

type snapshotDetail struct {
	Result      string               `json:"result"`
	LastFrozen  time.Time            `json:"last_frozen,omitzero"`
	Created     time.Time            `json:"created"`
	Snapshot    string               `json:"snapshot"`
	Machine     string               `json:"machine"`
	Consistency manifest.Consistency `json:"consistency"`
	Disks       []diskDetail         `json:"disks"`
	Omitted     []string             `json:"omitted"`
}

type diskDetail struct {
	RegionsRead *uint64 `json:"regions_read,omitzero"`
	Name        string  `json:"name"`
	Size        uint64  `json:"size"`
	RegionSize  uint64  `json:"region_size"`
	Present     uint64  `json:"present"`
}

func (s *settings) inspect(ctx context.Context, snapshot string) (snapshotDetail, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, repositoryLimit, errNoAnswer)
	defer cancel()

	points, err := s.points(ctx)
	if err != nil {
		return snapshotDetail{}, err
	}

	point, err := catalog.FindSnapshot(points, snapshot)
	if err != nil {
		return snapshotDetail{}, err
	}

	description, err := manifest.Read(ctx, openUnlocked(s.Restic), point.Snapshot)
	if err != nil {
		return snapshotDetail{}, errors.Join(context.Cause(ctx), err)
	}

	detail := snapshotDetail{
		LastFrozen: description.LastFrozen, Result: point.Result,
		Created: description.Created, Snapshot: point.Snapshot, Machine: description.Domain,
		Consistency: description.Consistency, Omitted: description.Omitted,
		Disks: make([]diskDetail, 0, len(description.Disks)),
	}
	for _, disk := range description.Disks {
		detail.Disks = append(detail.Disks, diskDetail{
			RegionsRead: disk.RegionsRead,
			Name:        disk.Name, Size: disk.Size, RegionSize: disk.RegionSize, Present: disk.Present(),
		})
	}

	return detail, nil
}

func inspectCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings("inspect", stderr)
	values.addSecondary()
	asJSON := values.addJSON()

	err := values.parseExactly(1, arguments)
	if err != nil {
		return err
	}

	detail, err := values.inspect(ctx, values.flags.Arg(0))
	if err != nil {
		return err
	}

	if *asJSON {
		return writeJSON(stdout, detail)
	}

	err = write(
		stdout,
		"%s  %q  %s  %s  result=%s\n",
		detail.Snapshot,
		detail.Machine,
		formatTime(detail.Created),
		detail.Consistency,
		detail.Result,
	)
	if err != nil {
		return err
	}

	if !detail.LastFrozen.IsZero() {
		err = write(stdout, "Last successful freeze %s\n", formatTime(detail.LastFrozen))
		if err != nil {
			return err
		}
	}

	table := newTable(stdout, "DISK", "SIZE", "REGION SIZE", "PRESENT", "REGIONS READ")

	for _, disk := range detail.Disks {
		read := noValue
		if disk.RegionsRead != nil {
			read = strconv.FormatUint(*disk.RegionsRead, 10)
		}

		table.row(disk.Name, config.Size(disk.Size), config.Size(disk.RegionSize), disk.Present, read)
	}

	err = table.flush()
	for _, part := range detail.Omitted {
		err = errors.Join(err, write(stdout, "Omitted %q\n", part))
	}

	return err
}
