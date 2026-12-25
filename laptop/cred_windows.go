package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"laptopunlock/core"
)

const credFile = "credential.bin"

type credential struct{ Domain, User, Password string }

func blob(b []byte) *windows.DataBlob {
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func takeBlob(b windows.DataBlob) []byte {
	src := unsafe.Slice(b.Data, b.Size)
	out := bytes.Clone(src)
	clear(src)
	windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	return out
}

// The password is encrypted for this machine, inside a folder that only
// SYSTEM and administrators can open.
func saveCredential(s *core.Store, c credential) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return saveSecret(s, credFile, b)
}

func saveSecret(s *core.Store, name string, b []byte) error {
	defer clear(b)
	var out windows.DataBlob
	if err := windows.CryptProtectData(blob(b), nil, nil, 0, nil,
		windows.CRYPTPROTECT_LOCAL_MACHINE|windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return err
	}
	return s.WriteFile(name, takeBlob(out))
}

func loadCredential(dir string) (c credential, err error) {
	p, err := loadSecret(dir, credFile)
	if err != nil {
		return c, err
	}
	if p == nil {
		return c, errors.New("no Windows password saved; open Laptop Unlock on the laptop and save it")
	}
	defer clear(p)
	return c, json.Unmarshal(p, &c)
}

// loadSecret returns nil if nothing is saved.
func loadSecret(dir, name string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) || err == nil && len(b) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(blob(b), nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

// systemOnly lets nothing but SYSTEM processes (such as LogonUI) open the pipe.
const systemOnly = "D:P(A;;GA;;;SY)"

const pipeName = `\\.\pipe\LaptopUnlockCredential`

// credServer hands the password to the lock-screen plug-in. Only SYSTEM can
// open the pipe, and nothing is sent until a phone has been verified.
type credServer struct {
	sddl  string
	mu    sync.Mutex
	conns map[*os.File]bool
	bad   atomic.Bool
}

func (c *credServer) listen(ctx context.Context) error {
	sd, err := windows.SecurityDescriptorFromString(c.sddl)
	if err != nil {
		return err
	}
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	// The first instance must be ours: fail if another program took the name.
	h, err := newPipe(sd, windows.FILE_FLAG_FIRST_PIPE_INSTANCE)
	if err != nil {
		windows.CloseHandle(stop)
		return err
	}
	c.conns = map[*os.File]bool{}
	context.AfterFunc(ctx, func() { windows.SetEvent(stop) })
	go func() {
		defer windows.CloseHandle(stop)
		for {
			if err := awaitClient(h, stop); err != nil {
				windows.CloseHandle(h)
				if ctx.Err() != nil {
					return
				}
				log.Printf("lock screen pipe: %v", err)
				time.Sleep(time.Second)
			} else {
				f := os.NewFile(uintptr(h), pipeName)
				c.mu.Lock()
				c.conns[f] = true
				c.mu.Unlock()
				go c.read(f)
			}
			for h, err = newPipe(sd, 0); err != nil; h, err = newPipe(sd, 0) {
				log.Printf("lock screen pipe: %v", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
		}
	}()
	return nil
}

func newPipe(sd *windows.SECURITY_DESCRIPTOR, flags uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return 0, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	return windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|flags,
		windows.PIPE_TYPE_BYTE|windows.PIPE_REJECT_REMOTE_CLIENTS, windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 0, &sa)
}

func awaitClient(h, stop windows.Handle) error {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ev)
	o := &windows.Overlapped{HEvent: ev}
	switch err := windows.ConnectNamedPipe(h, o); err {
	case nil, windows.ERROR_PIPE_CONNECTED:
		return nil
	case windows.ERROR_IO_PENDING:
	default:
		return err
	}
	n, err := windows.WaitForMultipleObjects([]windows.Handle{ev, stop}, false, windows.INFINITE)
	if err != nil || n != windows.WAIT_OBJECT_0 {
		windows.CancelIoEx(h, o)
	}
	var done uint32
	return windows.GetOverlappedResult(h, o, &done, true)
}

// read waits for the plug-in's verdict; it only ever reports failures.
func (c *credServer) read(conn *os.File) {
	b := make([]byte, 4)
	for {
		if _, err := io.ReadFull(conn, b); err != nil {
			break
		}
		st := binary.LittleEndian.Uint32(b)
		log.Printf("Windows refused the sign-in: status %#x", st)
		c.bad.Store(true)
	}
	c.mu.Lock()
	delete(c.conns, conn)
	c.mu.Unlock()
	conn.Close()
}

func (c *credServer) rejected() bool { return c.bad.Load() }

func frame(cr credential) []byte {
	var b bytes.Buffer
	for _, s := range []string{cr.Domain, cr.User, cr.Password} {
		u := utf16.Encode([]rune(s))
		binary.Write(&b, binary.LittleEndian, uint32(len(u)))
		binary.Write(&b, binary.LittleEndian, u)
	}
	return b.Bytes()
}

func (c *credServer) deliver(cr credential, wait time.Duration) error {
	c.bad.Store(false)
	f := frame(cr)
	defer clear(f)
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		sent := false
		c.mu.Lock()
		for conn := range c.conns {
			conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if _, err := conn.Write(f); err == nil {
				sent = true
				break // exactly one lock screen gets it
			}
		}
		c.mu.Unlock()
		if sent {
			return nil
		}
	}
	return errors.New("the lock screen did not respond; press a key on the laptop and try again")
}
