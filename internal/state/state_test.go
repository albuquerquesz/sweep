// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package state

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/albuquerquesz/sweep/internal/disk"
)

func TestDecide(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cd := 6 * time.Hour
	recent := now.Add(-1 * time.Hour)
	old := now.Add(-7 * time.Hour)
	tests := []struct {
		name      string
		st        State
		level     disk.Level
		auto      string
		notify    bool
		autoClean bool
	}{
		{"ok does nothing", State{LastLevel: disk.Warn}, disk.OK, "safe", false, false},
		{"first warn notifies", State{LastLevel: disk.OK}, disk.Warn, "safe", true, false},
		{"warn within cooldown is quiet", State{LastLevel: disk.Warn, Notified: map[disk.Level]time.Time{disk.Warn: recent}}, disk.Warn, "safe", false, false},
		{"warn after cooldown notifies", State{LastLevel: disk.Warn, Notified: map[disk.Level]time.Time{disk.Warn: old}}, disk.Warn, "safe", true, false},
		{"critical cleans", State{LastLevel: disk.Warn}, disk.Critical, "safe", true, true},
		{"critical rising cleans despite recent clean", State{LastLevel: disk.Warn, LastAutoClean: recent}, disk.Critical, "safe", true, true},
		{"critical repeated within cooldown is quiet", State{LastLevel: disk.Critical, LastAutoClean: recent, Notified: map[disk.Level]time.Time{disk.Critical: recent}}, disk.Critical, "safe", false, false},
		{"critical after cooldown cleans again", State{LastLevel: disk.Critical, LastAutoClean: old}, disk.Critical, "deep", true, true},
		{"auto none only notifies", State{LastLevel: disk.Warn}, disk.Critical, "none", true, false},
		{"auto none quiet in cooldown", State{LastLevel: disk.Critical, Notified: map[disk.Level]time.Time{disk.Critical: recent}}, disk.Critical, "none", false, false},
		{"drop from critical to warn within cooldown quiet", State{LastLevel: disk.Critical, Notified: map[disk.Level]time.Time{disk.Warn: recent}}, disk.Warn, "safe", false, false},
	}
	for _, tt := range tests {
		d := Decide(tt.st, tt.level, tt.auto, cd, now)
		if d.Notify != tt.notify || d.AutoClean != tt.autoClean {
			t.Errorf("%s: got notify=%v clean=%v (%s), want notify=%v clean=%v", tt.name, d.Notify, d.AutoClean, d.Reason, tt.notify, tt.autoClean)
		}
	}
}

func TestCooldownSequence(t *testing.T) {
	// Simulate hourly checks while free space stays in "warn".
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	st := State{LastLevel: disk.OK}
	var notified []int
	for h := 0; h < 13; h++ {
		at := now.Add(time.Duration(h) * time.Hour)
		d := Decide(st, disk.Warn, "safe", 6*time.Hour, at)
		if d.Notify {
			notified = append(notified, h)
		}
		st = Apply(st, d, at)
	}
	if len(notified) != 3 || notified[0] != 0 || notified[1] != 6 || notified[2] != 12 {
		t.Errorf("notified at hours %v, want [0 6 12]", notified)
	}
	// Recovering to ok resets: the next warn notifies immediately.
	st = Apply(st, Decide(st, disk.OK, "safe", 6*time.Hour, now.Add(13*time.Hour)), now.Add(13*time.Hour))
	if d := Decide(st, disk.Warn, "safe", 6*time.Hour, now.Add(14*time.Hour)); !d.Notify {
		t.Error("warn after recovery should notify")
	}
}

func TestStoreRoundTrip(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "sweep"))
	if st := s.Load(); st.LastLevel != disk.OK {
		t.Errorf("zero state level = %q", st.LastLevel)
	}
	now := time.Now().Truncate(time.Second)
	in := State{LastCheck: now, LastLevel: disk.Warn, Notified: map[disk.Level]time.Time{disk.Warn: now}, Estimate: 42}
	if err := s.Save(in); err != nil {
		t.Fatal(err)
	}
	out := s.Load()
	if !out.LastCheck.Equal(now) || out.LastLevel != disk.Warn || out.Estimate != 42 || !out.Notified[disk.Warn].Equal(now) {
		t.Errorf("round trip = %+v", out)
	}
}

// Two writers updating different fields concurrently must not lose either
// update (waybar's estimate refresh vs. check's cooldown bookkeeping).
func TestUpdateNoLostUpdate(t *testing.T) {
	s := New(t.TempDir())
	now := time.Now().Truncate(time.Second)
	started := make(chan struct{})
	done := make(chan error)
	go func() {
		done <- s.Update(func(st *State) bool {
			close(started)
			time.Sleep(50 * time.Millisecond)
			st.Estimate, st.EstimateAt = 42, now
			return true
		})
	}()
	<-started
	if err := s.Update(func(st *State) bool {
		st.LastAutoClean = now
		st.Notified = map[disk.Level]time.Time{disk.Critical: now}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := s.Load()
	if got.Estimate != 42 || !got.LastAutoClean.Equal(now) || !got.Notified[disk.Critical].Equal(now) {
		t.Errorf("lost update: %+v", got)
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(s.Path), "*.tmp"))
	if len(matches) != 0 {
		t.Errorf("temp files left: %v", matches)
	}
}
