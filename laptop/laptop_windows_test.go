package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/jpeg"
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

func TestScreenHelper(t *testing.T) {
	ask := func(a core.Act) core.ActResult {
		t.Helper()
		b, _ := json.Marshal(a)
		var out bytes.Buffer
		if err := screenHelper(bytes.NewReader(append(b, '\n')), &out); err != nil {
			t.Fatal(err)
		}
		var r core.ActResult
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err, out.String())
		}
		return r
	}
	s := screenNow()
	r := ask(core.Act{Op: "screenshot"})
	img, err := jpeg.Decode(bytes.NewReader(r.JPEG))
	if err != nil || img.Bounds().Dx() != s.shotW || img.Bounds().Dy() != s.shotH {
		t.Fatal(r.Error, err, s)
	}
	at := &core.Point{X: s.shotW / 2, Y: s.shotH / 3}
	if r := ask(core.Act{Op: "move", At: at}); r.Error != "" {
		t.Fatal(r.Error)
	}
	var x, y int
	if fmt.Sscanf(ask(core.Act{Op: "cursor"}).Text, "X=%d, Y=%d", &x, &y); x < at.X-2 || x > at.X+2 || y < at.Y-2 || y > at.Y+2 {
		t.Error("mouse went to", x, y, "not", *at)
	}
	if r := ask(core.Act{Op: "zoom", At: &core.Point{X: 10, Y: 10}, To: &core.Point{X: 60, Y: 40}}); len(r.JPEG) == 0 {
		t.Error(r.Error)
	}
	if ask(core.Act{Op: "click", At: &core.Point{X: s.shotW + 50, Y: 1}, Button: "left", Count: 1}).Error == "" {
		t.Error("clicked outside the screen")
	}
}

func TestScaling(t *testing.T) {
	w, h := fit(1920, 1080)
	s := screenSize{1920, 1080, w, h}
	if w != 1366 || h != 768 {
		t.Error(w, h)
	}
	if x, y, err := s.real(core.Point{X: 683, Y: 384}); err != nil || x != 960 || y != 540 {
		t.Error(x, y, err)
	}
	if x, y, err := s.real(core.Point{X: 1366, Y: 768}); err != nil || x != 1919 || y != 1079 {
		t.Error(x, y, err)
	}
}

func TestChords(t *testing.T) {
	for in, want := range map[string]string{"Return": "[13]", "ctrl+s": "[17 83]", "alt+Tab": "[18 9]", "ctrl+shift+Escape": "[17 16 27]", "super": "[91]",
		"F5": "[116]", "Page_Down": "[34]", "ctrl++": "[17 187]", "super+d": "[91 68]"} {
		if got, err := chord(in); err != nil || fmt.Sprint(got) != want {
			t.Error(in, got, err)
		}
	}
	for _, bad := range []string{"", "super+r", "win+x", "super+l", "hello", "F99"} {
		if got, err := chord(bad); err == nil {
			t.Error("allowed", bad, got)
		}
	}
}

func TestAIKeyIsEncrypted(t *testing.T) {
	st := &core.Store{Dir: t.TempDir()}
	if b, err := loadSecret(st.Dir, aiFile); b != nil || err != nil {
		t.Fatal(b, err)
	}
	if err := saveSecret(st, aiFile, []byte("sk-ant-test")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(st.Dir + "/" + aiFile)
	if b, err := loadSecret(st.Dir, aiFile); err != nil || string(b) != "sk-ant-test" || strings.Contains(string(raw), "sk-ant") {
		t.Fatal(string(b), err)
	}
}

// The service starts this same program as its helper.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "helper" {
		os.Exit(exitCode(helper(os.Args[2])))
	}
	os.Exit(m.Run())
}

func TestServiceDrivesDesktop(t *testing.T) {
	s := newService()
	d, err := s.newDesktop()
	if err != nil {
		t.Skip("no signed-in session to test in: ", err)
	}
	defer d.Close()
	d.away = func() bool { return false } // Wine cannot tell
	do := func(a core.Act) core.ActResult {
		t.Helper()
		r, err := d.Do(context.Background(), a)
		if err != nil || r.Error != "" {
			t.Fatal(a, err, r.Error)
		}
		return r
	}
	np := exec.Command("notepad.exe")
	if err := np.Start(); err != nil {
		t.Fatal(err)
	}
	defer np.Process.Kill()
	time.Sleep(3 * time.Second)
	do(core.Act{Op: "type", Text: "Namaste from the AI: नमस्ते ₹50\nsecond line"})
	do(core.Act{Op: "key", Text: "ctrl+a", Count: 1})
	time.Sleep(500 * time.Millisecond)
	r := do(core.Act{Op: "screenshot"})
	if len(r.JPEG) == 0 {
		t.Fatal("no picture")
	}
	if p := os.Getenv("SHOT"); p != "" {
		os.WriteFile(p, r.JPEG, 0o644)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	if _, err := d.Do(ctx, core.Act{Op: "hold", Text: "shift", Millis: 5000}); err == nil || time.Since(start) > 2*time.Second {
		t.Error("stopping took", time.Since(start), err)
	}
}

func TestCloseByName(t *testing.T) {
	if err := closeNamed("notepad"); err != notOpen {
		t.Fatal("before opening:", err)
	}
	s := &service{}
	if err := s.Open([]core.Target{{Kind: "app", Value: "notepad"}}); err != nil {
		t.Skip("no signed-in session to test in: ", err)
	}
	isOpen := func() bool { _, ws := appWindows(); p, _ := core.ToClose("notepad", ws); return len(p) > 0 }
	if !waitUntil(8*time.Second, isOpen) {
		t.Fatal("notepad did not open")
	}
	if err := s.Close("notepad"); err != nil {
		t.Fatal(err)
	}
	if isOpen() {
		t.Error("reported closed but is open")
	}
	if err := s.Close("notepad"); err == nil || !strings.Contains(err.Error(), "could not find") {
		t.Error(err)
	}
	// Unsaved work: it asks, and we say so.
	s.Open([]core.Target{{Kind: "app", Value: "notepad"}})
	waitUntil(8*time.Second, isOpen)
	time.Sleep(time.Second)
	sendInput(core.Input{Text: "unsaved"})
	time.Sleep(500 * time.Millisecond)
	if err := s.Close("notepad"); err == nil || !strings.Contains(err.Error(), "save") {
		t.Error("unsaved:", err)
	}
	pressKeys(keys["right"]) // No
	pressKeys(keys["enter"])
	if !waitUntil(3*time.Second, func() bool { return !isOpen() }) {
		runHidden("taskkill.exe", "/F", "/IM", "notepad.exe")
	}
}
