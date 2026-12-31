package recovery

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/inode64/virtkeep/internal/manifest"
	"github.com/inode64/virtkeep/internal/region"
	"github.com/inode64/virtkeep/internal/restic"
	"github.com/inode64/virtkeep/internal/workdir"
)

var errSpace = errors.New("there is not enough free space")

// trialMachine is the machine that is being restored, inside the directory of the trials.
const trialMachine = "machine"

// Listing also knows which files a snapshot has.
type Listing interface {
	Repository

	Files(ctx context.Context, snapshotID string) ([]restic.File, error)
}

// Inspect proves that a snapshot has exactly the regions that its manifest announces, without reading them. It gets the
// files and the manifest at the same time, because opening the repository takes longer than reading them.
func Inspect(
	ctx context.Context, repository Listing, snapshotID string,
) ([]restic.File, manifest.Manifest, error) {
	report, err := Diagnose(ctx, repository, snapshotID)
	if err != nil || report.Problem != nil {
		return nil, manifest.Manifest{}, errors.Join(err, report.Problem)
	}

	return report.Files, report.Manifest, nil
}

// Assessment separates damage that allows individual files to be salvaged from
// invalid paths or an unreadable manifest, which must stop every recovery.
type Assessment struct {
	Problem  error
	Disks    map[string]DiskHealth
	Files    []restic.File
	Manifest manifest.Manifest
}

// DiskHealth counts expected regions missing from the tree or stored at the wrong size.
type DiskHealth struct {
	Missing     uint64 `json:"missing_regions"`
	Invalid     uint64 `json:"invalid_regions"`
	Recoverable bool   `json:"recoverable"`
}

// Diagnose reads only the manifest and the file listing. An error is fatal even in salvage mode.
func Diagnose(ctx context.Context, repository Listing, snapshotID string) (Assessment, error) {
	var (
		wait     sync.WaitGroup
		files    []restic.File
		filesErr error
	)

	wait.Go(func() { files, filesErr = repository.Files(ctx, snapshotID) })

	description, err := manifest.Read(ctx, repository, snapshotID)

	wait.Wait()

	if filesErr != nil {
		err = errors.Join(fmt.Errorf("list the files: %w", filesErr), err)
	}

	if err != nil {
		return Assessment{}, err
	}

	report := Assessment{Files: files, Manifest: description, Disks: make(map[string]DiskHealth), Problem: nil}

	err = report.check()
	if err != nil {
		return Assessment{}, err
	}

	return report, nil
}

// Keep the parsed region number and refer back to the original listing for its path and size.
type listedRegion struct {
	file  int
	index uint64
}

func (report *Assessment) check() error {
	stored := make(map[string][]listedRegion)
	definition := false

	for offset, file := range report.Files {
		path := strings.TrimPrefix(file.Path, "/")
		if path == manifest.DomainPath && file.Size > 0 {
			definition = true
		}

		if !strings.HasPrefix(path, region.Root+"/") {
			continue
		}

		name, index, err := region.ParsePath(file.Path)
		if err != nil {
			return fmt.Errorf("%w: %w", errContent, err)
		}

		stored[name] = append(stored[name], listedRegion{file: offset, index: index})
	}

	for _, disk := range report.Manifest.Disks {
		err := report.inspectDisk(disk, stored[disk.Name])
		if err != nil {
			return err
		}

		delete(stored, disk.Name)
	}

	for name := range stored {
		return fmt.Errorf("%w: unexpected disk %s", errContent, name)
	}

	if !definition {
		report.Problem = errors.Join(
			report.Problem,
			fmt.Errorf("%w: missing or empty %s", errContent, manifest.DomainPath),
		)
	}

	return nil
}

func (report *Assessment) inspectDisk(disk manifest.Disk, regions []listedRegion) error {
	found := make(region.Set, len(regions))

	var health DiskHealth

	for _, entry := range regions {
		file := report.Files[entry.file]
		if !expectedRegion(entry.index, disk, found) {
			return unexpectedFile(file.Path)
		}

		if file.Size != disk.Layout().Length(entry.index) {
			if health.Invalid == 0 {
				report.Problem = errors.Join(report.Problem, wrongSize(file.Path, file.Size))
			}

			health.Invalid++
		}

		found[entry.index] = struct{}{}
	}

	err := requireAll(disk, found)
	if err != nil {
		report.Problem = errors.Join(report.Problem, err)
		health.Missing = disk.Present() - uint64(len(found))
	}

	health.Recoverable = health.Missing == 0 && health.Invalid == 0
	report.Disks[disk.Name] = health

	return nil
}

// EstimateResult summarizes the space needed to restore selected disks from a snapshot manifest.
type EstimateResult struct {
	Disks        []string
	VirtualBytes uint64
	DataBytes    uint64
	PeakBytes    uint64
}

// Estimate computes the virtual size, non-sparse data size and peak temporary space for the selected disks.
// For qcow2, each disk is written as a temporary sparse raw file and converted in turn, so peak usage includes
// the largest single disk alongside the final images.
func Estimate(description manifest.Manifest, disks []string, format string) (EstimateResult, error) {
	selected, err := selectDisks(description, disks)
	if err != nil {
		return EstimateResult{}, err
	}

	names := make([]string, 0, len(selected))

	var virtualBytes, dataBytes, largestDisk uint64

	for _, disk := range selected {
		if disk.Size > math.MaxUint64-virtualBytes {
			return EstimateResult{}, fmt.Errorf("%w: the virtual size of the disks overflows", errSpace)
		}

		virtualBytes += disk.Size

		length := diskDataBytes(disk)
		if length > math.MaxUint64-dataBytes {
			return EstimateResult{}, fmt.Errorf("%w: the total size of the disks overflows", errSpace)
		}

		dataBytes += length
		largestDisk = max(largestDisk, length)

		names = append(names, disk.Name)
	}

	peakBytes := dataBytes
	if format == FormatQCOW2 {
		if largestDisk > math.MaxUint64-peakBytes {
			return EstimateResult{}, fmt.Errorf("%w: the peak restore size overflows", errSpace)
		}

		peakBytes += largestDisk
	}

	return EstimateResult{
		Disks:        names,
		VirtualBytes: virtualBytes,
		DataBytes:    dataBytes,
		PeakBytes:    peakBytes,
	}, nil
}

func diskDataBytes(disk manifest.Disk) uint64 {
	length := disk.Present() * disk.RegionSize

	// A disk without size has no last region.
	count := disk.Layout().Count()
	if count != 0 && !disk.IsAbsent(count-1) {
		length -= disk.RegionSize - disk.Layout().Length(count-1)
	}

	return length
}

// Trial restores a machine to a directory that only exists meanwhile, and returns how many bytes of disks it wrote. The
// reserve is the free space that has to remain there.
func Trial(ctx context.Context, repository Repository, snapshotID, base string, reserve uint64) (uint64, error) {
	description, err := manifest.Read(ctx, repository, snapshotID)
	if err != nil {
		return 0, err
	}

	estimate, err := Estimate(description, nil, FormatRaw)
	if err != nil {
		return 0, err
	}

	size := estimate.DataBytes

	err = workdir.Create(base)
	if err != nil {
		return 0, fmt.Errorf("prepare the trial: %w", err)
	}

	directory, err := openTrial(filepath.Join(base, "trial"))
	if err != nil {
		return 0, err
	}

	err = requireSpace(directory.Name(), size, reserve)
	if err != nil {
		return 0, errors.Join(err, closeTrial(directory))
	}

	_, err = Machine(ctx, repository, MachineRequest{
		Snapshot: snapshotID, Directory: filepath.Join(directory.Name(), trialMachine), Format: FormatRaw, Name: "",
	})

	return size, errors.Join(err, closeTrial(directory))
}

func requireSpace(directory string, size, reserve uint64) error {
	free, err := workdir.Free(directory)
	if err != nil {
		return fmt.Errorf("prepare the trial: %w", err)
	}

	if free < reserve || free-reserve < size {
		return fmt.Errorf("%w: the disks need %d bytes and there are %d in %s, with %d reserved",
			errSpace, size, free, directory, reserve)
	}

	return nil
}

// openTrial creates the directory, or empties the one of a trial that was killed.
func openTrial(path string) (*os.File, error) {
	err := os.MkdirAll(path, privateMode)
	if err != nil {
		return nil, fmt.Errorf("create the directory of the trial: %w", err)
	}

	directory, err := os.Open(path) //nolint:gosec // The administrator chooses the directory.
	if err != nil {
		return nil, fmt.Errorf("open the directory of the trial: %w", err)
	}

	err = workdir.Lock(directory)
	if err != nil {
		return nil, errors.Join(err, directory.Close())
	}

	err = os.RemoveAll(filepath.Join(path, trialMachine))
	if err != nil {
		return nil, errors.Join(fmt.Errorf("remove the previous trial: %w", err), workdir.Unlock(directory))
	}

	return directory, nil
}

// closeTrial leaves the empty directory, because it is the lock.
func closeTrial(directory *os.File) error {
	err := errors.Join(os.RemoveAll(filepath.Join(directory.Name(), trialMachine)), workdir.Unlock(directory))
	if err != nil {
		return fmt.Errorf("remove the trial: %w", err)
	}

	return nil
}
