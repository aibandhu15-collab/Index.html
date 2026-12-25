package core

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fake struct {
	calls []string
	in    bool
	open  bool // unlocked
}

func (f *fake) Status() Status            { return Status{Name: "lap", SignedIn: f.in, Locked: !f.open} }
func (f *fake) Unlock() error             { f.calls = append(f.calls, "unlock"); return nil }
func (f *fake) Power(a string) error      { f.calls = append(f.calls, a); return nil }
func (f *fake) Open(t []Target) error     { f.calls = append(f.calls, "open "+t[0].Value); return nil }
func (f *fake) Close(n string) error      { f.calls = append(f.calls, "close "+n); return nil }
func (f *fake) Input(Input) error         { f.calls = append(f.calls, "input"); return nil }
func (f *fake) RunRoutine(r Routine) bool { f.calls = append(f.calls, "run "+r.Name); return f.in }

type phone struct {
	t           *testing.T
	url, id     string
	dev, unlock *ecdsa.PrivateKey
}

func setup(t *testing.T) (*Store, *fake, *phone) {
	st, f := &Store{Dir: t.TempDir()}, &fake{in: true}
	s := &Server{Store: st, Platform: f, Changed: func() {}, Log: t.Logf,
		Agent: &Agent{Key: func() (string, error) { return "", errors.New("no key") }}}
	h := httptest.NewServer(s.Handler())
	t.Cleanup(h.Close)
	a, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	b, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	return st, f, &phone{t: t, url: h.URL, dev: a, unlock: b}
}

func (p *phone) pair(secret string) int {
	d, _ := x509.MarshalPKIXPublicKey(&p.dev.PublicKey)
	u, _ := x509.MarshalPKIXPublicKey(&p.unlock.PublicKey)
	b, _ := json.Marshal(map[string]any{"secret": secret, "name": "Pixel", "deviceKey": d, "unlockKey": u})
	r, err := http.Post(p.url+"/v1/pair", "", bytes.NewReader(b))
	if err != nil {
		p.t.Fatal(err)
	}
	defer r.Body.Close()
	var v struct{ Device string }
	json.NewDecoder(r.Body).Decode(&v)
	if r.StatusCode == 200 {
		p.id = v.Device
	}
	return r.StatusCode
}

func (p *phone) nonce() string {
	r, err := http.Get(p.url + "/v1/nonce")
	if err != nil {
		p.t.Fatal(err)
	}
	defer r.Body.Close()
	var v struct{ Nonce string }
	json.NewDecoder(r.Body).Decode(&v)
	return v.Nonce
}

func (p *phone) send(key, nonce, signed, body string) int {
	k := p.dev
	if key == "unlock" {
		k = p.unlock
	}
	h := sha256.Sum256(SignedMessage(nonce, []byte(signed)))
	sig, _ := ecdsa.SignASN1(rand.Reader, k, h[:])
	q, _ := http.NewRequest("POST", p.url+"/v1/command", strings.NewReader(body))
	q.Header.Set("X-Device", p.id)
	q.Header.Set("X-Key", key)
	q.Header.Set("X-Nonce", nonce)
	q.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(sig))
	r, err := http.DefaultClient.Do(q)
	if err != nil {
		p.t.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode
}

func (p *phone) do(key, body string) int { return p.send(key, p.nonce(), body, body) }

func want(t *testing.T, what string, got, exp int) {
	t.Helper()
	if got != exp {
		t.Errorf("%s: got %d, want %d", what, got, exp)
	}
}

func TestPairing(t *testing.T) {
	st, _, p := setup(t)
	want(t, "no window open", p.pair("x"), 422)
	sec, _ := st.StartPairing(false, time.Now())
	want(t, "wrong secret", p.pair("wrong"), 422)
	want(t, "right secret", p.pair(sec), 200)
	want(t, "reused secret", p.pair(sec), 422)
	sec, _ = st.StartPairing(false, time.Now().Add(-PairWindow-time.Second))
	want(t, "expired secret", p.pair(sec), 422)
	ds, _ := st.Devices()
	want(t, "devices", len(ds), 1)
}

func TestUnlockNeedsBiometricKey(t *testing.T) {
	st, f, p := setup(t)
	u := `{"action":"unlock"}`
	want(t, "unpaired", p.do("unlock", u), 401)
	sec, _ := st.StartPairing(false, time.Now())
	p.pair(sec)
	want(t, "device key alone", p.do("device", u), 403)
	want(t, "device key saves routine", p.do("device", `{"action":"routine.save","routine":{}}`), 403)
	want(t, "device key opens program", p.do("device", `{"action":"open","targets":[{"kind":"app","value":"cmd"}]}`), 403)
	if len(f.calls) != 0 {
		t.Fatalf("something ran: %v", f.calls)
	}
	want(t, "device key locks", p.do("device", `{"action":"lock"}`), 200)
	want(t, "biometric key", p.do("unlock", u), 200)
	f.open = true
	want(t, "device key opens while unlocked", p.do("device", `{"action":"open","targets":[{"kind":"app","value":"calc"}]}`), 200)
	want(t, "unlock always biometric", p.do("device", u), 403)
	want(t, "saving always biometric", p.do("device", `{"action":"routine.save","routine":{}}`), 403)

	n := p.nonce()
	want(t, "tampered body", p.send("unlock", n, `{"action":"status"}`, u), 401)
	want(t, "nonce burned by failure", p.send("unlock", n, u, u), 409)
	n = p.nonce()
	want(t, "first use", p.send("unlock", n, u, u), 200)
	want(t, "replay", p.send("unlock", n, u, u), 409)

	st.RemoveDevice(p.id)
	want(t, "removed phone", p.do("unlock", u), 401)
}

func TestFaceOnlyWhenAllowed(t *testing.T) {
	st, _, p := setup(t)
	sec, _ := st.StartPairing(true, time.Now())
	p.pair(sec)
	want(t, "face allowed at pairing", p.do("device", `{"action":"unlock"}`), 200)
}

func at(s string) time.Time {
	v, err := time.ParseInLocation("2006-01-02 15:04", s, time.UTC)
	if err != nil {
		panic(err)
	}
	return v
}

func morning() Routine {
	return Routine{Name: "Morning", Enabled: true, Trigger: "time", Time: "07:30", Days: []int{1, 2, 3, 4, 5},
		Targets: []Target{{"url", "chatgpt.com"}}, KeepAwakeMin: 60}
}

func TestNext(t *testing.T) {
	r := morning()
	for in, exp := range map[string]string{ // 2026-12-25 is a Friday
		"2026-12-25 07:29": "2026-12-25 07:30",
		"2026-12-25 07:30": "2026-12-28 07:30",
		"2026-12-26 12:00": "2026-12-28 07:30",
	} {
		if got := r.Next(at(in)); !got.Equal(at(exp)) {
			t.Errorf("Next(%s) = %v, want %s", in, got, exp)
		}
	}
	r.Days = []int{5}
	if got := r.Next(at("2026-12-25 08:00")); !got.Equal(at("2027-01-01 07:30")) {
		t.Errorf("weekly: %v", got)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	r.Days = []int{0, 1, 2, 3, 4, 5, 6}
	if got := r.Next(time.Date(2026, 3, 7, 8, 0, 0, 0, ny)); got.Hour() != 7 || got.Minute() != 30 || got.Day() != 8 {
		t.Errorf("across DST: %v", got)
	}
}

func TestScheduler(t *testing.T) {
	st, f := &Store{Dir: t.TempDir()}, &fake{in: true}
	s := &Scheduler{Store: st, Run: f.RunRoutine, Log: t.Logf}
	if _, err := st.SaveRoutine(morning()); err != nil {
		t.Fatal(err)
	}
	step := func(when string, exp int) {
		t.Helper()
		f.calls = nil
		s.Tick(at(when))
		want(t, when, len(f.calls), exp)
	}
	step("2026-12-24 12:00", 0) // first ever tick never runs old ones
	step("2026-12-25 07:29", 0)
	step("2026-12-25 07:30", 1)
	step("2026-12-25 07:31", 0)
	step("2026-12-28 09:00", 1) // woke late: catch up
	step("2026-12-29 15:00", 0) // far too late: skip
	f.in = false
	step("2026-12-30 07:30", 1) // tried, nobody signed in
	f.in = true
	step("2026-12-30 07:45", 1) // runs once someone is
	step("2026-12-30 07:46", 0)
}

func TestTargets(t *testing.T) {
	good := map[Target]string{
		{"url", "chatgpt.com"}:                 "https://chatgpt.com",
		{"url", "https://a.b/c?d=e f"}:         "https://a.b/c?d=e%20f",
		{"app", `C:\Program Files\x\word.exe`}: `C:\Program Files\x\word.exe`,
	}
	for in, exp := range good {
		if err := in.Validate(); err != nil || in.Value != exp {
			t.Errorf("%v: %v %v", exp, in.Value, err)
		}
	}
	for _, in := range []Target{{"url", "file:///c:/x"}, {"url", `x.com" --flag`}, {"url", "javascript://x"},
		{"app", `\\evil\share\x.exe`}, {"app", "a\nb"}, {"app", ""}, {"sh", "x"}} {
		if err := in.Validate(); err == nil {
			t.Errorf("accepted %v", in)
		}
	}
}

func TestIdentityIsStable(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	_, a, err := st.Identity()
	_, b, err2 := st.Identity()
	if err != nil || err2 != nil || a != b || len(a) != 64 {
		t.Fatal(a, b, err, err2)
	}
}

func TestDiscoveryAnswersOnlyForItsOwnID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l, _ := net.ListenPacket("udp4", "127.0.0.1:0") // pick a free port
	addr := l.LocalAddr().(*net.UDPAddr)
	l.Close()
	go Discovery(ctx, addr.Port, "abc")
	time.Sleep(100 * time.Millisecond)
	ask := func(q string) string {
		c, err := net.Dial("udp4", addr.String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(300 * time.Millisecond))
		c.Write([]byte(q))
		b := make([]byte, 99)
		n, _ := c.Read(b)
		return string(b[:n])
	}
	if a := ask("LAPTOPUNLOCK?abc"); a != "LAPTOPUNLOCK!abc" {
		t.Error(a)
	}
	if a := ask("LAPTOPUNLOCK?xyz"); a != "" {
		t.Error(a)
	}
}

func TestResolveEverydayNames(t *testing.T) {
	for in, exp := range map[string]Target{
		"open file manager":     {"app", "explorer"},
		"File  Manager":         {"app", "explorer"},
		"Open the calculator":   {"app", "calc"},
		"open my downloads":     {"app", "shell:Downloads"},
		"ChatGPT":               {"url", "https://chatgpt.com"},
		"open youtube.com":      {"url", "https://youtube.com"},
		"open notepad":          {"app", "notepad"},
		"notepad":               {"app", "notepad"},
		`C:\open me\Open x.txt`: {"app", `C:\open me\Open x.txt`},
		"open plan.xlsx":        {"app", "open plan.xlsx"},
	} {
		got := Target{"app", in}.Resolve()
		if got != exp {
			t.Errorf("%q: got %v want %v", in, got, exp)
		}
		if err := got.Validate(); err != nil {
			t.Errorf("%q: %v", in, err)
		}
	}
}
