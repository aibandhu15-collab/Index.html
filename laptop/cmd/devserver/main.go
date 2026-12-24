// devserver runs the real laptop server with a pretend laptop behind it, on any
// OS. It is used to test the phone app without a Windows machine.
package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"time"

	"laptopunlock/core"
)

type pretend struct{ locked bool }

func (p *pretend) Status() core.Status {
	return core.Status{Name: "Test Laptop", SignedIn: true, Locked: p.locked, PasswordStored: true, MACs: []string{"02:00:00:00:00:01"}}
}
func (p *pretend) Unlock() error { p.locked = false; return nil }
func (p *pretend) Power(a string) error {
	p.locked = p.locked || a == "lock"
	log.Print("power ", a)
	return nil
}
func (p *pretend) Open(t []core.Target) error     { log.Print("open ", t); return nil }
func (p *pretend) Input(i core.Input) error       { log.Printf("input %+v", i); return nil }
func (p *pretend) RunRoutine(r core.Routine) bool { log.Print("run ", r.Name); return true }

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	dir, err := os.MkdirTemp("", "devserver")
	must(err)
	st := &core.Store{Dir: dir}
	cert, fp, err := st.Identity()
	must(err)
	secret, err := st.StartPairing(len(os.Args) > 1 && os.Args[1] == "face", time.Now())
	must(err)
	s := &core.Server{Store: st, Platform: &pretend{locked: true}, Changed: func() {}, Log: log.Printf}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	must(err)
	h := s.HTTPServer(cert)
	go core.Discovery(context.Background(), core.DiscoveryPort, fp[:16])
	fmt.Println("laptopunlock://pair?" + url.Values{"v": {"1"}, "fp": {fp}, "s": {secret}, "n": {"Test Laptop"},
		"p": {fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)}, "h": {"127.0.0.1"}}.Encode())
	must(h.Serve(tls.NewListener(ln, h.TLSConfig)))
}
