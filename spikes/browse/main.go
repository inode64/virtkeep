// Prototipo: compone <disco>.raw a partir de las regiones de un snapshot montado con restic mount.
package main

import (
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

const region = 4 << 20

type raw struct {
	fs.Inode
	dir   string
	size  int64
	mu    sync.Mutex
	cache map[int64][]byte
	loads int
}

func (r *raw) Getattr(_ context.Context, _ fs.FileHandle, o *fuse.AttrOut) syscall.Errno {
	o.Mode, o.Size = 0o400, uint64(r.size)
	return 0
}

func (r *raw) Open(context.Context, uint32) (fs.FileHandle, uint32, syscall.Errno) { return nil, 0, 0 }

func (r *raw) load(i int64) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, ok := r.cache[i]; ok {
		return b, nil
	}
	b, err := os.ReadFile(filepath.Join(r.dir, fmt.Sprintf("%05d/%08d", i/1024, i)))
	if errors.Is(err, iofs.ErrNotExist) {
		b, err = make([]byte, region), nil
	} else {
		r.loads++
	}
	if err == nil {
		r.cache[i] = b
	}
	return b, err
}

func (r *raw) Read(_ context.Context, _ fs.FileHandle, d []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	n := 0
	for n < len(d) && off < r.size {
		b, err := r.load(off / region)
		if err != nil {
			return nil, syscall.EIO
		}
		c := copy(d[n:], b[off%region:])
		n, off = n+c, off+int64(c)
	}
	return fuse.ReadResultData(d[:n]), 0
}

func main() {
	size, _ := strconv.ParseInt(os.Args[3], 10, 64)
	r := &raw{dir: os.Args[1], size: size, cache: map[int64][]byte{}}
	root := &fs.Inode{}
	srv, err := fs.Mount(os.Args[2], root, &fs.Options{OnAdd: func(ctx context.Context) {
		root.AddChild("vda.raw", root.NewPersistentInode(ctx, r, fs.StableAttr{Mode: fuse.S_IFREG}), false)
	}, MountOptions: fuse.MountOptions{Options: []string{"ro"}}})
	if err != nil {
		panic(err)
	}
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGTERM)
	go func() { <-c; srv.Unmount() }()
	fmt.Fprintln(os.Stderr, "listo")
	srv.Wait()
	fmt.Fprintf(os.Stderr, "regiones_leidas=%d\n", r.loads)
}
