package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"laptopunlock/core"
)

var (
	enumChildWindows    = user32.NewProc("EnumChildWindows")
	getWindow           = user32.NewProc("GetWindow")
	getWindowLong       = user32.NewProc("GetWindowLongPtrW")
	getWindowText       = user32.NewProc("GetWindowTextW")
	isIconic            = user32.NewProc("IsIconic")
	postMessage         = user32.NewProc("PostMessageW")
	setForegroundWindow = user32.NewProc("SetForegroundWindow")
	showWindow          = user32.NewProc("ShowWindow")
	dwmGetAttribute     = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmGetWindowAttribute")
)

// helperError is how a helper tells the service what went wrong: its exit code.
type helperError uint32

const (
	notOpen helperError = iota + 10
	stillOpen
	closeRefused
	tabUnreachable
)

func (e helperError) Error() string { return fmt.Sprintf("helper error %d", uint32(e)) }

func exitCode(err error) int {
	var h helperError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &h):
		return int(h)
	}
	return 1
}

func (s *service) Close(name string) error {
	w, p, err := launch(false, "close")
	if err != nil {
		return err
	}
	defer windows.CloseHandle(p)
	_, err = w.Write([]byte(name))
	w.Close()
	if err != nil {
		return err
	}
	if ev, err := windows.WaitForSingleObject(p, 10000); err != nil || ev != windows.WAIT_OBJECT_0 {
		return errors.New("closing did not finish on the laptop")
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p, &code); err != nil {
		return err
	}
	switch helperError(code) {
	case 0:
		return nil
	case notOpen:
		return fmt.Errorf("I could not find %q open on the laptop. For a website, its tab must be the one showing in the browser", name)
	case stillOpen:
		return fmt.Errorf("%q is still open. It may be asking whether to save; look at the laptop", name)
	case closeRefused:
		return fmt.Errorf("Windows does not allow closing %q from the phone; close it on the laptop", name)
	case tabUnreachable:
		return errors.New("could not bring the browser to the front; click on it once and try again")
	}
	return errors.New("closing failed on the laptop")
}

// ---- helper side ----

func titleOf(h windows.HWND) string {
	var b [512]uint16
	n, _, _ := getWindowText.Call(uintptr(h), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	return windows.UTF16ToString(b[:n])
}

func classOf(h windows.HWND) string {
	var b [256]uint16
	n, _ := windows.GetClassName(h, &b[0], int32(len(b)))
	return windows.UTF16ToString(b[:max(n, 0)])
}

func programName(h windows.HWND) string {
	return strings.TrimSuffix(strings.ToLower(filepath.Base(programOf(uintptr(h)))), ".exe")
}

// Go never frees callbacks, so there is one of each.
var (
	collected []windows.HWND
	collect   = syscall.NewCallback(func(h windows.HWND, _ uintptr) uintptr { collected = append(collected, h); return 1 })
)

// appWindows lists what a person would call an open window, front to back.
func appWindows() (hs []windows.HWND, ws []core.Window) {
	collected = nil
	windows.EnumWindows(collect, nil)
	all := collected
	for _, h := range all {
		const owner, exStyle, toolWindow, cloaked = 4, -20, 0x80, 14
		if o, _, _ := getWindow.Call(uintptr(h), owner); o != 0 || !windows.IsWindowVisible(h) {
			continue
		}
		idx := exStyle
		if ex, _, _ := getWindowLong.Call(uintptr(h), uintptr(idx)); ex&toolWindow != 0 {
			continue
		}
		var hidden uint32 // sleeping store apps keep an invisible window
		if r, _, _ := dwmGetAttribute.Call(uintptr(h), cloaked, uintptr(unsafe.Pointer(&hidden)), 4); r == 0 && hidden != 0 {
			continue
		}
		w := core.Window{Title: titleOf(h), Program: programName(h)}
		class := classOf(h)
		// The desktop and taskbar belong to explorer too and must stay.
		if w.Title == "" || class == "Progman" || class == "WorkerW" || w.Program == "explorer" && class != "CabinetWClass" && class != "ExploreWClass" {
			continue
		}
		if w.Program == "applicationframehost" { // store apps such as Camera live inside this frame
			collected = nil
			enumChildWindows.Call(uintptr(h), collect, 0)
			for _, c := range collected {
				if p := programName(c); p != w.Program && classOf(c) == "Windows.UI.Core.CoreWindow" {
					w.Program = p
					break
				}
			}
		}
		hs, ws = append(hs, h), append(ws, w)
	}
	return
}

func waitUntil(limit time.Duration, ok func() bool) bool {
	for end := time.Now().Add(limit); ; time.Sleep(50 * time.Millisecond) {
		if ok() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// closeNamed asks windows to close, as their X button does, so programs can
// still offer to save. Nothing is ever forced.
func closeNamed(name string) error {
	hs, ws := appWindows()
	pick, tab := core.ToClose(name, ws)
	if len(pick) == 0 {
		return notOpen
	}
	if tab {
		return closeTab(hs[pick[0]])
	}
	const wmClose = 0x10
	var refused bool
	for _, i := range pick {
		if r, _, _ := postMessage.Call(uintptr(hs[i]), wmClose, 0, 0); r == 0 && windows.IsWindow(hs[i]) {
			refused = true
		}
	}
	if refused {
		return closeRefused
	}
	gone := func() bool {
		for _, i := range pick {
			if windows.IsWindow(hs[i]) && windows.IsWindowVisible(hs[i]) {
				// Store apps can leave their empty frame behind, hidden.
				var hidden uint32
				if r, _, _ := dwmGetAttribute.Call(uintptr(hs[i]), 14, uintptr(unsafe.Pointer(&hidden)), 4); r != 0 || hidden == 0 {
					return false
				}
			}
		}
		return true
	}
	if !waitUntil(5*time.Second, gone) {
		return stillOpen
	}
	return nil
}

func closeTab(h windows.HWND) error {
	if r, _, _ := isIconic.Call(uintptr(h)); r != 0 {
		showWindow.Call(uintptr(h), windows.SW_RESTORE)
	}
	mouse(0, 0, 0, 0x1) // Windows lets only a program with recent input switch windows
	setForegroundWindow.Call(uintptr(h))
	// Never press the keys unless they are sure to reach the browser.
	if !waitUntil(time.Second, func() bool { return windows.GetForegroundWindow() == h }) {
		return tabUnreachable
	}
	before := titleOf(h)
	pressKeys(keys["closetab"])
	if !waitUntil(4*time.Second, func() bool { return !windows.IsWindow(h) || !windows.IsWindowVisible(h) || titleOf(h) != before }) {
		return stillOpen
	}
	return nil
}
