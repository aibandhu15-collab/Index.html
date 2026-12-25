package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"laptopunlock/core"
)

const serviceName = "LaptopUnlock"

func stateDir() string {
	return filepath.Join(knownFolder(windows.FOLDERID_ProgramData), "LaptopUnlock")
}

type service struct {
	store *core.Store
	sched *core.Scheduler
	creds *credServer
	input inputHelper
	awake chan time.Duration
	wake  chan struct{} // schedule changed
}

func newService() *service {
	s := &service{store: &core.Store{Dir: stateDir()}, creds: &credServer{sddl: systemOnly},
		awake: make(chan time.Duration, 4), wake: make(chan struct{}, 1)}
	s.sched = &core.Scheduler{Store: s.store, Run: s.RunRoutine, Log: log.Printf}
	return s
}

func openLog() {
	p := filepath.Join(stateDir(), "service.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 1<<20 {
		os.Rename(p, p+".old")
	}
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		log.SetOutput(f)
	}
}

// Execute is the Windows service entry point.
func (s *service) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	openLog()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.start(ctx); err != nil {
		log.Printf("cannot start: %v", err)
		return true, 1
	}
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange | svc.AcceptPowerEvent}
	for c := range req {
		switch c.Cmd {
		case svc.Interrogate:
			st <- c.CurrentStatus
		case svc.SessionChange:
			if c.EventType == windows.WTS_SESSION_LOGON {
				go func() {
					time.Sleep(8 * time.Second) // let the desktop finish loading
					s.sched.SignedIn()
				}()
			}
		case svc.PowerEvent:
			s.reschedule()
		case svc.Stop, svc.Shutdown:
			st <- svc.Status{State: svc.StopPending}
			return false, 0
		}
	}
	return false, 0
}

func (s *service) reschedule() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *service) start(ctx context.Context) error {
	cert, fp, err := s.store.Identity()
	if err != nil {
		return err
	}
	if err := s.creds.listen(ctx); err != nil {
		return fmt.Errorf("lock screen pipe: %w", err)
	}
	ln, err := net.Listen("tcp4", fmt.Sprintf(":%d", core.Port))
	if err != nil {
		return err
	}
	srv := &core.Server{Store: s.store, Platform: s, Agent: s.newAgent(), Changed: s.reschedule, Log: log.Printf}
	h := srv.HTTPServer(cert)
	go func() {
		if err := h.ServeTLS(ln, "", ""); ctx.Err() == nil {
			log.Printf("server stopped: %v", err)
		}
	}()
	go func() { <-ctx.Done(); h.Close() }()
	go core.Discovery(ctx, core.DiscoveryPort, fp[:16])
	go s.keepAwake(ctx)
	go s.scheduleLoop(ctx)
	log.Printf("started")
	return nil
}

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	createWaitableTimer     = kernel32.NewProc("CreateWaitableTimerW")
	setWaitableTimer        = kernel32.NewProc("SetWaitableTimer")
	cancelWaitableTimer     = kernel32.NewProc("CancelWaitableTimer")
	setThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
)

const wakeEarly = 45 * time.Second

func (s *service) scheduleLoop(ctx context.Context) {
	timer, _, err := createWaitableTimer.Call(0, 0, 0)
	if timer == 0 {
		log.Printf("no wake timer: %v", err)
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	var armed time.Time
	for {
		now := time.Now()
		s.sched.Tick(now)
		rs, err := s.store.Routines()
		if err != nil {
			log.Printf("reading routines: %v", err)
		}
		next := core.NextWake(rs, now)
		if !armed.IsZero() && now.After(armed.Add(-wakeEarly)) && now.Before(armed) {
			s.stayAwake(5 * time.Minute) // woken for a routine: don't doze off before it
		}
		if timer != 0 && !next.Equal(armed) {
			armed = next
			if next.IsZero() {
				cancelWaitableTimer.Call(timer)
			} else {
				ft := windows.NsecToFiletime(next.Add(-wakeEarly).UnixNano())
				if r, _, err := setWaitableTimer.Call(timer, uintptr(unsafe.Pointer(&ft)), 0, 0, 0, 1); r == 0 {
					log.Printf("wake timer: %v", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
	}
}

func (s *service) stayAwake(d time.Duration) {
	select {
	case s.awake <- d:
	default:
	}
}

// keepAwake owns the thread whose execution state stops the laptop sleeping.
func (s *service) keepAwake(ctx context.Context) {
	runtime.LockOSThread()
	const continuous, system = 0x80000000, 0x1
	var until time.Time
	for {
		wait := time.Hour
		if left := time.Until(until); left > 0 {
			setThreadExecutionState.Call(continuous | system)
			wait = left
		} else {
			setThreadExecutionState.Call(continuous)
		}
		select {
		case <-ctx.Done():
			return
		case d := <-s.awake:
			if t := time.Now().Add(d); t.After(until) {
				until = t
			}
		case <-time.After(wait):
		}
	}
}

// ---- core.Platform ----

func (s *service) Status() core.Status {
	name, _ := os.Hostname()
	in, locked := sessionState()
	_, err := os.Stat(filepath.Join(s.store.Dir, credFile))
	_, noKey := os.Stat(filepath.Join(s.store.Dir, aiFile))
	st := core.Status{AI: noKey == nil, Name: name, SignedIn: in, Locked: locked, PasswordStored: err == nil, MACs: []string{}}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if len(i.HardwareAddr) == 6 && i.Flags&net.FlagLoopback == 0 && i.Flags&net.FlagUp != 0 {
			st.MACs = append(st.MACs, i.HardwareAddr.String())
		}
	}
	return st
}

func (s *service) Unlock() error {
	if in, locked := sessionState(); in && !locked {
		return nil
	}
	c, err := loadCredential(s.store.Dir)
	if err != nil {
		return err
	}
	// Turn the screen on and dismiss the lock picture, so Windows loads the plug-in.
	if err := runInSession(true, "nudge"); err != nil {
		log.Printf("waking the lock screen: %v", err)
	}
	if err := s.creds.deliver(c, 15*time.Second); err != nil {
		return err
	}
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		if in, locked := sessionState(); in && !locked {
			return nil
		}
		if s.creds.rejected() {
			// Stop here: repeated wrong passwords could lock the Windows account.
			os.Remove(filepath.Join(s.store.Dir, credFile))
			return fmt.Errorf("Windows rejected the saved password (was it changed?); open Laptop Unlock on the laptop and save it again")
		}
	}
	return fmt.Errorf("the laptop got the approval but has not unlocked yet; check its screen")
}

func (s *service) Power(a string) error {
	switch a {
	case "lock":
		return runInSession(false, "lock")
	case "sleep":
		go func() { time.Sleep(time.Second); suspend() }() // answer the phone first
		return nil
	case "restart":
		return runHidden("shutdown.exe", "/r", "/t", "5")
	default:
		return runHidden("shutdown.exe", "/s", "/t", "5")
	}
}

type openJob struct {
	Targets []core.Target
	Fresh   bool
}

func (s *service) open(j openJob) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	in, err := startInSession(false, "open")
	if err != nil {
		return err
	}
	defer in.Close()
	_, err = in.Write(b)
	return err
}

// Open waits for the result, so the phone never claims something opened when it did not.
func (s *service) Open(t []core.Target) error {
	b, err := json.Marshal(openJob{Targets: t})
	if err != nil {
		return err
	}
	w, p, err := launch(false, "open")
	if err != nil {
		return err
	}
	defer windows.CloseHandle(p)
	_, err = w.Write(b)
	w.Close()
	if err != nil {
		return err
	}
	// Still busy after this long means Windows found it and it is slow to start.
	if ev, err := windows.WaitForSingleObject(p, 10000); err != nil || ev != windows.WAIT_OBJECT_0 {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p, &code); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the laptop could not find %q; try a program name like excel, or a website", t[0].Value)
	}
	return nil
}

func (s *service) RunRoutine(r core.Routine) bool {
	s.stayAwake(time.Duration(r.KeepAwakeMin) * time.Minute)
	if in, _ := sessionState(); !in {
		return false
	}
	if err := s.open(openJob{r.Targets, r.FreshBrowser}); err != nil {
		log.Printf("routine %q: %v", r.Name, err)
		return false
	}
	log.Printf("routine %q ran", r.Name)
	return true
}

// inputHelper keeps one process in the user's session for mouse and keyboard.
type inputHelper struct {
	mu sync.Mutex
	w  io.WriteCloser
	id uint32
}

func (s *service) Input(i core.Input) error {
	if in, locked := sessionState(); !in || locked {
		return fmt.Errorf("unlock the laptop first")
	}
	b, err := json.Marshal(i)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	h := &s.input
	h.mu.Lock()
	defer h.mu.Unlock()
	sess := windows.WTSGetActiveConsoleSessionId()
	if h.w != nil && h.id == sess {
		if _, err := h.w.Write(b); err == nil {
			return nil
		}
	}
	if h.w != nil {
		h.w.Close()
		h.w = nil
	}
	w, err := startInSession(false, "input")
	if err != nil {
		return err
	}
	h.w, h.id = w, sess
	_, err = w.Write(b)
	return err
}

func hiddenError(out []byte, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
}
