package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/image/draw"
	"golang.org/x/sys/windows"
	"golang.org/x/term"
	"laptopunlock/core"
)

const aiFile = "ai.bin"

// ---- service side ----

func (s *service) newAgent() *core.Agent {
	return &core.Agent{
		Log:    log.Printf,
		Settle: 600 * time.Millisecond,
		Key: func() (string, error) {
			b, err := loadSecret(s.store.Dir, aiFile)
			if err == nil && b == nil {
				err = errors.New("the AI assistant is not set up; on the laptop open Laptop Unlock and choose “AI assistant”")
			}
			return string(b), err
		},
		Desktop: func() (core.Desktop, error) { return s.newDesktop() },
	}
}

// desktop talks to a helper in the user's session. The helper only sees
// actions; the AI key stays in the service.
type desktop struct {
	s    *service
	in   *os.File
	out  *os.File
	proc windows.Handle
	r    *bufio.Reader
	away func() bool // locked, or nobody signed in
}

func (s *service) newDesktop() (*desktop, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	in, proc, err := launchTo(false, "agent", windows.Handle(w.Fd()))
	w.Close()
	if err != nil {
		r.Close()
		return nil, err
	}
	return &desktop{s, in, r, proc, bufio.NewReader(r), func() bool { in, locked := sessionState(); return !in || locked }}, nil
}

func (d *desktop) Do(ctx context.Context, a core.Act) (res core.ActResult, err error) {
	// Checked before every action, so Windows+L on the laptop stops the AI.
	if d.away() {
		return res, errors.New("Stopped: the laptop was locked.")
	}
	d.s.stayAwake(2 * time.Minute)
	b, err := json.Marshal(a)
	if err != nil {
		return res, err
	}
	stop := context.AfterFunc(ctx, func() { windows.TerminateProcess(d.proc, 1) })
	defer stop()
	if _, err = d.in.Write(append(b, '\n')); err == nil {
		var line []byte
		if line, err = d.r.ReadBytes('\n'); err == nil {
			return res, json.Unmarshal(line, &res)
		}
	}
	return res, fmt.Errorf("the screen helper stopped: %w", err)
}

func (d *desktop) Open(t core.Target) error {
	if d.away() {
		return errors.New("the laptop is locked")
	}
	return d.s.Open([]core.Target{t})
}

func (d *desktop) Close() {
	d.in.Close() // the helper lets go of the mouse and leaves
	if ev, err := windows.WaitForSingleObject(d.proc, 2000); err != nil || ev != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(d.proc, 1)
	}
	windows.CloseHandle(d.proc)
	d.out.Close()
	// A helper stopped in the middle of something may have left these pressed.
	d.s.Input(core.Input{Release: true})
}

// ---- helper side ----

var (
	gdi32               = windows.NewLazySystemDLL("gdi32.dll")
	setDpiAwareness     = user32.NewProc("SetProcessDpiAwarenessContext")
	setDPIAware         = user32.NewProc("SetProcessDPIAware")
	getSystemMetrics    = user32.NewProc("GetSystemMetrics")
	getDC               = user32.NewProc("GetDC")
	releaseDC           = user32.NewProc("ReleaseDC")
	setCursorPos        = user32.NewProc("SetCursorPos")
	getCursorPos        = user32.NewProc("GetCursorPos")
	vkKeyScan           = user32.NewProc("VkKeyScanW")
	getForegroundWindow = user32.NewProc("GetForegroundWindow")
	windowFromPoint     = user32.NewProc("WindowFromPoint")
	getWindowThreadPID  = user32.NewProc("GetWindowThreadProcessId")
	createCompatibleDC  = gdi32.NewProc("CreateCompatibleDC")
	createDIBSection    = gdi32.NewProc("CreateDIBSection")
	selectObject        = gdi32.NewProc("SelectObject")
	bitBlt              = gdi32.NewProc("BitBlt")
	deleteObject        = gdi32.NewProc("DeleteObject")
	deleteDC            = gdi32.NewProc("DeleteDC")
	errOutside          = errors.New("those coordinates are outside the screen")
	errShell            = errors.New("command windows and system tools are off limits; use another way")
	maxShotW, maxShotH  = 1366, 1366  // sharp enough to read, small enough to be quick
	perMonitorAwareV2   = ^uintptr(3) // DPI_AWARENESS_CONTEXT -4
)

func screenHelper(in io.Reader, out io.Writer) error {
	runtime.LockOSThread()
	// Without this Windows would lie about pixels on scaled displays and clicks would miss.
	if setDpiAwareness.Find() != nil {
		setDPIAware.Call()
	} else if r, _, _ := setDpiAwareness.Call(perMonitorAwareV2); r == 0 {
		setDPIAware.Call()
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var a core.Act
		var r core.ActResult
		err := json.Unmarshal(sc.Bytes(), &a)
		if err == nil {
			r, err = perform(a)
		}
		if err != nil {
			r = core.ActResult{Error: err.Error()}
		}
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := out.Write(append(b, '\n')); err != nil {
			return err
		}
	}
	return sc.Err()
}

type screenSize struct{ w, h, shotW, shotH int }

func screenNow() (s screenSize) {
	w, _, _ := getSystemMetrics.Call(0)
	h, _, _ := getSystemMetrics.Call(1)
	s.w, s.h = int(w), int(h)
	s.shotW, s.shotH = fit(s.w, s.h)
	return
}

// fit shrinks a size to what is sent to the AI, keeping its shape.
func fit(w, h int) (int, int) {
	f := min(1, float64(maxShotW)/float64(w), float64(maxShotH)/float64(h))
	return max(1, int(float64(w)*f+0.5)), max(1, int(float64(h)*f+0.5))
}

func (s screenSize) real(p core.Point) (int, int, error) {
	if p.X < 0 || p.Y < 0 || p.X > s.shotW || p.Y > s.shotH {
		return 0, 0, errOutside
	}
	return min(p.X*s.w/s.shotW, s.w-1), min(p.Y*s.h/s.shotH, s.h-1), nil
}

// capture copies part of the main screen.
func capture(x, y, w, h int) (*image.RGBA, error) {
	screen, _, _ := getDC.Call(0)
	if screen == 0 {
		return nil, errors.New("cannot see the screen")
	}
	defer releaseDC.Call(0, screen)
	mem, _, _ := createCompatibleDC.Call(screen)
	defer deleteDC.Call(mem)
	// BITMAPINFOHEADER: 32-bit pixels, top row first.
	bi := struct {
		size          uint32
		w, h          int32
		planes, bits  uint16
		comp, imgSize uint32
		xppm, yppm    int32
		used, imp     uint32
		colors        [4]byte
	}{size: 40, w: int32(w), h: -int32(h), planes: 1, bits: 32}
	var bits unsafe.Pointer
	bmp, _, err := createDIBSection.Call(screen, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 {
		return nil, fmt.Errorf("cannot see the screen: %w", err)
	}
	defer deleteObject.Call(bmp)
	old, _, _ := selectObject.Call(mem, bmp)
	defer selectObject.Call(mem, old)
	const srcCopy, captureBlt = 0x00CC0020, 0x40000000
	if r, _, err := bitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, uintptr(x), uintptr(y), srcCopy|captureBlt); r == 0 {
		return nil, fmt.Errorf("cannot see the screen: %w", err)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	src := unsafe.Slice((*byte)(bits), w*h*4)
	for i := 0; i < len(src); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = src[i+2], src[i+1], src[i], 255
	}
	return img, nil
}

func picture(img *image.RGBA) (core.ActResult, error) {
	b := img.Bounds()
	if w, h := fit(b.Dx(), b.Dy()); w != b.Dx() || h != b.Dy() {
		small := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.ApproxBiLinear.Scale(small, small.Bounds(), img, b, draw.Src, nil)
		img = small
	}
	var buf bytes.Buffer
	err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75})
	return core.ActResult{JPEG: buf.Bytes()}, err
}

func programOf(window uintptr) string {
	var pid uint32
	getWindowThreadPID.Call(window, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return ""
	}
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(p)
	var buf [windows.MAX_LONG_PATH]uint16
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(p, 0, &buf[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func pointedWindow() uintptr {
	var p struct{ x, y int32 }
	getCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	h, _, _ := windowFromPoint.Call(uintptr(uint32(p.x)) | uintptr(uint32(p.y))<<32)
	return h
}

var modifiers = map[string]uint16{"ctrl": 0x11, "control": 0x11, "control_l": 0x11, "control_r": 0x11, "shift": 0x10, "shift_l": 0x10, "shift_r": 0x10,
	"alt": 0x12, "alt_l": 0x12, "alt_r": 0x12, "super": 0x5B, "super_l": 0x5B, "win": 0x5B, "windows": 0x5B, "meta": 0x5B, "cmd": 0x5B}

var named = map[string]uint16{"return": 0x0D, "enter": 0x0D, "kp_enter": 0x0D, "tab": 0x09, "backspace": 0x08, "escape": 0x1B, "esc": 0x1B, "space": 0x20,
	"delete": 0x2E, "del": 0x2E, "insert": 0x2D, "home": 0x24, "end": 0x23, "page_up": 0x21, "pageup": 0x21, "prior": 0x21, "page_down": 0x22, "pagedown": 0x22, "next": 0x22,
	"left": 0x25, "up": 0x26, "right": 0x27, "down": 0x28, "caps_lock": 0x14, "print": 0x2C, "menu": 0x5D,
	"minus": 0xBD, "plus": 0xBB, "equal": 0xBB, "comma": 0xBC, "period": 0xBE, "slash": 0xBF, "semicolon": 0xBA, "backslash": 0xDC,
	"apostrophe": 0xDE, "grave": 0xC0, "bracketleft": 0xDB, "bracketright": 0xDD}

// chord turns "ctrl+shift+Escape" into key codes, in the order to press them.
func chord(s string) (vks []uint16, err error) {
	parts := strings.Split(s, "+")
	if strings.HasSuffix(s, "+") { // the plus key itself: "+" or "ctrl++"
		parts = append(strings.Split(strings.TrimSuffix(strings.TrimSuffix(s, "+"), "+"), "+"), "plus")
		parts = slices.DeleteFunc(parts, func(p string) bool { return p == "" })
	}
	add := func(v uint16) {
		if !slices.Contains(vks, v) {
			vks = append(vks, v)
		}
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		l := strings.ToLower(p)
		var f int
		if v, ok := modifiers[l]; ok {
			add(v)
		} else if v, ok := named[l]; ok {
			add(v)
		} else if n, _ := fmt.Sscanf(l, "f%d", &f); n == 1 && f >= 1 && f <= 24 && l == fmt.Sprintf("f%d", f) {
			add(uint16(0x6F + f))
		} else if u := utf16.Encode([]rune(p)); len(u) == 1 {
			r, _, _ := vkKeyScan.Call(uintptr(u[0]))
			if int16(r) == -1 {
				return nil, fmt.Errorf("no key for %q; use type instead", p)
			}
			if r&0x100 != 0 && len(parts) == 1 {
				add(0x10)
			}
			add(uint16(r & 0xFF))
		} else {
			return nil, fmt.Errorf("unknown key %q", p)
		}
	}
	if len(vks) == 0 {
		return nil, errors.New("no key given")
	}
	if slices.Contains(vks, 0x5B) && slices.ContainsFunc(vks, func(v uint16) bool { return v == 'R' || v == 'X' || v == 'L' }) {
		return nil, errors.New("that Windows shortcut is off limits; use open_on_laptop to open things")
	}
	return vks, nil
}

func extended(vk uint16) uint32 {
	if vk >= 0x21 && vk <= 0x28 || vk == 0x2D || vk == 0x2E || vk == 0x5B || vk == 0x5D || vk >= 0xAD && vk <= 0xB3 {
		return keyExtended
	}
	return 0
}

func press(vks []uint16) error {
	for i, v := range vks {
		if !key(v, 0, extended(v)) {
			release(vks[:i])
			return errors.New("Windows refused the key press; the window may belong to an administrator program")
		}
	}
	return nil
}

func release(vks []uint16) {
	for i := len(vks) - 1; i >= 0; i-- {
		key(vks[i], 0, extended(vks[i])|keyUp)
	}
}

// letGo releases whatever an interrupted action may have left pressed.
func letGo() {
	for _, b := range []struct {
		vk uint16
		up uint32
	}{{1, 0x4}, {2, 0x10}, {4, 0x40}} {
		if s, _, _ := getAsyncKeyState.Call(uintptr(b.vk)); s&0x8000 != 0 {
			mouse(0, 0, 0, b.up)
		}
	}
	for vk := uint16(8); vk < 0xFF; vk++ {
		if s, _, _ := getAsyncKeyState.Call(uintptr(vk)); s&0x8000 != 0 {
			key(vk, 0, extended(vk)|keyUp)
		}
	}
}

var getAsyncKeyState = user32.NewProc("GetAsyncKeyState")

func moveTo(s screenSize, p *core.Point) error {
	if p == nil {
		return nil
	}
	x, y, err := s.real(*p)
	if err != nil {
		return err
	}
	if r, _, err := setCursorPos.Call(uintptr(x), uintptr(y)); r == 0 {
		return fmt.Errorf("moving the mouse: %w", err)
	}
	time.Sleep(30 * time.Millisecond) // lets the window under it notice
	return nil
}

func perform(a core.Act) (res core.ActResult, err error) {
	s := screenNow()
	if s.w <= 0 || s.h <= 0 {
		return res, errors.New("no screen")
	}
	var held []uint16
	if a.Text != "" && a.Op != "type" {
		if held, err = chord(a.Text); err != nil {
			return res, err
		}
	}
	// Keys go to the front window, the mouse to the one under it.
	switch a.Op {
	case "type", "key", "hold":
		if h, _, _ := getForegroundWindow.Call(); core.IsShell(programOf(h)) {
			return res, errShell
		}
	case "click", "drag", "down", "scroll":
		if err := moveTo(s, a.At); err != nil {
			return res, err
		}
		if core.IsShell(programOf(pointedWindow())) {
			return res, errShell
		}
	}
	switch a.Op {
	case "screenshot":
		img, err := capture(0, 0, s.w, s.h)
		if err != nil {
			return res, err
		}
		return picture(img)
	case "zoom":
		if a.At == nil || a.To == nil {
			return res, errOutside
		}
		x0, y0, err := s.real(*a.At)
		if err != nil {
			return res, err
		}
		x1, y1, err := s.real(*a.To)
		if err != nil {
			return res, err
		}
		img, err := capture(x0, y0, max(1, x1-x0), max(1, y1-y0))
		if err != nil {
			return res, err
		}
		return picture(img)
	case "cursor":
		var p struct{ x, y int32 }
		getCursorPos.Call(uintptr(unsafe.Pointer(&p)))
		res.Text = fmt.Sprintf("X=%d, Y=%d", int(p.x)*s.shotW/s.w, int(p.y)*s.shotH/s.h)
	case "move":
		err = moveTo(s, a.At)
	case "click", "drag", "scroll":
		if err := press(held); err != nil {
			return res, err
		}
		defer release(held)
		switch a.Op {
		case "click":
			f := map[string][2]uint32{"left": {0x2, 0x4}, "right": {0x8, 0x10}, "middle": {0x20, 0x40}}[a.Button]
			for i := 0; i < min(a.Count, 3); i++ {
				if !mouse(0, 0, 0, f[0]) || !mouse(0, 0, 0, f[1]) {
					return res, errors.New("Windows refused the click; the window may belong to an administrator program")
				}
				time.Sleep(40 * time.Millisecond)
			}
		case "drag":
			if a.At == nil || a.To == nil {
				return res, errOutside
			}
			if _, _, err := s.real(*a.To); err != nil {
				return res, err
			}
			mouse(0, 0, 0, 0x2)
			const steps = 12
			for i := 1; i <= steps && err == nil; i++ {
				err = moveTo(s, &core.Point{X: a.At.X + (a.To.X-a.At.X)*i/steps, Y: a.At.Y + (a.To.Y-a.At.Y)*i/steps})
			}
			mouse(0, 0, 0, 0x4)
		case "scroll":
			amount, flag := int32(120), uint32(0x800)
			if a.Dir == "down" || a.Dir == "left" {
				amount = -120
			}
			if a.Dir == "left" || a.Dir == "right" {
				flag = 0x1000
			}
			for i := 0; i < a.Count; i++ {
				mouse(0, 0, amount, flag)
				time.Sleep(10 * time.Millisecond)
			}
		}
	case "down":
		mouse(0, 0, 0, 0x2)
	case "up":
		mouse(0, 0, 0, 0x4)
	case "type":
		for _, u := range utf16.Encode([]rune(strings.ReplaceAll(a.Text, "\r\n", "\n"))) {
			switch u {
			case '\n':
				pressKeys(keys["enter"])
			case '\t':
				pressKeys(keys["tab"])
			default:
				if !key(0, u, keyUnicode) || !key(0, u, keyUnicode|keyUp) {
					return res, errors.New("Windows refused the typing; the window may belong to an administrator program")
				}
			}
			time.Sleep(3 * time.Millisecond) // some programs lose faster typing
		}
	case "key":
		for i := 0; i < a.Count && err == nil; i++ {
			if err = press(held); err == nil {
				release(held)
			}
			time.Sleep(20 * time.Millisecond)
		}
	case "hold":
		if err = press(held); err == nil {
			time.Sleep(time.Duration(a.Millis) * time.Millisecond)
			release(held)
		}
	default:
		err = fmt.Errorf("unknown action %q", a.Op)
	}
	return res, err
}

// ---- menu ----

func setupAI() error {
	st := store()
	p := filepath.Join(st.Dir, aiFile)
	if _, err := os.Stat(p); err == nil {
		fmt.Println("\nThe AI assistant is switched on.")
		if yes("Switch it off and delete the saved key?") {
			if err := os.Remove(p); err != nil {
				return err
			}
			fmt.Println("Switched off. You can also delete the key on platform.claude.com.")
			return nil
		}
		if !yes("Save a different key instead?") {
			return nil
		}
	}
	fmt.Print(`
The AI assistant lets you tell the laptop what to do in your own words. The AI
(Claude, made by Anthropic) looks at the screen and uses the mouse and keyboard.

Please know this first:
  - While it works, pictures of your WHOLE SCREEN are sent to Anthropic over the
    internet, and it may keep them for 30 days. Close private things first.
  - It costs money for every task, paid by you through an API key. Set a monthly
    limit on platform.claude.com. A Claude or ChatGPT subscription does not cover it.
  - It can make mistakes, or be tricked by text on a web page. It is told to ask
    you before it sends, buys or deletes, but that is not a guarantee. Watch it.
  - To stop it at any time: Stop on the phone, or Windows+L on the laptop.

`)
	if !yes("Do you agree, and want to switch it on?") {
		return nil
	}
	fmt.Print("Paste your API key (it starts with sk-ant-; it stays hidden) and press Enter: ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return err
	}
	key := strings.TrimSpace(string(b))
	if !strings.HasPrefix(key, "sk-ant-") {
		return errors.New("that does not look like an API key; it starts with sk-ant-")
	}
	fmt.Println("Checking the key...")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := (&core.Agent{}).CheckKey(ctx, key); err != nil {
		return err
	}
	if err := saveSecret(st, aiFile, []byte(key)); err != nil {
		return err
	}
	fmt.Println("Key checked and saved. In the phone app, tap \"Speak a command\" and say what you want done.")
	return nil
}
