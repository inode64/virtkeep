package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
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

var errVerification = errors.New("the snapshot does not match the plan")

type storeRequest struct {
	history

	captured   time.Time
	space      *workspace
	checkpoint string
	// consistency is the one obtained, not the one requested.
	consistency manifest.Consistency
	domain      hypervisor.Domain
	run         uuid.UUID
}

// disk is the content of an exported disk. The implementation is in the capture package.
type disk interface {
	Size() uint64
	Map(ctx context.Context) (capture.Map, error)
	ReadAt(buffer []byte, offset uint64) error
}

// plan is the tree that Restic will see.
type plan struct {
	// clean are the regions that are read although nobody has written to them since the parent.
	clean map[string]struct{}
	// appeared are the regions with content that the parent does not have, although nobody has written to them.
	appeared []string
	files    []regionfs.File
	disks    []manifest.Disk
	cache    stagingFile
	// read is the number of files with content.
	read int
	// changed is how much was written since the parent, as the hypervisor recorded it.
	changed uint64
}

const (
	imageTag = "image-"
	// progressPeriod spaces out the messages of a backup that takes hours. A normal incremental one ends before.
	progressPeriod = time.Minute
)

// store reads the exported disks, ends the backup job and verifies the resulting snapshot. When it fails, the result
// only identifies the snapshot to remove, if there is one.
func (b *Backup) store(ctx context.Context, request storeRequest) (Result, error) {
	reading := time.Now()
	started := request.captureTime(request.captured)
	guarded, release := b.guard(ctx, request.domain, request.space)

	sources, err := openSources(guarded, request)

	var (
		tree   plan
		staged bool
		result Result
	)

	if err == nil {
		tree, err = b.plan(guarded, request, sources, started)
	}

	if err == nil {
		staged, err = b.stage(guarded, &tree)
	}

	if err == nil && !staged {
		result, err = b.upload(guarded, request, tree, started)
	}

	err = explain(guarded, err)

	closeSources(ctx, sources, b.Logger)
	release()

	endErr := b.Hypervisor.EndBackup(context.WithoutCancel(ctx), request.domain, request.space.socket())
	if endErr == nil {
		b.Logger.InfoContext(ctx, "the capture ended", "staged", staged, "temporary_bytes", tree.cache.offset,
			"since_read_start", time.Since(reading).Round(time.Millisecond))
	}

	err = errors.Join(err, endErr)
	if staged && err == nil {
		result, err = b.upload(ctx, request, tree, started)
		err = explain(ctx, err)
	}

	if tree.cache.file != nil {
		err = errors.Join(err, tree.cache.file.Close())
	}

	return result, err
}

// explain adds why the context ended, because what fails then is a read or restic.
func explain(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}

	return errors.Join(context.Cause(ctx), err)
}

// Full and incremental snapshots must sort after the latest trusted point, even when there is no usable parent.
func (h history) captureTime(now time.Time) time.Time {
	latest := h.latest
	if h.base != nil && h.base.latest.After(latest) {
		latest = h.base.latest
	}

	if !now.After(latest) {
		return latest.UTC().Truncate(time.Second).Add(time.Second)
	}

	return now
}

// plan decides which regions are read and which ones are reused.
func (b *Backup) plan(
	ctx context.Context, request storeRequest, sources []*capture.Source, created time.Time,
) (plan, error) {
	var tree plan

	tree.clean = make(map[string]struct{})
	tree.cache = b.stagingFile(request.space.path)

	state, err := readState(ctx, request.domain)
	if err != nil {
		return tree, err
	}

	for index, source := range sources {
		name, base := request.domain.Disks[index], request.base
		if !request.domain.Records(name) {
			// Nothing tells which of its regions are still as the parent has them.
			base = nil
		}

		err = tree.addDisk(ctx, name, source, base, b.RegionSize, created)
		if err != nil {
			return tree, err
		}
	}

	err = tree.addMetadata(request, state, created)
	if err != nil {
		return tree, err
	}

	return tree, nil
}

// size returns how much has to be read.
func (p *plan) size() uint64 {
	var size uint64

	for _, file := range p.files {
		if file.Content != nil || file.Staged != nil {
			size += file.Size
		}
	}

	return size
}

// upload stores the tree. Both upload paths use the instant at which capture started.
func (b *Backup) upload(
	ctx context.Context, request storeRequest, tree plan, instant time.Time,
) (Result, error) {
	mounted, err := regionfs.Mount(ctx, request.space.tree(), tree.files)
	if err != nil {
		return Result{}, fmt.Errorf("present the disks to restic: %w", err)
	}

	upload := restic.BackupRequest{
		Directory: request.space.path,
		Host:      b.Host,
		Parent:    "",
		Time:      instant,
		Tags: []string{
			catalog.ProductTag,
			restic.Tag(catalog.DomainTag, request.domain.UUID.String()),
			restic.Tag(catalog.NameTag, catalog.EscapeName(request.domain.Name)),
			restic.Tag(catalog.RunTag, request.run.String()),
			restic.Tag(restic.FilesTag, strconv.Itoa(len(tree.files))),
		},
	}
	for _, disk := range request.domain.Disks {
		if identity := request.domain.Images[disk]; identity != "" {
			upload.Tags = append(upload.Tags, restic.Tag(imageTag+disk, identity))
		}
	}

	if request.base != nil {
		upload.Parent = request.base.snapshotID
	}

	started := time.Now()
	stop := b.reportProgress(ctx, tree.read, mounted.Read)
	summary, err := b.Repository.Backup(ctx, upload)

	stop()
	b.Logger.InfoContext(ctx, "restic backup ended", "duration", time.Since(started).Round(time.Millisecond))

	result := Result{
		SnapshotID: summary.SnapshotID, Full: request.base == nil,
		Files: len(tree.files), Read: tree.read, clean: tree.clean, appeared: tree.appeared,
		bytes: tree.size(), changed: tree.changed, stored: summary.Stored,
	}

	err = errors.Join(err, mounted.Err(), mounted.Close(ctx))
	if err != nil {
		return result, fmt.Errorf("store the snapshot: %w", err)
	}

	return result, verify(summary, tree, mounted.Read())
}

// reportProgress says from time to time how many of the files have been read, until the returned function is called.
func (b *Backup) reportProgress(ctx context.Context, total int, read func() int) func() {
	var wait sync.WaitGroup

	started, done := time.Now(), make(chan struct{})

	wait.Go(func() {
		ticker := time.NewTicker(progressPeriod)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-ticker.C:
			}

			count := read()
			logger := b.Logger.With("read", count, "of", total)

			if count != 0 {
				// Almost all the files have the same size.
				remaining := time.Duration(float64(time.Since(started)) * float64(total-count) / float64(count))
				logger = logger.With("remaining", remaining.Round(time.Second))
			}

			logger.InfoContext(ctx, "storing the machine")
		}
	})

	return func() {
		close(done)
		wait.Wait()
	}
}

// verify checks that Restic read exactly the planned files and reused the others.
func verify(summary restic.Summary, tree plan, read int) error {
	kept := len(tree.files) - tree.read
	if read != tree.read || summary.Total != len(tree.files) || summary.Unmodified != kept {
		return fmt.Errorf(
			"%w: planned %d files and %d reads, stored %d files with %d reads and %d reused",
			errVerification, len(tree.files), tree.read, summary.Total, read, summary.Unmodified,
		)
	}

	return nil
}

func openSources(ctx context.Context, request storeRequest) ([]*capture.Source, error) {
	sources := make([]*capture.Source, 0, len(request.domain.Disks))

	for _, disk := range request.domain.Disks {
		bitmap := ""
		if request.base != nil && request.domain.Records(disk) {
			bitmap = hypervisor.BitmapName(disk)
		}

		source, err := capture.Open(ctx, request.space.socket(), disk, bitmap)
		if err != nil {
			return sources, fmt.Errorf("open the disk %s: %w", disk, err)
		}

		sources = append(sources, source)
	}

	return sources, nil
}

func closeSources(ctx context.Context, sources []*capture.Source, logger *slog.Logger) {
	for _, source := range sources {
		err := source.Close()
		if err != nil {
			logger.WarnContext(ctx, "could not close a disk cleanly", "error", err)
		}
	}
}

// addDisk plans the regions of a disk: the changed ones are read and the others keep the time of the parent.
func (p *plan) addDisk(
	ctx context.Context, name string, source disk, base *parent, regionSize uint64, created time.Time,
) error {
	content, err := source.Map(ctx)
	if err != nil {
		return fmt.Errorf("inspect the disk %s: %w", name, err)
	}

	layout := region.Layout{DiskSize: source.Size(), RegionSize: regionSize}

	stored, err := base.stored(name, layout)
	if err != nil {
		return err
	}

	p.changed += content.Changed()
	data, dirty := layout.Touched(content.Data), layout.Touched(content.Dirty)
	present := make(region.Set)

	var reads uint64

	for index := range layout.Count() {
		modified, reusable := stored[index]
		file := regionfs.File{
			Name: region.Path(name, index), Size: layout.Length(index), ModTime: modified, Content: nil, Staged: nil,
		}

		clean := reusable && !dirty.Has(index)

		switch {
		case clean && !base.compares():
		case clean || data.Has(index):
			reads++
			file.ModTime, file.Content = created, reader(source, layout, index)

			empty, err := p.checkRegion(&file, base.compares() && !dirty.Has(index), reusable)
			if err != nil {
				return err
			}

			if empty {
				continue
			}

			p.read++
		default:
			continue
		}

		present[index] = struct{}{}

		p.files = append(p.files, file)
	}

	disk := manifest.NewDisk(name, layout, present)
	disk.RegionsRead = &reads
	p.disks = append(p.disks, disk)

	return nil
}

// stored returns the regions of a disk that the parent has, with their times.
func (p *parent) stored(name string, layout region.Layout) (map[uint64]time.Time, error) {
	if p == nil {
		return map[uint64]time.Time{}, nil
	}

	previous, err := p.manifest.Disk(name)
	if err != nil || previous.Size != layout.DiskSize {
		return nil, fmt.Errorf("%w: %s", errLayoutChanged, name)
	}

	return p.regions[name], nil
}

// A clean allocation absent from the parent might still be all zeros. Only unexpected data needs caching.
func (p *plan) checkRegion(file *regionfs.File, compare, reusable bool) (bool, error) {
	if !compare {
		return false, nil
	}

	if reusable {
		p.clean[file.Name] = struct{}{}

		return false, nil
	}

	content, err := file.Content()
	if err != nil {
		return false, err
	}

	if !slices.ContainsFunc(content, func(value byte) bool { return value != 0 }) {
		return true, nil
	}

	p.appeared = append(p.appeared, file.Name)

	err = p.cache.reserve(file.Size)
	if err != nil {
		return false, err
	}
	defer p.cache.release(file.Size)

	return false, p.cache.write(file, content)
}

func reader(source disk, layout region.Layout, index uint64) func() ([]byte, error) {
	return func() ([]byte, error) {
		buffer := make([]byte, layout.Length(index))

		err := source.ReadAt(buffer, layout.Offset(index))
		if err != nil {
			return nil, fmt.Errorf("read region %d: %w", index, err)
		}

		return buffer, nil
	}
}

func (p *plan) addMetadata(request storeRequest, state []stateFile, created time.Time) error {
	// The creation can be a date in the future, if the clock was wrong when the parent was made.
	wholeRead := time.Now().UTC()
	if request.base != nil && !request.base.compare {
		wholeRead = request.base.manifest.WholeRead
	}

	lastFrozen := request.base.lastFrozen()
	if request.consistency == manifest.FilesystemConsistent {
		lastFrozen = request.captured
	}

	encoded, err := manifest.Manifest{
		LastFrozen: lastFrozen,
		WholeRead:  wholeRead,
		Version:    manifest.Version, Run: request.run, Domain: request.domain.Name, DomainUUID: request.domain.UUID,
		Checkpoint: request.checkpoint, Created: created, Full: request.base == nil, Disks: p.disks,
		Omitted: request.domain.Omitted, Consistency: request.consistency,
	}.Encode()
	if err != nil {
		return fmt.Errorf("describe the snapshot: %w", err)
	}

	for _, content := range append(state, stateFile{name: manifest.Path, data: encoded}) {
		p.read++
		p.files = append(p.files, regionfs.File{
			Name: content.name, Size: uint64(len(content.data)), ModTime: created,
			Staged: nil, Content: func() ([]byte, error) { return content.data, nil },
		})
	}

	return nil
}
