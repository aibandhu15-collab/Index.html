package main

import (
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/skip2/go-qrcode"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
	"golang.org/x/term"
	"laptopunlock/core"
)

//go:embed credprovider/LaptopUnlockProvider.dll
var providerDLL []byte

const (
	clsid       = "{6E0F2C7A-6E0B-4C39-9B1D-2F6A0B7C51D4}"
	providerKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Authentication\Credential Providers\` + clsid
	classKey    = `SOFTWARE\Classes\CLSID\` + clsid
)

func knownFolder(id *windows.KNOWNFOLDERID) string {
	p, err := windows.KnownFolderPath(id, 0)
	if err != nil {
		panic(err)
	}
	return p
}

func programDir() string {
	return filepath.Join(knownFolder(windows.FOLDERID_ProgramFiles), "Laptop Unlock")
}
func shortcut() string {
	return filepath.Join(knownFolder(windows.FOLDERID_CommonPrograms), "Laptop Unlock.lnk")
}
func store() *core.Store { return &core.Store{Dir: stateDir()} }

func elevate() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exe)
	return windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}

func openService() (*mgr.Mgr, *mgr.Service, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, nil, err
	}
	s, err := m.OpenService(serviceName)
	if err != nil {
		m.Disconnect()
		return nil, nil, err
	}
	return m, s, nil
}

func installed() bool {
	m, s, err := openService()
	if err != nil {
		return false
	}
	s.Close()
	m.Disconnect()
	return true
}

func stopService(s *mgr.Service) error {
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State != svc.Stopped {
		s.Control(svc.Stop)
	}
	for i := 0; i < 100; i++ {
		if st, err = s.Query(); err == nil && st.State == svc.Stopped {
			time.Sleep(300 * time.Millisecond) // the process exits just after
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the service did not stop")
}

// replaceFile also works while Windows still has the old file open.
func replaceFile(path string, b []byte) error {
	old := fmt.Sprintf("%s.%d.old", path, time.Now().Unix())
	if err := os.Rename(path, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(path, b, 0o755); err != nil {
		return err
	}
	removeOrLater(old)
	return nil
}

func removeOrLater(p string) {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		w, _ := windows.UTF16PtrFromString(p)
		windows.MoveFileEx(w, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
	}
}

func setup() error {
	fmt.Println("\nInstalling...")
	if err := install(); err != nil {
		return err
	}
	if err := savePassword(); err != nil {
		return err
	}
	return pairPhone()
}

func install() error {
	first := !installed()
	if first {
		// Never trust files somebody without admin rights may have put here.
		if err := os.RemoveAll(stateDir()); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	// Only SYSTEM (S-1-5-18) and Administrators (S-1-5-32-544) may look inside.
	if err := runHidden("icacls.exe", stateDir(), "/inheritance:r", "/grant:r",
		"*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F"); err != nil {
		return fmt.Errorf("protecting the data folder: %w", err)
	}
	if !first {
		m, s, err := openService()
		if err != nil {
			return err
		}
		err = stopService(s)
		s.Close()
		m.Disconnect()
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(programDir(), 0o755); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	exe := filepath.Join(programDir(), "LaptopUnlock.exe")
	if !strings.EqualFold(self, exe) {
		b, err := os.ReadFile(self)
		if err != nil {
			return err
		}
		if err := replaceFile(exe, b); err != nil {
			return err
		}
	}
	dll := filepath.Join(programDir(), "LaptopUnlockProvider.dll")
	if err := replaceFile(dll, providerDLL); err != nil {
		return err
	}
	for _, k := range []struct{ path, name, value string }{
		{classKey, "", "Laptop Unlock"},
		{classKey + `\InprocServer32`, "", dll},
		{classKey + `\InprocServer32`, "ThreadingModel", "Apartment"},
		{providerKey, "", "Laptop Unlock"},
	} {
		h, _, err := registry.CreateKey(registry.LOCAL_MACHINE, k.path, registry.SET_VALUE|registry.WOW64_64KEY)
		if err != nil {
			return err
		}
		err = h.SetStringValue(k.name, k.value)
		h.Close()
		if err != nil {
			return err
		}
	}
	// Local network only: nothing from the internet can reach the service.
	runHidden("netsh.exe", "advfirewall", "firewall", "delete", "rule", "name=Laptop Unlock")
	for proto, port := range map[string]int{"TCP": core.Port, "UDP": core.DiscoveryPort} {
		if err := runHidden("netsh.exe", "advfirewall", "firewall", "add", "rule", "name=Laptop Unlock", "dir=in",
			"action=allow", "program="+exe, "protocol="+proto, "localport="+strconv.Itoa(port),
			"remoteip=localsubnet", "profile=any"); err != nil {
			return fmt.Errorf("firewall: %w", err)
		}
	}
	for _, p := range []string{"/setacvalueindex", "/setdcvalueindex"} {
		if err := runHidden("powercfg.exe", p, "SCHEME_CURRENT", "SUB_SLEEP", "RTCWAKE", "1"); err != nil {
			fmt.Println("Note: could not switch on wake timers; morning routines may not wake a sleeping laptop.")
		}
	}
	runHidden("powercfg.exe", "/setactive", "SCHEME_CURRENT")
	if err := runHidden("powershell.exe", "-NoProfile", "-Command",
		fmt.Sprintf("$s=(New-Object -ComObject WScript.Shell).CreateShortcut('%s');$s.TargetPath='%s';$s.Save()", shortcut(), exe)); err != nil {
		fmt.Println("Note: no Start menu shortcut; open", exe, "instead.")
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		s, err = m.CreateService(serviceName, exe, mgr.Config{StartType: mgr.StartAutomatic, DisplayName: "Laptop Unlock",
			Description: "Lets your paired phone unlock and control this laptop over the local network."}, serviceArg)
		if err != nil {
			return err
		}
	}
	defer s.Close()
	r := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
	s.SetRecoveryActions([]mgr.RecoveryAction{r, r, r}, 86400)
	err = s.Start()
	for i := 0; i < 20 && errors.Is(err, windows.ERROR_SERVICE_DATABASE_LOCKED); i++ {
		time.Sleep(500 * time.Millisecond) // Windows is starting something else
		err = s.Start()
	}
	if err != nil {
		return fmt.Errorf("starting the service: %w", err)
	}
	for i := 0; i < 50; i++ {
		if st, err := s.Query(); err == nil && st.State == svc.Running {
			fmt.Println("Installed and running.")
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("the service did not start; see %s", filepath.Join(stateDir(), "service.log"))
}

var logonUser = windows.NewLazySystemDLL("advapi32.dll").NewProc("LogonUserW")

func checkLogin(c credential) error {
	u, err := windows.UTF16PtrFromString(c.User)
	if err != nil {
		return err
	}
	d, _ := windows.UTF16PtrFromString(c.Domain)
	p, err := windows.UTF16PtrFromString(c.Password)
	if err != nil {
		return err
	}
	var t windows.Token
	const interactive = 2
	if r, _, err := logonUser.Call(uintptr(unsafe.Pointer(u)), uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(p)),
		interactive, 0, uintptr(unsafe.Pointer(&t))); r == 0 {
		return err
	}
	t.Close()
	return nil
}

func savePassword() error {
	id := windows.WTSGetActiveConsoleSessionId()
	c := credential{Domain: querySessionString(id, wtsDomainName), User: querySessionString(id, wtsUserName)}
	if c.User == "" {
		return errors.New("could not tell which Windows account you use")
	}
	fmt.Printf("\nYour Windows account: %s\\%s\n", c.Domain, c.User)
	fmt.Println("Type the PASSWORD of this account, not the PIN. (Windows does not let a PIN be used this way.)")
	fmt.Println("If you sign in with a Microsoft account, it is that account's password.")
	fmt.Print("It is stored encrypted on this laptop only and never sent to the phone.\nPassword (hidden while typing): ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return err
	}
	if len(b) == 0 {
		return errors.New("no password typed; set one in Windows Settings > Accounts > Sign-in options first")
	}
	c.Password = string(b)
	if err := checkLogin(c); err != nil {
		mail := ask("Windows did not accept that. If this is a Microsoft account, type its email (or just press Enter to stop): ")
		if mail == "" {
			return err
		}
		c.Domain, c.User = "MicrosoftAccount", mail
		if err := checkLogin(c); err != nil {
			return err
		}
	}
	if err := saveCredential(store(), c); err != nil {
		return err
	}
	fmt.Println("Password checked and saved.")
	return nil
}

func localIPs() (out []string) {
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			out = append(out, n.IP.String())
		}
	}
	return
}

func pairPhone() error {
	fmt.Println("\nConnect the phone and the laptop to the same Wi-Fi, or connect the laptop to the phone's hotspot.")
	fmt.Println("\nFingerprint unlock is always available. FACE unlock on most Android phones is weaker: a photo")
	fmt.Println("may fool some of them, and the laptop has to trust the app's word that your face was checked.")
	face := yes("Allow face unlock as well?")
	st := store()
	_, fp, err := st.Identity()
	if err != nil {
		return err
	}
	before, err := st.Devices()
	if err != nil {
		return err
	}
	secret, err := st.StartPairing(face, time.Now())
	if err != nil {
		return err
	}
	defer os.Remove(filepath.Join(st.Dir, "pairing.json"))
	name, _ := os.Hostname()
	code := "laptopunlock://pair?" + url.Values{"v": {"1"}, "fp": {fp}, "s": {secret}, "n": {name},
		"p": {strconv.Itoa(core.Port)}, "h": {strings.Join(localIPs(), ",")}}.Encode()
	q, err := qrcode.New(code, qrcode.Low)
	if err != nil {
		return err
	}
	fmt.Println("\n" + q.ToSmallString(false))
	fmt.Println("In the Laptop Unlock app on your phone, tap \"Scan code\". Keep this code private.")
	fmt.Println("Waiting up to 5 minutes...")
	for end := time.Now().Add(core.PairWindow); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		now, err := st.Devices()
		if err == nil && len(now) > len(before) {
			fmt.Printf("\nPaired with %s. Press Windows+L and try unlocking from the phone.\n", now[len(now)-1].Name)
			return nil
		}
	}
	return errors.New("no phone paired in time")
}

func removePhone() error {
	ds, err := store().Devices()
	if err != nil {
		return err
	}
	if len(ds) == 0 {
		fmt.Println("No phones are paired.")
		return nil
	}
	for i, d := range ds {
		fmt.Printf("  %d. %s (paired %s)\n", i+1, d.Name, d.PairedAt.Local().Format("2 Jan 2006 15:04"))
	}
	n, err := strconv.Atoi(ask("Number to remove, or Enter to cancel: "))
	if err != nil || n < 1 || n > len(ds) {
		return nil
	}
	if err := store().RemoveDevice(ds[n-1].ID); err != nil {
		return err
	}
	fmt.Println("Removed. That phone can no longer unlock or control this laptop.")
	return nil
}

func removeService() error {
	m, s, err := openService()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	if err := stopService(s); err != nil {
		return err
	}
	return s.Delete()
}

func uninstall() error {
	if !yes("Remove Laptop Unlock, the saved password, paired phones and routines?") {
		return nil
	}
	// Detach from the lock screen first, whatever happens afterwards.
	for _, k := range []string{providerKey, classKey + `\InprocServer32`, classKey} {
		if err := registry.DeleteKey(registry.LOCAL_MACHINE, k); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
	}
	if err := removeService(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return fmt.Errorf("removing the service: %w", err)
	}
	runHidden("netsh.exe", "advfirewall", "firewall", "delete", "rule", "name=Laptop Unlock")
	os.Remove(shortcut())
	if err := os.RemoveAll(stateDir()); err != nil {
		return err
	}
	removeOrLater(filepath.Join(programDir(), "LaptopUnlockProvider.dll"))
	removeOrLater(filepath.Join(programDir(), "LaptopUnlock.exe"))
	removeOrLater(programDir())
	fmt.Println("Uninstalled. Wake timers were left switched on in your power plan.")
	return nil
}
