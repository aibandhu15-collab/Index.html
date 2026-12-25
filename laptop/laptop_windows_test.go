package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"laptopunlock/core"
)

func hex16(s string) (o string) {
	for _, u := range utf16.Encode([]rune(s)) {
		o += fmt.Sprintf("%04x", u)
	}
	return
}

func TestPluginReceivesSignIn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &credServer{sddl: "D:P(A;;GA;;;WD)"} // this test does not run as SYSTEM
	if err := c.listen(ctx); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("credprovider/harness.exe", "credprovider/LaptopUnlockProvider.dll")
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(out)
	line := func() string { s, _ := r.ReadString('\n'); return strings.TrimSpace(s) }
	if l := line(); l != "ready" {
		t.Fatal(l)
	}
	cr := credential{"LAP", "zoë", "pä$$ wörd €😀"}
	if err := c.deliver(cr, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if l, want := line(), "got "+hex16(cr.Domain)+" "+hex16(cr.User)+" "+hex16(cr.Password); l != want {
		t.Fatalf("got %q want %q", l, want)
	}
	if l := line(); l != "done" {
		t.Fatal(l)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if !c.rejected() {
		t.Error("failure was not reported back")
	}
	if err := c.deliver(cr, 300*time.Millisecond); err == nil {
		t.Error("delivered with no lock screen")
	}
}

// The real pipe must turn away anything that is not SYSTEM, like this test.
func TestPipeIsSystemOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newService().creds
	if err := c.listen(ctx); err != nil {
		t.Fatal(err)
	}
	if windows.NewLazySystemDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil {
		t.Skip("Wine does not enforce pipe permissions; run this on Windows")
	}
	if f, err := os.OpenFile(pipeName, os.O_RDWR, 0); err == nil {
		f.Close()
		t.Fatal("ordinary process could open the pipe")
	}
}

func TestCredentialRoundTrip(t *testing.T) {
	st := &core.Store{Dir: t.TempDir()}
	in := credential{"D", "U", "secret-pässword"}
	if err := saveCredential(st, in); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(st.Dir + "/" + credFile)
	if strings.Contains(string(b), "secret") {
		t.Error("password stored in clear")
	}
	if got, err := loadCredential(st.Dir); err != nil || got != in {
		t.Fatal(got, err)
	}
}

func TestServiceStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newService()
	s.store.Dir = t.TempDir()
	if err := s.start(ctx); err != nil {
		t.Fatal(err)
	}
	_, fp, _ := s.store.Identity()
	h := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	r, err := h.Get(fmt.Sprintf("https://127.0.0.1:%d/v1/nonce", core.Port))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	sum := sha256.Sum256(r.TLS.PeerCertificates[0].Raw)
	if r.StatusCode != 200 || !strings.Contains(string(b), "nonce") || hex.EncodeToString(sum[:]) != fp {
		t.Fatal(r.Status, string(b))
	}
}

func TestInputStructSize(t *testing.T) {
	if unsafe.Sizeof(mouseInput{}) != 40 || unsafe.Sizeof(keyInput{}) != 40 {
		t.Fatal(unsafe.Sizeof(mouseInput{}), unsafe.Sizeof(keyInput{}))
	}
}

func TestOpenReportsMissingPrograms(t *testing.T) {
	if unsafe.Sizeof(shellExecuteInfo{}) != 112 {
		t.Fatal(unsafe.Sizeof(shellExecuteInfo{}))
	}
	if err := openTargets(openJob{Targets: []core.Target{{Kind: "app", Value: "no such program"}}}); err == nil {
		t.Error("missing program reported as opened")
	}
	if err := openTargets(openJob{Targets: []core.Target{{Kind: "app", Value: "open command prompt"}}}); err != nil {
		t.Error(err)
	}
}
