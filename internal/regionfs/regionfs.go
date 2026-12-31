// Package regionfs presents a virtual disk to Restic as a read-only tree of regions, and a stored tree as disks.
package regionfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/inode64/virtkeep/internal/mount"
)

const (
	// The tree never changes while it is mounted; a long timeout avoids asking for the same attributes twice.
	attributeTimeout = time.Hour

	productName   = "virtkeep"
	fileMode      = 0o400
	directoryMode = 0o700
)

// ErrUnchanged is the reason why a file without content cannot be read.
var ErrUnchanged = errors.New("unchanged region read: Restic did not use the parent snapshot")

// File is an entry of the tree.
type File struct {
	// ModTime tells Restic whether the file changed since the parent snapshot.
	ModTime time.Time
	// Unchanged files have neither source. Reading one must fail even if Restic ignores the parent.
	Content func() ([]byte, error)
	Staged  *io.SectionReader
	// Name is the slash-separated path inside the tree.
	Name string
	Size uint64
}

// Tree is a mounted tree.
type Tree struct {
	err       error
	read      map[string]struct{}
	directory string
	mutex     sync.Mutex
}

// Mount serves the files in an existing directory. The caller must own the directory: whatever is mounted there is
// considered a leftover and detached.
func Mount(ctx context.Context, directory string, files []File) (*Tree, error) {
	err := mount.ClearStale(ctx, directory)
	if err != nil {
		return nil, err
	}

	tree := new(Tree)
	tree.directory = directory
	tree.read = make(map[string]struct{})
	root := new(fs.Inode)

	options := readOnly()
	options.OnAdd = func(ctx context.Context) { tree.build(ctx, root, files) }

	_, err = fs.Mount(directory, root, options)
	if err != nil {
		return nil, fmt.Errorf("mount the region tree on %s: %w", directory, err)
	}

	return tree, nil
}

// readOnly returns what the file systems of this package have in common, and adds more mount options.
func readOnly(more ...string) *fs.Options {
	options := new(fs.Options)
	options.FsName, options.Name = productName, productName
	options.EntryTimeout, options.AttrTimeout = new(attributeTimeout), new(attributeTimeout)

	options.Options = append([]string{"ro"}, more...)

	return options
}

// Read returns the number of files whose content was requested.
func (t *Tree) Read() int {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	return len(t.read)
}

// Err returns the first error that made a read fail.
func (t *Tree) Err() error {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	return t.err
}

// Close removes the tree. Nobody needs it any more when restic has ended, so if another program is still looking at it,
// such as an indexer, the tree disappears at once and the kernel frees it when that program finishes.
func (t *Tree) Close(ctx context.Context) error {
	return unmount(ctx, t.directory)
}

// Server.Unmount waits for every reference to the file system, including copies
// inherited by private mount namespaces. Only our own mount needs to disappear.
func unmount(ctx context.Context, directory string) error {
	err := mount.Detach(context.WithoutCancel(ctx), directory)
	if err != nil {
		return fmt.Errorf("unmount the region tree: %w", err)
	}

	return nil
}

func (t *Tree) build(ctx context.Context, root *fs.Inode, files []File) {
	directories := map[string]*fs.Inode{"": root}

	for _, file := range files {
		parent, name := split(file.Name)
		inode := makeDirectory(ctx, directories, parent)
		content := new(node)
		content.tree, content.file = t, file

		child := inode.NewPersistentInode(ctx, content, attributes(fuse.S_IFREG))
		inode.AddChild(name, child, false)
	}
}

func makeDirectory(ctx context.Context, directories map[string]*fs.Inode, path string) *fs.Inode {
	if inode, found := directories[path]; found {
		return inode
	}

	parent, name := split(path)
	container := makeDirectory(ctx, directories, parent)
	inode := container.NewPersistentInode(ctx, new(directory), attributes(fuse.S_IFDIR))
	container.AddChild(name, inode, false)
	directories[path] = inode

	return inode
}

// split separates the name of a file from the directory that contains it, which is empty for the root.
func split(path string) (string, string) {
	if parent, name, found := strings.CutLast(path, "/"); found {
		return parent, name
	}

	return "", path
}

func attributes(mode uint32) fs.StableAttr {
	return fs.StableAttr{Mode: mode, Ino: 0, Gen: 0}
}

func (t *Tree) record(name string) {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	t.read[name] = struct{}{}
}

func (t *Tree) fail(name string, cause error) syscall.Errno {
	err := fmt.Errorf("%s: %w", name, cause)

	t.mutex.Lock()
	defer t.mutex.Unlock()

	if t.err == nil {
		t.err = err
	}

	return syscall.EIO
}

type directory struct {
	fs.Inode
}

func (*directory) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = directoryMode

	return fs.OK
}

type node struct {
	fs.Inode

	tree *Tree
	file File
}

func (n *node) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = fileMode
	out.Size = n.file.Size
	out.SetTimes(&n.file.ModTime, &n.file.ModTime, &n.file.ModTime)

	return fs.OK
}

//nolint:ireturn // The signature belongs to the fs.NodeOpener interface.
func (n *node) Open(context.Context, uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if n.file.Staged != nil {
		return &stagedHandle{node: n}, fuse.FOPEN_DIRECT_IO, fs.OK
	}

	if n.file.Content == nil {
		return nil, 0, n.tree.fail(n.file.Name, ErrUnchanged)
	}

	content, err := n.file.Content()
	if err != nil {
		return nil, 0, n.tree.fail(n.file.Name, err)
	}

	n.tree.record(n.file.Name)

	return &handle{content: content}, fuse.FOPEN_DIRECT_IO, fs.OK
}

type handle struct {
	content []byte
}

//nolint:ireturn // The signature belongs to the fs.FileReader interface.
func (h *handle) Read(_ context.Context, buffer []byte, offset int64) (fuse.ReadResult, syscall.Errno) {
	size := int64(len(h.content))
	start := min(max(offset, 0), size)

	return fuse.ReadResultData(h.content[start:min(start+int64(len(buffer)), size)]), fs.OK
}

type stagedHandle struct {
	node *node
}

//nolint:ireturn // The signature belongs to the fs.FileReader interface.
func (h *stagedHandle) Read(_ context.Context, buffer []byte, offset int64) (fuse.ReadResult, syscall.Errno) {
	file := h.node.file

	if offset < 0 {
		return nil, syscall.EINVAL
	}

	if offset >= file.Staged.Size() {
		// Nothing else can be read from an empty file.
		if file.Staged.Size() == 0 {
			h.node.tree.record(file.Name)
		}

		return fuse.ReadResultData(nil), fs.OK
	}

	part := buffer[:min(int64(len(buffer)), file.Staged.Size()-offset)]

	_, err := file.Staged.ReadAt(part, offset)
	if err != nil {
		return nil, h.node.tree.fail(file.Name, err)
	}

	h.node.tree.record(file.Name)

	return fuse.ReadResultData(part), fs.OK
}
