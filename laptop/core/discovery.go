package core

import (
	"context"
	"fmt"
	"net"
	"time"
)

// Discovery answers a paired phone looking for this laptop on the local network.
// It only replies to probes that already name this laptop.
func Discovery(ctx context.Context, port int, id string) {
	for ctx.Err() == nil {
		c, err := net.ListenPacket("udp4", fmt.Sprintf(":%d", port))
		if err != nil {
			time.Sleep(10 * time.Second)
			continue
		}
		stop := context.AfterFunc(ctx, func() { c.Close() })
		b := make([]byte, 256)
		for {
			n, from, err := c.ReadFrom(b)
			if err != nil {
				break
			}
			if string(b[:n]) == "LAPTOPUNLOCK?"+id {
				c.WriteTo([]byte("LAPTOPUNLOCK!"+id), from)
			}
		}
		stop()
		c.Close()
		time.Sleep(time.Second)
	}
}
