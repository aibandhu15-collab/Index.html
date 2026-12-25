package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	wtsapi32        = windows.NewLazySystemDLL("wtsapi32.dll")
	wtsQuerySession = wtsapi32.NewProc("WTSQuerySessionInformationW")
	powrprof        = windows.NewLazySystemDLL("powrprof.dll")
	setSuspendState = powrprof.NewProc("SetSuspendState")
)

func querySession(session uint32, class uintptr, use func(p unsafe.Pointer, n uint32)) bool {
	var buf unsafe.Pointer
	var n uint32
	r, _, _ := wtsQuerySession.Call(0, uintptr(session), class, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n)))
	if r == 0 || buf == nil {
		return false
	}
	defer windows.WTSFreeMemory(uintptr(buf))
	use(buf, n)
	return true
}

func querySessionString(session uint32, class uintptr) (s string) {
	querySession(session, class, func(p unsafe.Pointer, _ uint32) { s = windows.UTF16PtrToString((*uint16)(p)) })
	return
}

const (
	wtsUserName      = 5
	wtsDomainName    = 7
	wtsSessionInfoEx = 25
)

// sessionState reports whether somebody is signed in at the laptop's own
// screen, and whether that session is locked.
func sessionState() (signedIn, locked bool) {
	id := windows.WTSGetActiveConsoleSessionId()
	if id == 0xFFFFFFFF || querySessionString(id, wtsUserName) == "" {
		return false, true
	}
	// WTSINFOEXW: Level, padding, then SessionId, SessionState, SessionFlags.
	locked = true
	querySession(id, wtsSessionInfoEx, func(p unsafe.Pointer, n uint32) {
		if n >= 20 {
			locked = (*[5]int32)(p)[4] != 1 // WTS_SESSIONSTATE_UNLOCK
		}
	})
	return true, locked
}

func sessionToken(system bool) (windows.Token, error) {
	id := windows.WTSGetActiveConsoleSessionId()
	if !system {
		var t windows.Token
		if err := windows.WTSQueryUserToken(id, &t); err != nil {
			return 0, errors.New("nobody is signed in on the laptop yet; unlock it first")
		}
		return t, nil
	}
	var self, dup windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &self); err != nil {
		return 0, err
	}
	defer self.Close()
	if err := windows.DuplicateTokenEx(self, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		return 0, err
	}
	if err := windows.SetTokenInformation(dup, windows.TokenSessionId, (*byte)(unsafe.Pointer(&id)), 4); err != nil {
		dup.Close()
		return 0, err
	}
	return dup, nil
}

// launch starts "<this exe> helper <verb>" on the visible desktop: as the
// signed-in user, or as SYSTEM on the lock screen.
func launch(system bool, verb string) (*os.File, windows.Handle, error) {
	return launchTo(system, verb, 0)
}

// launchTo also gives the helper somewhere to write its answers.
func launchTo(system bool, verb string, stdout windows.Handle) (*os.File, windows.Handle, error) {
	tok, err := sessionToken(system)
	if err != nil {
		return nil, 0, err
	}
	defer tok.Close()
	exe, err := os.Executable()
	if err != nil {
		return nil, 0, err
	}
	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, tok, false); err != nil {
		return nil, 0, err
	}
	defer windows.DestroyEnvironmentBlock(env)
	r, w, err := os.Pipe()
	if err != nil {
		return nil, 0, err
	}
	defer r.Close()
	stdin := windows.Handle(r.Fd())
	fail := func(err error) (*os.File, windows.Handle, error) { w.Close(); return nil, 0, err }
	give := []windows.Handle{stdin}
	if stdout != 0 {
		give = append(give, stdout)
	}
	for _, h := range give {
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return fail(err)
		}
	}
	// Hand over these handles only, not every inheritable handle we own.
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fail(err)
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&give[0]), uintptr(len(give))*unsafe.Sizeof(stdin)); err != nil {
		return fail(err)
	}
	desk := `winsta0\default`
	if system {
		desk = `winsta0\winlogon`
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop, _ = windows.UTF16PtrFromString(desk)
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput = stdin, stdout
	cmd, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{exe, "helper", verb}))
	if err != nil {
		return fail(err)
	}
	var pi windows.ProcessInformation
	err = windows.CreateProcessAsUser(tok, nil, cmd, nil, nil, true,
		windows.CREATE_NO_WINDOW|windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT, env, nil, &si.StartupInfo, &pi)
	if err != nil {
		return fail(err)
	}
	windows.CloseHandle(pi.Thread)
	return w, pi.Process, nil
}

func startInSession(system bool, verb string) (*os.File, error) {
	w, p, err := launch(system, verb)
	if err == nil {
		windows.CloseHandle(p)
	}
	return w, err
}

// runInSession waits for the helper and reports its failure.
func runInSession(system bool, verb string) error {
	w, p, err := launch(system, verb)
	if err != nil {
		return err
	}
	w.Close()
	defer windows.CloseHandle(p)
	if ev, err := windows.WaitForSingleObject(p, 10000); err != nil || ev != windows.WAIT_OBJECT_0 {
		return errors.New(verb + " did not finish")
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p, &code); err != nil {
		return err
	}
	if code != 0 {
		return errors.New(verb + " failed on the laptop")
	}
	return nil
}

func runHidden(name string, args ...string) error {
	c := exec.Command(name, args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := c.CombinedOutput()
	return hiddenError(out, err)
}

func suspend() {
	var t windows.Token
	if windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &t) == nil {
		defer t.Close()
		tp := windows.Tokenprivileges{PrivilegeCount: 1}
		name, _ := windows.UTF16PtrFromString("SeShutdownPrivilege")
		windows.LookupPrivilegeValue(nil, name, &tp.Privileges[0].Luid)
		tp.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
		windows.AdjustTokenPrivileges(t, false, &tp, 0, nil, nil)
	}
	setSuspendState.Call(0, 0, 0) // sleep, not forced, wake timers stay on
}
