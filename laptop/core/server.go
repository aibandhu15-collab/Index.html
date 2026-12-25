package core

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	Port          = 47800
	DiscoveryPort = 47801
	nonceLife     = time.Minute
	maxNonces     = 1000
)

type Status struct {
	Name           string   `json:"name"`
	SignedIn       bool     `json:"signedIn"`
	Locked         bool     `json:"locked"`
	PasswordStored bool     `json:"passwordStored"`
	MACs           []string `json:"macs"`
	AllowFace      bool     `json:"allowFace"`
	AI             bool     `json:"ai"` // the AI assistant is set up
}

type Input struct {
	DX     int    `json:"dx"`
	DY     int    `json:"dy"`
	Scroll int    `json:"scroll"`
	Click  string `json:"click"` // left, right
	Text   string `json:"text"`
	Key    string `json:"key"`

	Release bool `json:"release,omitempty"` // let go of every key and button
}

// Platform is what the service needs from Windows.
type Platform interface {
	Status() Status
	Unlock() error
	Power(action string) error // lock, sleep, restart, shutdown
	Open([]Target) error
	Close(name string) error
	Input(Input) error
	RunRoutine(Routine) bool
}

type Server struct {
	Store    *Store
	Platform Platform
	Agent    *Agent
	Changed  func() // routines changed
	Log      func(string, ...any)

	mu     sync.Mutex
	nonces map[string]time.Time
	fails  []time.Time
}

type apiError struct {
	code int
	msg  string
}

func (e apiError) Error() string { return e.msg }

func (s *Server) newNonce() (string, error) {
	b := make([]byte, 24)
	rand.Read(b)
	n := base64.RawURLEncoding.EncodeToString(b)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nonces == nil {
		s.nonces = map[string]time.Time{}
	}
	if len(s.nonces) >= maxNonces {
		for k, t := range s.nonces {
			if now.After(t) {
				delete(s.nonces, k)
			}
		}
		if len(s.nonces) >= maxNonces {
			return "", apiError{503, "laptop is busy, try again in a minute"}
		}
	}
	s.nonces[n] = now.Add(nonceLife)
	return n, nil
}

func (s *Server) useNonce(n string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.nonces[n]
	delete(s.nonces, n)
	return ok && time.Now().Before(t)
}

// SignedMessage is exactly what the phone signs for a command.
func SignedMessage(nonce string, body []byte) []byte {
	return append([]byte("laptop-unlock/v1\n"+nonce+"\n"), body...)
}

type command struct {
	Action  string   `json:"action"`
	Routine *Routine `json:"routine"`
	ID      string   `json:"id"`
	Targets []Target `json:"targets"`
	Input   *Input   `json:"input"`

	// close, task.start and task.answer
	Text     string `json:"text"`
	Task     int    `json:"task"`
	Question string `json:"question"`
}

// needsBiometric lists what takes a fresh fingerprint or face check, not just a
// paired phone. Opening things is exempt while the laptop is unlocked, when the
// touchpad could do the same anyway.
func (s *Server) needsBiometric(action string) bool {
	switch action {
	case "unlock", "routine.save":
		return true
	case "open", "close", "routine.run":
		return s.Platform.Status().Locked
	}
	return false
}

func (s *Server) authenticate(r *http.Request, body []byte) (Device, bool, error) {
	denied := apiError{401, "this phone is not paired with the laptop, or its key changed; pair again"}
	ds, err := s.Store.Devices()
	if err != nil {
		return Device{}, false, err
	}
	nonce := r.Header.Get("X-Nonce")
	if !s.useNonce(nonce) {
		return Device{}, false, apiError{409, "request expired, try again"}
	}
	sig, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Signature"))
	if err != nil {
		return Device{}, false, denied
	}
	for _, d := range ds {
		if d.ID != r.Header.Get("X-Device") {
			continue
		}
		unlock := r.Header.Get("X-Key") == "unlock"
		spki := d.DeviceKey
		if unlock {
			spki = d.UnlockKey
		}
		k, err := parseKey(spki)
		if err != nil {
			return d, false, denied
		}
		h := sha256.Sum256(SignedMessage(nonce, body))
		if !ecdsa.VerifyASN1(k, h[:], sig) {
			return d, false, denied
		}
		return d, unlock || d.AllowFace, nil
	}
	return Device{}, false, denied
}

func (s *Server) command(r *http.Request, body []byte) (any, error) {
	d, biometric, err := s.authenticate(r, body)
	if err != nil {
		return nil, err
	}
	var c command
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, apiError{400, "bad request"}
	}
	if !biometric && s.needsBiometric(c.Action) {
		return nil, apiError{403, "this needs your fingerprint"}
	}
	if c.Action != "input" && c.Action != "status" && c.Action != "task.status" {
		s.Log("%s from %s", c.Action, d.Name)
	}
	ok := map[string]bool{"ok": true}
	switch c.Action {
	case "status":
		st := s.Platform.Status()
		st.AllowFace = d.AllowFace
		return st, nil
	case "unlock":
		return ok, s.Platform.Unlock()
	case "lock", "sleep", "restart", "shutdown":
		return ok, s.Platform.Power(c.Action)
	case "open":
		if len(c.Targets) == 0 || len(c.Targets) > 20 {
			return nil, apiError{400, "nothing to open"}
		}
		for i := range c.Targets {
			if err := c.Targets[i].Validate(); err != nil {
				return nil, err
			}
		}
		return ok, s.Platform.Open(c.Targets)
	case "close":
		if strings.TrimSpace(c.Text) == "" || len(c.Text) > 200 {
			return nil, apiError{400, "nothing to close"}
		}
		return ok, s.Platform.Close(c.Text)
	case "input":
		if c.Input == nil || len(c.Input.Text) > 4000 {
			return nil, apiError{400, "bad input"}
		}
		return ok, s.Platform.Input(*c.Input)
	case "task.start":
		if st := s.Platform.Status(); !st.SignedIn || st.Locked {
			return nil, apiError{422, "unlock the laptop first"}
		}
		if err := s.Agent.Start(c.Text); err != nil {
			return nil, err
		}
		return s.Agent.State(), nil
	case "task.status":
		return s.Agent.State(), nil
	case "task.stop":
		s.Agent.Stop()
		return ok, nil
	case "task.answer":
		if c.Text == "" || len(c.Text) > 4000 {
			return nil, apiError{400, "bad answer"}
		}
		return ok, s.Agent.Answer(c.Task, c.Question, c.Text)
	case "routine.list":
		return s.Store.Routines()
	case "routine.save":
		if c.Routine == nil {
			return nil, apiError{400, "bad request"}
		}
		saved, err := s.Store.SaveRoutine(*c.Routine)
		if err == nil {
			s.Changed()
		}
		return saved, err
	case "routine.delete":
		err := s.Store.DeleteRoutine(c.ID)
		if err == nil {
			s.Changed()
		}
		return ok, err
	case "routine.run":
		rs, err := s.Store.Routines()
		if err != nil {
			return nil, err
		}
		for _, x := range rs {
			if x.ID == c.ID {
				if !s.Platform.RunRoutine(x) {
					return nil, errors.New("nobody is signed in on the laptop yet; unlock it first")
				}
				return ok, nil
			}
		}
		return nil, errors.New("that routine no longer exists")
	}
	return nil, apiError{400, "unknown action"}
}

func (s *Server) pair(body []byte) (any, error) {
	// Codes are 128-bit, so this limit is only to keep the log and CPU quiet.
	s.mu.Lock()
	recent := s.fails[:0]
	for _, t := range s.fails {
		if time.Since(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	s.fails = recent
	n := len(recent)
	s.mu.Unlock()
	if n >= 10 {
		return nil, apiError{429, "too many attempts, wait a minute"}
	}
	var q struct {
		Secret, Name         string
		DeviceKey, UnlockKey []byte
	}
	if err := json.Unmarshal(body, &q); err != nil {
		return nil, apiError{400, "bad request"}
	}
	name := strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, q.Name)
	if rs := []rune(name); len(rs) > 60 {
		name = string(rs[:60])
	}
	d, err := s.Store.finishPairing(q.Secret, Device{Name: name, DeviceKey: q.DeviceKey, UnlockKey: q.UnlockKey}, time.Now())
	if err != nil {
		s.mu.Lock()
		s.fails = append(s.fails, time.Now())
		s.mu.Unlock()
		return nil, err
	}
	s.Log("paired with %s", d.Name)
	st := s.Platform.Status()
	return map[string]any{"device": d.ID, "name": st.Name, "macs": st.MACs, "allowFace": d.AllowFace}, nil
}

func (s *Server) Handler() http.Handler {
	reply := func(w http.ResponseWriter, v any, err error) {
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			code := 422
			var a apiError
			if errors.As(err, &a) {
				code = a.code
			}
			w.WriteHeader(code)
			v = map[string]string{"error": err.Error()}
		}
		json.NewEncoder(w).Encode(v)
	}
	post := func(f func(*http.Request, []byte) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
			if err != nil {
				reply(w, nil, apiError{413, "request too large"})
				return
			}
			v, err := f(r, b)
			reply(w, v, err)
		}
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/nonce", func(w http.ResponseWriter, r *http.Request) {
		n, err := s.newNonce()
		reply(w, map[string]string{"nonce": n}, err)
	})
	m.HandleFunc("POST /v1/pair", post(func(_ *http.Request, b []byte) (any, error) { return s.pair(b) }))
	m.HandleFunc("POST /v1/command", post(s.command))
	return m
}

// HTTPServer returns the TLS server presenting the laptop's pinned identity.
func (s *Server) HTTPServer(cert tls.Certificate) *http.Server {
	return &http.Server{
		Handler:           s.Handler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
}
