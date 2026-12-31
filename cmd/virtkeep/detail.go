package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/inode64/virtkeep/internal/catalog"
	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/recovery"
)

const allowIncompleteOption = "allow-incomplete"

var errIdentity = errors.New("the manifest does not match the snapshot machine and run")

type diagnosis struct {
	Problem  string `json:"problem,omitzero"`
	Expected int    `json:"expected_files,omitzero"`
	Stored   int    `json:"stored_files"`
	Missing  int    `json:"missing_files,omitzero"`
}

type snapshotDetail struct {
	Diagnosis   *diagnosis           `json:"diagnosis,omitzero"`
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
	Health      *recovery.DiskHealth `json:"health,omitzero"`
	RegionsRead *uint64              `json:"regions_read,omitzero"`
	Name        string               `json:"name"`
	Size        uint64               `json:"size"`
	RegionSize  uint64               `json:"region_size"`
	Present     uint64               `json:"present"`
}

func checkIdentity(point catalog.Point, description manifest.Manifest) error {
	if description.DomainUUID.String() != point.UUID || description.Run.String() != point.Run {
		return errIdentity
	}

	return nil
}

func assess(ctx context.Context, repository recovery.Listing, point catalog.Point) (recovery.Assessment, error) {
	report, err := recovery.Diagnose(ctx, repository, point.Snapshot)
	if err != nil {
		return recovery.Assessment{}, err
	}

	err = checkIdentity(point, report.Manifest)
	if err != nil {
		return recovery.Assessment{}, err
	}

	switch {
	case point.ExpectedFiles == 0:
		report.Problem = errors.Join(report.Problem, errUnknownCount)
	case len(report.Files) != point.ExpectedFiles:
		report.Problem = errors.Join(report.Problem, fmt.Errorf("%w: expected %d files, found %d",
			errFileCount, point.ExpectedFiles, len(report.Files)))
	}

	return report, nil
}

var (
	errFileCount    = errors.New("snapshot file count mismatch")
	errUnknownCount = errors.New("the expected file count is unknown")
)

func (s *settings) inspect(ctx context.Context, snapshot string, allowIncomplete bool) (snapshotDetail, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, repositoryLimit, errNoAnswer)
	defer cancel()

	defer s.release()

	points, err := s.points(ctx)
	if err != nil {
		return snapshotDetail{}, err
	}

	find := catalog.FindSnapshot
	if allowIncomplete {
		find = catalog.LookupSnapshot
	}

	point, err := find(points, snapshot)
	if err != nil {
		return snapshotDetail{}, err
	}

	if !snapshotID(point.Snapshot) {
		return snapshotDetail{}, errReferenceID
	}

	if allowIncomplete {
		return s.diagnose(ctx, point)
	}

	description, err := manifest.Read(ctx, openUnlocked(s.Restic), point.Snapshot)
	if err != nil {
		return snapshotDetail{}, errors.Join(context.Cause(ctx), err)
	}

	err = checkIdentity(point, description)
	if err != nil {
		return snapshotDetail{}, err
	}

	return describe(point, description), nil
}

func (s *settings) diagnose(ctx context.Context, point catalog.Point) (snapshotDetail, error) {
	report, err := assess(ctx, openUnlocked(s.Restic), point)
	if err != nil {
		return snapshotDetail{}, errors.Join(context.Cause(ctx), err)
	}

	detail := describe(point, report.Manifest)

	detail.Diagnosis = &diagnosis{
		Expected: point.ExpectedFiles, Stored: len(report.Files),
		Missing: max(0, point.ExpectedFiles-len(report.Files)), Problem: "",
	}
	if report.Problem != nil {
		detail.Diagnosis.Problem = report.Problem.Error()
		if point.Complete {
			detail.Result = catalog.ResultFailed
		}
	}

	for index, disk := range detail.Disks {
		detail.Disks[index].Health = new(report.Disks[disk.Name])
	}

	return detail, nil
}

func describe(point catalog.Point, description manifest.Manifest) snapshotDetail {
	detail := snapshotDetail{
		Diagnosis:  nil,
		LastFrozen: description.LastFrozen, Result: point.Result,
		Created: description.Created, Snapshot: point.Snapshot, Machine: description.Domain,
		Consistency: description.Consistency, Omitted: description.Omitted,
		Disks: make([]diskDetail, 0, len(description.Disks)),
	}
	for _, disk := range description.Disks {
		detail.Disks = append(detail.Disks, diskDetail{
			Health: nil, RegionsRead: disk.RegionsRead,
			Name: disk.Name, Size: disk.Size, RegionSize: disk.RegionSize, Present: disk.Present(),
		})
	}

	return detail
}

func inspectCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(inspectName, stderr)
	values.addSecondary()
	asJSON := values.addJSON()
	allow := values.flags.Bool(
		allowIncompleteOption,
		false,
		"diagnose missing files and regions, including incomplete snapshots",
	)

	err := values.parseExactly(1, arguments)
	if err != nil {
		return err
	}

	detail, err := values.inspect(ctx, values.flags.Arg(0), *allow)
	if err != nil {
		return err
	}

	if *asJSON {
		return writeJSON(stdout, detail)
	}

	return detail.print(stdout)
}

func (detail snapshotDetail) print(stdout io.Writer) error {
	err := write(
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

	if err == nil && detail.Diagnosis != nil {
		return detail.printDiagnosis(stdout)
	}

	return err
}

func (detail snapshotDetail) printDiagnosis(output io.Writer) error {
	info := detail.Diagnosis

	expected, missing := noValue, noValue
	if info.Expected > 0 {
		expected, missing = strconv.Itoa(info.Expected), strconv.Itoa(info.Missing)
	}

	err := write(output, "Expected files: %s  Stored files: %d  Missing files: %s\n", expected, info.Stored, missing)
	if info.Problem != "" {
		err = errors.Join(err, write(output, "WARNING: %s\n", info.Problem))
	}

	table := newTable(output, "DISK", "MISSING REGIONS", "INVALID REGIONS", "RECOVERABLE")

	for _, disk := range detail.Disks {
		health := disk.Health
		table.row(disk.Name, health.Missing, health.Invalid, health.Recoverable)
	}

	return errors.Join(err, table.flush())
}
