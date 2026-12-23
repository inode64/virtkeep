// Prototipo: árbol de regiones; leer una región sin cambios devuelve EIO.
package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

var (
	size         = flag.Int("size", 4<<20, "")
	n            = flag.Int("n", 64, "")
	fan          = flag.Int("fan", 1024, "")
	step         = flag.Int("step", 20, "una región cambiada cada step")
	inc          = flag.Bool("inc", false, "")
	opens, reads atomic.Int64
	base         = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
)

func changed(i int) bool { return i%*step == 5 }

func content(i int) []byte {
	var seed [32]byte
	seed[0], seed[1], seed[2], seed[3] = byte(i), byte(i>>8), byte(i>>16), 1
	b := make([]byte, *size)
	rand.NewChaCha8(seed).Read(b)
	if *inc && changed(i) {
		seed[3] = 2
		l := min(65536, *size)
		rand.NewChaCha8(seed).Read(b[len(b)-l:])
	}
	return b
}

type region struct {
	fs.Inode
	i int
}

func (r *region) Getattr(_ context.Context, _ fs.FileHandle, o *fuse.AttrOut) syscall.Errno {
	t := base
	if *inc && changed(r.i) {
		t = t.Add(24 * time.Hour)
	}
	o.Mode, o.Size = 0o400, uint64(*size)
	o.SetTimes(&t, &t, &t)
	return 0
}

type handle struct{ b []byte }

func (r *region) Open(context.Context, uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if *inc && !changed(r.i) {
		return nil, 0, syscall.EIO
	}
	opens.Add(1)
	return &handle{content(r.i)}, fuse.FOPEN_DIRECT_IO, 0
}

func (r *region) Read(_ context.Context, h fs.FileHandle, d []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	reads.Add(1)
	b := h.(*handle).b
	if off >= int64(len(b)) {
		return fuse.ReadResultData(nil), 0
	}
	return fuse.ReadResultData(b[off:min(off+int64(len(d)), int64(len(b)))]), 0
}

type root struct{ fs.Inode }

func (r *root) OnAdd(ctx context.Context) {
	var dir *fs.Inode
	for i := range *n {
		if i%*fan == 0 {
			dir = r.NewPersistentInode(ctx, &fs.Inode{}, fs.StableAttr{Mode: fuse.S_IFDIR})
			r.AddChild(fmt.Sprintf("%05d", i / *fan), dir, false)
		}
		dir.AddChild(
			fmt.Sprintf("%08d", i),
			dir.NewPersistentInode(ctx, &region{i: i}, fs.StableAttr{Mode: fuse.S_IFREG}),
			false,
		)
	}
}

func main() {
	flag.Parse()
	if flag.NArg() == 0 { // vuelca el disco esperado
		for i := range *n {
			os.Stdout.Write(content(i))
		}
		return
	}
	srv, err := fs.Mount(
		flag.Arg(0),
		&root{},
		&fs.Options{
			AttrTimeout:  ptr(time.Hour),
			EntryTimeout: ptr(time.Hour),
			MountOptions: fuse.MountOptions{FsName: "spike", Options: []string{"ro"}},
		},
	)
	if err != nil {
		panic(err)
	}
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGTERM, syscall.SIGINT)
	go func() { <-c; srv.Unmount() }()
	fmt.Fprintln(os.Stderr, "listo")
	srv.Wait()
	fmt.Fprintf(os.Stderr, "regiones_abiertas=%d lecturas=%d\n", opens.Load(), reads.Load())
}
func ptr[T any](v T) *T { return &v }
