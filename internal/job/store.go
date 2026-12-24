package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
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
	space      *workspace
	base       *parent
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
	// read is the number of files with content.
	read int
}

const imageTag = "image-"

// store reads the exported disks, ends the backup job and verifies the resulting snapshot. When it fails, the result
// only identifies the snapshot to remove, if there is one.
func (b *Backup) store(ctx context.Context, request storeRequest) (Result, error) {
	started := request.base.captureTime(time.Now().UTC())
	guarded, release := b.guard(ctx, request.domain, request.space)

	sources, err := openSources(guarded, request)

	var (
		tree   plan
		staged *os.File
		result Result
	)

	if err == nil {
		tree, err = b.plan(guarded, request, sources, started)
	}

	if err == nil {
		staged, err = b.stage(guarded, request.space, tree)
	}

	if err == nil && staged == nil {
		result, err = b.upload(guarded, request, tree, started)
	}

	err = explain(guarded, err)

	closeSources(ctx, sources, b.Logger)
	release()

	err = errors.Join(err, b.Hypervisor.EndBackup(context.WithoutCancel(ctx), request.domain, request.space.socket()))
	if staged == nil {
		return result, err
	}

	if err == nil {
		result, err = b.upload(ctx, request, tree, started)
	}

	return result, errors.Join(explain(ctx, err), staged.Close())
}

// explain adds why the context ended, because what fails then is a read or restic.
func explain(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}

	return errors.Join(context.Cause(ctx), err)
}

// captureTime keeps both the snapshot and the changed files newer than the parent. Restic accepts whole seconds.
func (p *parent) captureTime(now time.Time) time.Time {
	if p != nil && !now.After(p.latest) {
		return p.latest.UTC().Truncate(time.Second).Add(time.Second)
	}

	return now
}

// plan decides which regions are read and which ones are reused.
func (b *Backup) plan(
	ctx context.Context, request storeRequest, sources []*capture.Source, created time.Time,
) (plan, error) {
	tree := plan{files: nil, disks: nil, clean: make(map[string]struct{}), appeared: nil, read: 0}

	state, err := readState(request.domain)
	if err != nil {
		return plan{}, err
	}

	for index, source := range sources {
		name, base := request.domain.Disks[index], request.base
		if !request.domain.Records(name) {
			// Nothing tells which of its regions are still as the parent has them.
			base = nil
		}

		err = tree.addDisk(ctx, name, source, base, b.RegionSize, created)
		if err != nil {
			return plan{}, err
		}
	}

	err = tree.addMetadata(request, state, created)
	if err != nil {
		return plan{}, err
	}

	return tree, nil
}

// size returns how much has to be read.
func (p *plan) size() uint64 {
	var size uint64

	for _, file := range p.files {
		if file.Content != nil {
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
			catalog.DomainTag + "=" + request.domain.UUID.String(),
			catalog.NameTag + "=" + catalog.EscapeName(request.domain.Name),
			catalog.RunTag + "=" + request.run.String(),
			restic.FilesTag + "=" + strconv.Itoa(len(tree.files)),
		},
	}
	for _, disk := range request.domain.Disks {
		if identity := request.domain.Images[disk]; identity != "" {
			upload.Tags = append(upload.Tags, imageTag+disk+"="+identity)
		}
	}

	if request.base != nil {
		upload.Parent = request.base.snapshotID
	}

	summary, err := b.Repository.Backup(ctx, upload)

	result := Result{
		Run: request.run, SnapshotID: summary.SnapshotID, Full: request.base == nil,
		Files: len(tree.files), Read: tree.read, clean: tree.clean, appeared: tree.appeared,
	}

	err = errors.Join(err, mounted.Err(), mounted.Close(ctx))
	if err != nil {
		return result, fmt.Errorf("store the snapshot: %w", err)
	}

	return result, verify(summary, tree, mounted.Read())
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

	data, dirty := layout.Touched(content.Data), layout.Touched(content.Dirty)
	present := make(region.Set)

	for index := range layout.Count() {
		modified, reusable := stored[index]
		file := regionfs.File{
			Name: region.Path(name, index), Size: layout.Length(index), ModTime: modified, Content: nil, Staged: nil,
		}

		clean := reusable && !dirty.Has(index)

		switch {
		case clean && !base.compares():
		case clean || data.Has(index):
			file.ModTime, file.Content = created, reader(source, layout, index)
			p.read++

			if base.compares() {
				err = errors.Join(err, p.suspect(file, reusable, dirty.Has(index)))
			}
		default:
			continue
		}

		present[index] = struct{}{}

		p.files = append(p.files, file)
	}

	p.disks = append(p.disks, manifest.NewDisk(name, layout, present))

	return err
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

// suspect notes a region that nobody has written to. If the parent has it, both contents are compared later. If not, it
// was empty, and the disk can use space for it without giving it any content.
func (p *plan) suspect(file regionfs.File, reusable, written bool) error {
	if written {
		return nil
	}

	if reusable {
		p.clean[file.Name] = struct{}{}

		return nil
	}

	content, err := file.Content()
	if err != nil {
		return err
	}

	if slices.ContainsFunc(content, func(value byte) bool { return value != 0 }) {
		p.appeared = append(p.appeared, file.Name)
	}

	return nil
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

	encoded, err := manifest.Manifest{
		WholeRead: wholeRead,
		Version:   manifest.Version, Run: request.run, Domain: request.domain.Name, DomainUUID: request.domain.UUID,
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
