package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"laptopunlock/core"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	sendInputProc    = user32.NewProc("SendInput")
	lockWorkStation  = user32.NewProc("LockWorkStation")
	openInputDesktop = user32.NewProc("OpenInputDesktop")
	setThreadDesktop = user32.NewProc("SetThreadDesktop")
)

// helper runs inside the visible session, started by the service.
func helper(verb string) error {
	switch verb {
	case "lock":
		if r, _, err := lockWorkStation.Call(); r == 0 {
			return err
		}
		return nil
	case "nudge":
		return nudge()
	case "open":
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		if err != nil {
			return err
		}
		var j openJob
		if err := json.Unmarshal(b, &j); err != nil {
			return err
		}
		return openTargets(j)
	case "input":
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			var i core.Input
			if json.Unmarshal(sc.Bytes(), &i) == nil {
				sendInput(i)
			}
		}
		return sc.Err()
	case "close":
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 1000))
		if err != nil {
			return err
		}
		return closeNamed(string(b))
	case "agent":
		return screenHelper(os.Stdin, os.Stdout)
	}
	return errors.New("unknown helper")
}

// shellExecuteInfo is SHELLEXECUTEINFOW (112 bytes on 64-bit Windows).
type shellExecuteInfo struct {
	size, mask                uint32
	hwnd                      uintptr
	verb, file, params, dir   *uint16
	show                      int32
	inst, idList, class, hkey uintptr
	hotKey                    uint32
	icon, process             uintptr
}

var shellExecuteEx = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

// shellOpen fails quietly, with no error box on the laptop: the phone reports it.
func shellOpen(file, args string) error {
	f, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	const noAsync, noUI = 0x100, 0x400
	i := shellExecuteInfo{mask: noAsync | noUI, file: f, show: windows.SW_SHOWNORMAL}
	i.size = uint32(unsafe.Sizeof(i))
	if args != "" {
		if i.params, err = windows.UTF16PtrFromString(args); err != nil {
			return err
		}
	}
	if r, _, err := shellExecuteEx.Call(uintptr(unsafe.Pointer(&i))); r == 0 {
		return err
	}
	return nil
}

func openTargets(j openJob) error {
	var urls []string
	var first error
	runtime.LockOSThread()
	windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED)
	for i := range j.Targets {
		j.Targets[i] = j.Targets[i].Resolve()
		t := &j.Targets[i]
		if err := t.Validate(); err != nil {
			return err
		}
		if t.Kind == "url" {
			urls = append(urls, `"`+t.Value+`"`)
		}
	}
	if j.Fresh {
		// Without /F Chrome closes normally and can still ask about unsaved work.
		if runHidden("taskkill.exe", "/IM", "chrome.exe") == nil {
			time.Sleep(3 * time.Second)
		}
	}
	if len(urls) > 0 {
		// All pages in one new Chrome window; default browser if there is no Chrome.
		if err := shellOpen("chrome.exe", "--new-window "+strings.Join(urls, " ")); err != nil {
			for _, u := range urls {
				if err := shellOpen(strings.Trim(u, `"`), ""); err != nil && first == nil {
					first = err
				}
			}
		}
	}
	for _, t := range j.Targets {
		if t.Kind == "app" {
			if err := shellOpen(t.Value, ""); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

// INPUT for 64-bit Windows (40 bytes); the two variants share the same space.
type mouseInput struct {
	typ   uint32
	_     uint32
	dx    int32
	dy    int32
	data  int32
	flags uint32
	time  uint32
	_     uint32
	extra uintptr
}

type keyInput struct {
	typ   uint32
	_     uint32
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	_     uint32
	extra uintptr
	_     uint64
}

func mouse(dx, dy, data int32, flags uint32) bool {
	m := mouseInput{dx: dx, dy: dy, data: data, flags: flags}
	r, _, _ := sendInputProc.Call(1, uintptr(unsafe.Pointer(&m)), unsafe.Sizeof(m))
	return r == 1
}

func key(vk, scan uint16, flags uint32) bool {
	k := keyInput{typ: 1, vk: vk, scan: scan, flags: flags}
	r, _, _ := sendInputProc.Call(1, uintptr(unsafe.Pointer(&k)), unsafe.Sizeof(k))
	return r == 1
}

const (
	keyExtended = 0x1
	keyUp       = 0x2
	keyUnicode  = 0x4
)

var keys = map[string][]uint16{
	"enter": {0x0D}, "backspace": {0x08}, "tab": {0x09}, "escape": {0x1B}, "space": {0x20},
	"left": {0x25}, "up": {0x26}, "right": {0x27}, "down": {0x28}, "win": {0x5B},
	"alttab": {0x12, 0x09}, "closewindow": {0x12, 0x73}, "copy": {0x11, 0x43}, "newtab": {0x11, 0x54}, "closetab": {0x11, 0x57}, "refresh": {0x74},
	"showdesktop": {0x5B, 0x44}, "screenshot": {0x5B, 0x2C}, "paste": {0x11, 0x56},
	"mute": {0xAD}, "voldown": {0xAE}, "volup": {0xAF}, "next": {0xB0}, "prev": {0xB1}, "playpause": {0xB3},
}

func pressKeys(vks []uint16) {
	ext := func(vk uint16) uint32 {
		if vk >= 0x25 && vk <= 0x28 || vk == 0x5B || vk >= 0xAD {
			return keyExtended
		}
		return 0
	}
	for _, v := range vks {
		key(v, 0, ext(v))
	}
	for i := len(vks) - 1; i >= 0; i-- {
		key(vks[i], 0, ext(vks[i])|keyUp)
	}
}

func clamp(v int) int32 { return int32(max(-2000, min(2000, v))) }

func sendInput(i core.Input) {
	if i.Release {
		letGo()
		return
	}
	if i.DX != 0 || i.DY != 0 {
		mouse(clamp(i.DX), clamp(i.DY), 0, 0x1)
	}
	if i.Scroll != 0 {
		mouse(0, 0, clamp(i.Scroll), 0x800)
	}
	switch i.Click {
	case "left":
		mouse(0, 0, 0, 0x2)
		mouse(0, 0, 0, 0x4)
	case "right":
		mouse(0, 0, 0, 0x8)
		mouse(0, 0, 0, 0x10)
	}
	for _, u := range utf16.Encode([]rune(i.Text)) {
		if u == '\n' {
			pressKeys(keys["enter"])
			continue
		}
		key(0, u, keyUnicode)
		key(0, u, keyUnicode|keyUp)
	}
	pressKeys(keys[i.Key])
}

// nudge turns the display on and dismisses the lock picture.
func nudge() error {
	runtime.LockOSThread()
	d, _, err := openInputDesktop.Call(0, 0, windows.GENERIC_ALL)
	if d == 0 {
		return err
	}
	if r, _, err := setThreadDesktop.Call(d); r == 0 {
		return err
	}
	mouse(1, 0, 0, 0x1)
	mouse(-1, 0, 0, 0x1)
	time.Sleep(200 * time.Millisecond)
	if !key(0x11, 0, 0) || !key(0x11, 0, keyUp) { // Ctrl: types nothing into a PIN box
		return errors.New("input refused")
	}
	return nil
}
