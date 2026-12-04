// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package state keeps sweep's debounce state ($XDG_STATE_HOME/sweep/state.json)
// and decides what 'sweep check' should do.
package state

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/albuquerquesz/sweep/internal/disk"
)

// State is persisted between runs.
type State struct {
	LastCheck     time.Time                `json:"last_check"`
	LastLevel     disk.Level               `json:"last_level"`
	Notified      map[disk.Level]time.Time `json:"notified,omitempty"`
	LastAutoClean time.Time                `json:"last_auto_clean"`
	Estimate      int64                    `json:"estimate_bytes"`
	EstimateAt    time.Time                `json:"estimate_at"`
}

// Store reads and writes the state file.
type Store struct{ Path string }

// New returns the store under stateDir.
func New(stateDir string) Store { return Store{Path: filepath.Join(stateDir, "state.json")} }

// Load returns the state; a missing or corrupt file yields a zero state.
func (s Store) Load() State {
	var st State
	b, err := os.ReadFile(s.Path)
	if err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.LastLevel == "" {
		st.LastLevel = disk.OK
	}
	return st
}

// Save writes atomically (unique temp file + rename). Prefer Update when
// other sweep processes may write concurrently.
func (s Store) Save(st State) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.Path), ".state-*.json.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Update loads the state, lets fn modify it and saves it, all under an
// exclusive lock on state.json.lock, so 'sweep check' and a concurrent
// waybar/status estimate refresh never overwrite each other's fields. fn
// returns false to leave the file unchanged. Keep fn short: it holds the lock.
func (s Store) Update(fn func(*State) bool) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(s.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	st := s.Load()
	if !fn(&st) {
		return nil
	}
	return s.Save(st)
}

// Exists reports whether the state file exists.
func (s Store) Exists() bool {
	_, err := os.Stat(s.Path)
	return !errors.Is(err, fs.ErrNotExist)
}

// Decision is what check should do now.
type Decision struct {
	Level     disk.Level
	Notify    bool
	AutoClean bool
	Reason    string
}

// Decide applies the cooldown policy:
//   - ok: nothing; the level resets so the next warning notifies at once.
//   - warn: notify if the level got worse, or the cooldown since the last
//     warn notification elapsed.
//   - critical: auto-clean (unless autoLevel is "none") if the level got
//     worse or the cooldown since the last auto clean elapsed; otherwise
//     notify under the same cooldown rule as warn.
func Decide(st State, level disk.Level, autoLevel string, cooldown time.Duration, now time.Time) Decision {
	d := Decision{Level: level}
	worse := level.Rank() > st.LastLevel.Rank()
	since := func(t time.Time) bool { return t.IsZero() || now.Sub(t) >= cooldown }
	switch level {
	case disk.OK:
		d.Reason = "free space is above the warning threshold"
	case disk.Warn:
		switch {
		case worse:
			d.Notify, d.Reason = true, "level rose to warn"
		case since(st.Notified[disk.Warn]):
			d.Notify, d.Reason = true, "cooldown elapsed"
		default:
			d.Reason = "notified recently (cooldown)"
		}
	case disk.Critical:
		if autoLevel != "none" && (worse || since(st.LastAutoClean)) {
			d.AutoClean, d.Notify = true, true
			d.Reason = "free space below act threshold"
			return d
		}
		switch {
		case worse:
			d.Notify, d.Reason = true, "level rose to critical"
		case since(st.Notified[disk.Critical]):
			d.Notify, d.Reason = true, "cooldown elapsed"
		default:
			d.Reason = "acted or notified recently (cooldown)"
		}
	}
	return d
}

// Apply records a decision's effects in st.
func Apply(st State, d Decision, now time.Time) State {
	st.LastCheck = now
	st.LastLevel = d.Level
	if st.Notified == nil {
		st.Notified = map[disk.Level]time.Time{}
	}
	if d.Level == disk.OK {
		st.Notified = map[disk.Level]time.Time{}
	}
	if d.Notify {
		st.Notified[d.Level] = now
	}
	if d.AutoClean {
		st.LastAutoClean = now
	}
	return st
}
