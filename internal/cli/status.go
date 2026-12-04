// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/albuquerquesz/sweep/internal/disk"
	"github.com/albuquerquesz/sweep/internal/history"
	"github.com/albuquerquesz/sweep/internal/rules"
	"github.com/albuquerquesz/sweep/internal/state"
)

// MountStatus is one watched filesystem in `sweep status --json`.
type MountStatus struct {
	Mount       string     `json:"mount"`
	Total       int64      `json:"total_bytes"`
	Free        int64      `json:"free_bytes"`
	UsedPercent int        `json:"used_percent"`
	Level       disk.Level `json:"level"`
	WarnBelow   int64      `json:"warn_below_bytes"`
	ActBelow    int64      `json:"act_below_bytes"`
	Btrfs       bool       `json:"btrfs"`
}

// Status is the `sweep status --json` document.
type Status struct {
	Level        disk.Level    `json:"level"`
	Mounts       []MountStatus `json:"mounts"`
	WarnFree     string        `json:"warn_free"`
	ActFree      string        `json:"act_free"`
	LastCheck    *time.Time    `json:"last_check,omitempty"`
	LastClean    *time.Time    `json:"last_clean,omitempty"`
	LastFreed    int64         `json:"last_clean_freed_bytes,omitempty"`
	Mole         bool          `json:"mole_installed"`
	MoleVersion  string        `json:"mole_version,omitempty"`
	Reclaimable  int64         `json:"reclaimable_bytes"`
	EstimateNote string        `json:"reclaimable_note"`
}

// Waybar is one line for a waybar custom module (return-type json).
type Waybar struct {
	Text       string `json:"text"`
	Alt        string `json:"alt"`
	Tooltip    string `json:"tooltip"`
	Class      string `json:"class"`
	Percentage int    `json:"percentage"`
}

const estimateTTL = 30 * time.Minute

// reclaimable returns a fast estimate of safe-level sweep rules, cached in
// state.json so frequent waybar polls don't walk caches every time.
func (a *App) reclaimable(ctx context.Context) int64 {
	st := a.state()
	s := st.Load()
	now := a.Now()
	if !s.EstimateAt.IsZero() && now.Sub(s.EstimateAt) < estimateTTL && now.After(s.EstimateAt) {
		return s.Estimate
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res := rules.Discover(ctx, a.env(true), rules.Safe)
	total := res.Total()
	// Re-read under the lock and touch only the estimate: 'sweep check' may
	// have recorded cooldowns while Discover ran.
	_ = st.Update(func(cur *state.State) bool {
		cur.Estimate, cur.EstimateAt = total, now
		return true
	})
	return total
}

func (a *App) buildStatus(ctx context.Context) (Status, error) {
	us, err := a.usages()
	if err != nil {
		return Status{}, err
	}
	worst, ls := a.levels(us)
	s := Status{Level: worst, WarnFree: a.Cfg.WarnFree.String(), ActFree: a.Cfg.ActFree.String()}
	for i, u := range us {
		s.Mounts = append(s.Mounts, MountStatus{
			Mount: u.Mount, Total: u.Total, Free: u.Free, UsedPercent: u.UsedPercent(),
			Level: ls[i], WarnBelow: a.Cfg.WarnFree.For(u.Total), ActBelow: a.Cfg.ActFree.For(u.Total), Btrfs: u.Btrfs,
		})
	}
	stt := a.state().Load()
	if !stt.LastCheck.IsZero() {
		t := stt.LastCheck
		s.LastCheck = &t
	}
	if hs, err := a.history().Read(); err == nil {
		if e, ok := history.Last(hs, "clean"); ok {
			t := e.Time
			s.LastClean = &t
			s.LastFreed = e.Freed
		}
	}
	if in, ok := a.mole(); ok {
		s.Mole, s.MoleVersion = true, in.Version
	}
	s.Reclaimable = a.reclaimable(ctx)
	s.EstimateNote = "known dev caches only (safe level, excluding Mole and command-only caches); run 'sweep scan' for everything"
	return s, nil
}

func (a *App) cmdStatus(ctx context.Context, name string, args []string) error {
	fs := a.flags(name)
	asJSON := fs.Bool("json", false, "print JSON")
	waybar := fs.Bool("waybar", false, "print one JSON line for waybar")
	if err := a.parse(fs, args); err != nil {
		return err
	}
	s, err := a.buildStatus(ctx)
	if err != nil {
		if *waybar {
			a.waybarError(err)
			return nil
		}
		return err
	}
	switch {
	case *waybar:
		b, _ := json.Marshal(a.waybar(s))
		fmt.Fprintln(a.Out, string(b))
	case *asJSON:
		enc := json.NewEncoder(a.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(s)
	default:
		a.printStatus(s)
	}
	return nil
}

// waybarError prints the one-line error module documented in docs/waybar.md.
func (a *App) waybarError(err error) {
	b, _ := json.Marshal(Waybar{Text: "?", Alt: "error", Tooltip: "sweep: " + err.Error(), Class: "error"})
	fmt.Fprintln(a.Out, string(b))
}

// WaybarFor renders a status for waybar. Exposed for tests.
func (a *App) waybar(s Status) Waybar {
	// Show the mount with the worst level (first one on ties).
	idx := 0
	for i, m := range s.Mounts {
		if m.Level.Rank() > s.Mounts[idx].Level.Rank() {
			idx = i
		}
	}
	m := s.Mounts[idx]
	var tt []string
	for _, mm := range s.Mounts {
		tt = append(tt, fmt.Sprintf("%s  %s free of %s (%d%% used) · %s", mm.Mount, human(mm.Free), human(mm.Total), mm.UsedPercent, mm.Level))
	}
	tt = append(tt, fmt.Sprintf("warn below %s · act below %s", s.WarnFree, s.ActFree))
	tt = append(tt, fmt.Sprintf("~%s reclaimable by sweep (safe)", human(s.Reclaimable)))
	if s.LastClean != nil {
		tt = append(tt, fmt.Sprintf("last clean %s, freed %s", ago(a.Now(), *s.LastClean), human(s.LastFreed)))
	}
	if s.Mole {
		tt = append(tt, "Mole installed")
	}
	return Waybar{
		Text:       human(m.Free),
		Alt:        string(s.Level),
		Tooltip:    strings.Join(tt, "\n"),
		Class:      string(s.Level),
		Percentage: m.UsedPercent,
	}
}

func levelMark(l disk.Level) string {
	switch l {
	case disk.Warn:
		return "WARN"
	case disk.Critical:
		return "CRITICAL"
	}
	return "ok"
}

func (a *App) printStatus(s Status) {
	w := a.Out
	fmt.Fprintf(w, "Level: %s\n\n", levelMark(s.Level))
	for _, m := range s.Mounts {
		fs := ""
		if m.Btrfs {
			fs = "  btrfs"
		}
		fmt.Fprintf(w, "  %-12s %8s free of %-8s %3d%% used  %-8s (warn < %s, act < %s)%s\n",
			m.Mount, human(m.Free), human(m.Total), m.UsedPercent, levelMark(m.Level), human(m.WarnBelow), human(m.ActBelow), fs)
	}
	fmt.Fprintf(w, "\nThresholds:   warn_free=%s  act_free=%s  auto on act: %s\n", s.WarnFree, s.ActFree, a.Cfg.AutoLevelOnAct)
	lc := "never"
	if s.LastCheck != nil {
		lc = ago(a.Now(), *s.LastCheck)
	}
	fmt.Fprintf(w, "Last check:   %s\n", lc)
	if s.LastClean != nil {
		fmt.Fprintf(w, "Last clean:   %s (freed %s)\n", ago(a.Now(), *s.LastClean), human(s.LastFreed))
	} else {
		fmt.Fprintf(w, "Last clean:   never\n")
	}
	if s.Mole {
		v := s.MoleVersion
		if v == "" {
			v = "unknown version"
		}
		fmt.Fprintf(w, "Mole:         installed (%s) - safe/deep cleans delegate to mo\n", v)
	} else {
		fmt.Fprintf(w, "Mole:         not installed - sweep uses its own rules (see 'sweep doctor')\n")
	}
	if s.Reclaimable > 0 {
		fmt.Fprintf(w, "Reclaimable:  ~%s in known dev caches ('sweep scan' for the full list)\n", human(s.Reclaimable))
	} else {
		fmt.Fprintf(w, "Reclaimable:  nothing in known dev caches ('sweep scan' for the full list)\n")
	}
}
