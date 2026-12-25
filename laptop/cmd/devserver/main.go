// devserver runs the real laptop server with a pretend laptop behind it, on any
// OS. It is used to test the phone app without a Windows machine.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"laptopunlock/core"
)

type pretend struct{ locked bool }

func (p *pretend) Status() core.Status {
	return core.Status{Name: "Test Laptop", SignedIn: true, Locked: p.locked, PasswordStored: true, AI: true, MACs: []string{"02:00:00:00:00:01"}}
}
func (p *pretend) Unlock() error { p.locked = false; return nil }
func (p *pretend) Power(a string) error {
	p.locked = p.locked || a == "lock"
	log.Print("power ", a)
	return nil
}
func (p *pretend) Open(t []core.Target) error { log.Print("open ", t); return nil }
func (p *pretend) Close(n string) error {
	if n != "camera" {
		return errors.New("not open")
	}
	return nil
}
func (p *pretend) Input(i core.Input) error       { log.Printf("input %+v", i); return nil }
func (p *pretend) RunRoutine(r core.Routine) bool { log.Print("run ", r.Name); return true }

// screen and pretendAI stand in for a real screen and the AI service: every
// task asks one question and is then done.
type screen struct{}

func (screen) Do(context.Context, core.Act) (core.ActResult, error) {
	return core.ActResult{JPEG: []byte{0xff, 0xd8}}, nil
}
func (screen) Open(core.Target) error { return nil }
func (screen) Close()                 {}

func pretendAI(r *http.Request, _ option.MiddlewareNext) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	content, stop := `{"type":"tool_use","id":"t1","name":"open_on_laptop","input":{"target":"notepad"}},
		{"type":"tool_use","id":"t2","name":"ask_user","input":{"question":"Send the email to Asha?","yes_no":true}}`, "tool_use"
	if bytes.Contains(b, []byte("The user answered: yes")) {
		content, stop = `{"type":"text","text":"Sent the email to Asha."}`, "end_turn"
	}
	body := `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-6","stop_reason":"` + stop + `","content":[` + content + `],"usage":{"input_tokens":10000,"output_tokens":1000}}`
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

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
	s := &core.Server{Store: st, Platform: &pretend{locked: true}, Agent: &core.Agent{Log: log.Printf,
		Key:     func() (string, error) { return "test", nil },
		Desktop: func() (core.Desktop, error) { return screen{}, nil },
		Options: []option.RequestOption{option.WithMiddleware(pretendAI)}}, Changed: func() {}, Log: log.Printf}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	must(err)
	h := s.HTTPServer(cert)
	go core.Discovery(context.Background(), core.DiscoveryPort, fp[:16])
	fmt.Println("laptopunlock://pair?" + url.Values{"v": {"1"}, "fp": {fp}, "s": {secret}, "n": {"Test Laptop"},
		"p": {fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)}, "h": {"127.0.0.1"}}.Encode())
	must(h.Serve(tls.NewListener(ln, h.TLSConfig)))
}
