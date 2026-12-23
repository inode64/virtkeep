package main

import (
	"context"
	"fmt"
	"os"

	nbd "github.com/digitalocean/go-nbd"
)

func ck(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	var d nbd.Dialer
	c, err := d.Dial(context.Background(), nbd.MustURI("nbd+unix:///vda?socket="+os.Args[1]))
	ck(err)
	defer c.Close()
	ck(c.Connect())
	ck(c.StructuredReplies())
	names := map[uint32]string{}
	ck(c.SetMetaContext("vda", []string{"base:allocation", "qemu:dirty-bitmap:chk1"}, func(m nbd.MetaContext) error {
		fmt.Printf("contexto %+v\n", m)
		names[m.ID] = m.Name
		return nil
	}))
	ck(c.Go("vda", nbd.InfoRequestAll(), func(nbd.ExportInfo) error { return nil }))
	defer c.Disconnect()
	ck(c.BlockStatus(0, 64<<20, func(b nbd.BlockStatus) error {
		off := uint64(0)
		for _, x := range b.Descriptors {
			fmt.Printf("%-24s off=%-9d len=%-9d estado=%d\n", names[b.ID], off, x.Length, x.Status)
			off += uint64(x.Length)
		}
		return nil
	}, 0))
	buf := make([]byte, 65536)
	n, err := c.Read(buf, 5<<20, 0)
	ck(err)
	fmt.Printf("leidos=%d primer_byte=%#x\n", n, buf[0])
}
