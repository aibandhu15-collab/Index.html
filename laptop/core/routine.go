package core

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Target is one thing a routine opens: a web page, or a program/file.
type Target struct {
	Kind  string `json:"kind"` // "url" or "app"
	Value string `json:"value"`
}

type Routine struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Enabled      bool     `json:"enabled"`
	Trigger      string   `json:"trigger"` // "time" or "signin"
	Time         string   `json:"time"`    // "07:30", laptop local time
	Days         []int    `json:"days"`    // 0 = Sunday
	Targets      []Target `json:"targets"`
	FreshBrowser bool     `json:"freshBrowser"` // close Chrome first
	KeepAwakeMin int      `json:"keepAwakeMin"`
}

// Validate normalises a target. It also keeps quotes and control characters
// out, since the value ends up on a Windows command line.
func (t *Target) Validate() error {
	t.Value = strings.TrimSpace(t.Value)
	if t.Value == "" || len(t.Value) > 2000 {
		return errors.New("empty or too long entry")
	}
	for _, r := range t.Value {
		if r < 32 || r == '"' {
			return errors.New("entry contains characters that are not allowed")
		}
	}
	switch t.Kind {
	case "url":
		if !strings.Contains(t.Value, "://") {
			t.Value = "https://" + t.Value
		}
		u, err := url.Parse(t.Value)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%q is not a web address", t.Value)
		}
		t.Value = strings.ReplaceAll(u.String(), " ", "%20")
	case "app":
		if strings.HasPrefix(t.Value, `\\`) || strings.HasPrefix(t.Value, "//") {
			return errors.New("programs on network shares are not allowed")
		}
	default:
		return errors.New("unknown entry type")
	}
	return nil
}

func (r *Routine) Validate() error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" || len(r.Name) > 100 {
		return errors.New("the routine needs a name")
	}
	if len(r.Targets) == 0 || len(r.Targets) > 20 {
		return errors.New("add between 1 and 20 things to open")
	}
	for i := range r.Targets {
		if err := r.Targets[i].Validate(); err != nil {
			return err
		}
	}
	if r.KeepAwakeMin < 0 || r.KeepAwakeMin > 240 {
		return errors.New("keep-awake must be 0 to 240 minutes")
	}
	switch r.Trigger {
	case "signin":
	case "time":
		if _, err := time.Parse("15:04", r.Time); err != nil {
			return errors.New("time must look like 07:30")
		}
		if len(r.Days) == 0 {
			return errors.New("choose at least one day")
		}
		for _, d := range r.Days {
			if d < 0 || d > 6 {
				return errors.New("invalid day")
			}
		}
	default:
		return errors.New("unknown trigger")
	}
	return nil
}

// Next returns the first scheduled time strictly after t, or zero if none.
func (r Routine) Next(t time.Time) time.Time {
	if !r.Enabled || r.Trigger != "time" {
		return time.Time{}
	}
	c, err := time.Parse("15:04", r.Time)
	if err != nil {
		return time.Time{}
	}
	for i := 0; i <= 7; i++ {
		// time.Date (not +24h) keeps the wall-clock time across daylight saving.
		n := time.Date(t.Year(), t.Month(), t.Day()+i, c.Hour(), c.Minute(), 0, 0, t.Location())
		if !n.After(t) {
			continue
		}
		for _, d := range r.Days {
			if int(n.Weekday()) == d {
				return n
			}
		}
	}
	return time.Time{}
}

// CatchUp is how late a missed routine may still run (laptop off or asleep).
const CatchUp = 4 * time.Hour

// Due returns routines scheduled in (last, now], each at most once.
func Due(rs []Routine, last, now time.Time) []Routine {
	if last.Before(now.Add(-CatchUp)) {
		last = now.Add(-CatchUp)
	}
	var out []Routine
	for _, r := range rs {
		if n := r.Next(last); !n.IsZero() && !n.After(now) {
			out = append(out, r)
		}
	}
	return out
}

// NextWake returns the earliest upcoming routine time.
func NextWake(rs []Routine, now time.Time) time.Time {
	var best time.Time
	for _, r := range rs {
		if n := r.Next(now); !n.IsZero() && (best.IsZero() || n.Before(best)) {
			best = n
		}
	}
	return best
}

func (s *Store) Routines() ([]Routine, error) {
	r := []Routine{}
	return r, s.read("routines.json", &r)
}

func (s *Store) SaveRoutine(r Routine) (Routine, error) {
	if err := r.Validate(); err != nil {
		return r, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.Routines()
	if err != nil {
		return r, err
	}
	if r.ID == "" {
		if len(rs) >= 50 {
			return r, errors.New("too many routines")
		}
		b := make([]byte, 6)
		rand.Read(b)
		r.ID = hex.EncodeToString(b)
		return r, s.write("routines.json", append(rs, r))
	}
	for i := range rs {
		if rs[i].ID == r.ID {
			rs[i] = r
			return r, s.write("routines.json", rs)
		}
	}
	return r, errors.New("that routine no longer exists")
}

func (s *Store) DeleteRoutine(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.Routines()
	if err != nil {
		return err
	}
	out := []Routine{}
	for _, r := range rs {
		if r.ID != id {
			out = append(out, r)
		}
	}
	return s.write("routines.json", out)
}

type schedState struct {
	LastCheck time.Time `json:"lastCheck"`
	Pending   []string  `json:"pending"`
}

// Scheduler decides when routines run. Run reports false when nobody is signed
// in to Windows; the routine then waits for the next sign-in.
type Scheduler struct {
	Store *Store
	Run   func(Routine) bool
	Log   func(string, ...any)
}

func (s *Scheduler) save(st schedState) {
	if err := s.Store.write("schedule.json", st); err != nil {
		s.Log("saving schedule: %v", err)
	}
}

// Tick runs whatever became due since the previous tick.
func (s *Scheduler) Tick(now time.Time) {
	var st schedState
	if err := s.Store.read("schedule.json", &st); err != nil {
		s.Log("reading schedule: %v", err)
	}
	last := st.LastCheck
	if last.IsZero() || last.After(now) {
		last = now
	}
	rs, err := s.Store.Routines()
	if err != nil {
		s.Log("reading routines: %v", err)
		return
	}
	st.LastCheck = now
	due := Due(rs, last.In(now.Location()), now)
	for _, r := range due {
		st.Pending = append(st.Pending, r.ID)
	}
	// Record before running: a crash must not make a routine run in a loop.
	pending := st.Pending
	st.Pending = nil
	s.save(st)
	seen := map[string]bool{}
	for _, id := range pending {
		for _, r := range rs {
			if r.ID == id && r.Enabled && !seen[id] {
				seen[id] = true
				if !s.Run(r) {
					st.Pending = append(st.Pending, id)
				}
			}
		}
	}
	if len(st.Pending) > 0 {
		s.save(st)
	}
}

// SignedIn runs the "when I sign in" routines.
func (s *Scheduler) SignedIn() {
	rs, err := s.Store.Routines()
	if err != nil {
		s.Log("reading routines: %v", err)
		return
	}
	for _, r := range rs {
		if r.Enabled && r.Trigger == "signin" {
			s.Run(r)
		}
	}
}
