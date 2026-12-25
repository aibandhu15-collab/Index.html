// Package core holds the platform-independent half of the laptop service:
// pairing, request authentication, routines and their schedule.
package core

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Device is a paired phone.
type Device struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	DeviceKey []byte    `json:"deviceKey"` // SPKI; signs ordinary commands
	UnlockKey []byte    `json:"unlockKey"` // SPKI; the phone's hardware only signs after a strong biometric
	AllowFace bool      `json:"allowFace"` // accept app-checked face unlock (no hardware proof)
	PairedAt  time.Time `json:"pairedAt"`
}

type pairing struct {
	SecretHash string    `json:"secretHash"`
	Expires    time.Time `json:"expires"`
	AllowFace  bool      `json:"allowFace"`
}

// Store keeps state as JSON files in a directory only administrators can read.
// Files are re-read on every use because the admin menu edits them too.
type Store struct {
	Dir string
	mu  sync.Mutex
}

func (s *Store) path(name string) string { return filepath.Join(s.Dir, name) }

func (s *Store) read(name string, v any) error {
	b, err := os.ReadFile(s.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (s *Store) write(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return s.WriteFile(name, b)
}

// WriteFile replaces a file atomically, so a power cut can't leave half of one.
func (s *Store) WriteFile(name string, b []byte) error {
	tmp := s.path(name + ".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(name))
}

func (s *Store) Devices() ([]Device, error) {
	var d []Device
	return d, s.read("devices.json", &d)
}

func (s *Store) RemoveDevice(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ds, err := s.Devices()
	if err != nil {
		return err
	}
	out := []Device{}
	for _, d := range ds {
		if d.ID != id {
			out = append(out, d)
		}
	}
	return s.write("devices.json", out)
}

const PairWindow = 5 * time.Minute

// StartPairing opens a short window in which one phone holding the secret may pair.
func (s *Store) StartPairing(allowFace bool, now time.Time) (string, error) {
	b := make([]byte, 16)
	rand.Read(b)
	secret := base64.RawURLEncoding.EncodeToString(b)
	h := sha256.Sum256([]byte(secret))
	return secret, s.write("pairing.json", pairing{hex.EncodeToString(h[:]), now.Add(PairWindow), allowFace})
}

func (s *Store) finishPairing(secret string, d Device, now time.Time) (Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var p pairing
	if err := s.read("pairing.json", &p); err != nil {
		return d, err
	}
	h := sha256.Sum256([]byte(secret))
	if p.SecretHash == "" || now.After(p.Expires) ||
		subtle.ConstantTimeCompare([]byte(hex.EncodeToString(h[:])), []byte(p.SecretHash)) != 1 {
		return d, errors.New("pairing code is wrong or has expired; show a new code on the laptop")
	}
	for _, k := range [][]byte{d.DeviceKey, d.UnlockKey} {
		if _, err := parseKey(k); err != nil {
			return d, err
		}
	}
	ds, err := s.Devices()
	if err != nil {
		return d, err
	}
	// Burn the code before accepting the phone: it must never work twice.
	if err := os.Remove(s.path("pairing.json")); err != nil {
		return d, err
	}
	id := make([]byte, 8)
	rand.Read(id)
	d.ID, d.AllowFace, d.PairedAt = hex.EncodeToString(id), p.AllowFace, now
	return d, s.write("devices.json", append(ds, d))
}

func parseKey(spki []byte) (*ecdsa.PublicKey, error) {
	k, err := x509.ParsePKIXPublicKey(spki)
	if err != nil {
		return nil, errors.New("invalid phone key")
	}
	ec, ok := k.(*ecdsa.PublicKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, errors.New("phone key must be P-256")
	}
	return ec, nil
}

// Identity loads the laptop's TLS certificate, creating it on first use.
// The phone pins its SHA-256 fingerprint, which it learns from the QR code.
func (s *Store) Identity() (tls.Certificate, string, error) {
	load := func() (tls.Certificate, string, error) {
		c, err := tls.LoadX509KeyPair(s.path("cert.pem"), s.path("key.pem"))
		if err != nil {
			return c, "", err
		}
		h := sha256.Sum256(c.Certificate[0])
		return c, hex.EncodeToString(h[:]), nil
	}
	if _, err := os.Stat(s.path("cert.pem")); err == nil {
		return load()
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	t := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "laptop-unlock"},
		DNSNames:  []string{"laptop-unlock"},
		NotBefore: time.Now().AddDate(-1, 0, 0), NotAfter: time.Now().AddDate(30, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if err := s.WriteFile("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := s.WriteFile("cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
		return tls.Certificate{}, "", err
	}
	return load()
}

func base64Std(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
