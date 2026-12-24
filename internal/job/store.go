package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	files []regionfs.File
	disks []manifest.Disk
	// read is the number of files with content.
	read int
}

// store reads the exported disks and verifies the resulting snapshot. When it fails, the result only identifies the
// snapshot to remove, if there is one.
func (b *Backup) store(ctx context.Context, request storeRequest) (Result, error) {
	created := time.Now().UTC()
	if request.base != nil && !created.After(request.base.latest) {
		// A clock that went back must not make a changed region look like the stored one.
		created = request.base.latest.Add(time.Second)
	}

	state, err := readState(request.domain)
	if err != nil {
		return Result{}, err
	}

	sources, err := openSources(ctx, request)
	defer closeSources(ctx, sources, b.Logger)

	if err != nil {
		return Result{}, err
	}

	tree := plan{files: nil, disks: nil, read: 0}
	for index, source := range sources {
		err = tree.addDisk(ctx, request.domain.Disks[index], source, request.base, b.RegionSize, created)
		if err != nil {
			return Result{}, err
		}
	}

	err = tree.addMetadata(request, state, created)
	if err != nil {
		return Result{}, err
	}

	summary, err := b.upload(ctx, request, tree)
	result := Result{
		Run: request.run, SnapshotID: summary.SnapshotID, Full: request.base == nil,
		Files: len(tree.files), Read: tree.read,
	}

	return result, err
}

func (b *Backup) upload(ctx context.Context, request storeRequest, tree plan) (restic.Summary, error) {
	mounted, err := regionfs.Mount(ctx, request.space.tree(), tree.files)
	if err != nil {
		return restic.Summary{}, fmt.Errorf("present the disks to restic: %w", err)
	}

	upload := restic.BackupRequest{
		Directory: request.space.path,
		Host:      b.Host,
		Parent:    "",
		Tags: []string{
			catalog.ProductTag,
			catalog.DomainTag + "=" + request.domain.UUID.String(),
			catalog.NameTag + "=" + catalog.EscapeName(request.domain.Name),
			catalog.RunTag + "=" + request.run.String(),
			restic.FilesTag + "=" + strconv.Itoa(len(tree.files)),
		},
	}
	if request.base != nil {
		upload.Parent = request.base.snapshotID
	}

	summary, err := b.Repository.Backup(ctx, upload)

	err = errors.Join(err, mounted.Err(), mounted.Close(ctx))
	if err != nil {
		return summary, fmt.Errorf("store the snapshot: %w", err)
	}

	return summary, verify(summary, tree, mounted.Read())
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
		if request.base != nil {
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

	var stored map[uint64]time.Time

	if base != nil {
		previous, diskErr := base.manifest.Disk(name)
		if diskErr != nil || previous.Size != layout.DiskSize {
			return fmt.Errorf("%w: %s", errLayoutChanged, name)
		}

		stored = base.regions[name]
	}

	data, dirty := layout.Touched(content.Data), layout.Touched(content.Dirty)
	present := make(region.Set)

	for index := range layout.Count() {
		modified, reusable := stored[index]
		file := regionfs.File{
			Name: region.Path(name, index), Size: layout.Length(index), ModTime: modified, Content: nil,
		}

		switch {
		case reusable && !dirty.Has(index):
		case data.Has(index):
			file.ModTime, file.Content = created, reader(source, layout, index)
			p.read++
		default:
			continue
		}

		present[index] = struct{}{}

		p.files = append(p.files, file)
	}

	p.disks = append(p.disks, manifest.NewDisk(name, layout, present))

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
	encoded, err := manifest.Manifest{
		Version: manifest.Version, Run: request.run, Domain: request.domain.Name, DomainUUID: request.domain.UUID,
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
			Content: func() ([]byte, error) { return content.data, nil },
		})
	}

	return nil
}
