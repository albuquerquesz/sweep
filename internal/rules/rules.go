// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package rules discovers what sweep may reclaim. Rules only look; they never
// delete. Every item they return carries the safety.Allow the executor must
// pass to the safety.Remover.
package rules

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/proc"
	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/safety"
)

// Level is a clean level.
type Level string

const (
	Safe Level = "safe"
	Deep Level = "deep"
)

// ParseLevel validates a level name.
func ParseLevel(s string) (Level, bool) {
	switch Level(s) {
	case Safe, Deep:
		return Level(s), true
	}
	return "", false
}

// Command is a tool-native cleanup command.
type Command struct {
	Cmd     run.Cmd
	RetryIf string // retry once if the failed output contains this
	Mole    bool
}

// Item is one reclaimable thing.
type Item struct {
	Rule       string   `json:"rule"`
	Label      string   `json:"label"`
	Level      Level    `json:"level"`
	Path       string   `json:"path,omitempty"`
	AlsoRemove []string `json:"also_remove,omitempty"`
	Bytes      int64    `json:"bytes"`
	Approx     bool     `json:"approx,omitempty"` // estimate or upper bound
	Note       string   `json:"note,omitempty"`

	Allow    safety.Allow `json:"-"`
	Command  *Command     `json:"-"`
	Pre      []Item       `json:"-"` // path removals run before Command
	Fallback []Item       `json:"-"` // path removals if Command fails
	CmdLine  string       `json:"command,omitempty"`
	// Recheck runs right before execution (after any confirmation prompt);
	// a non-empty reason skips the item. Used for "is something running
	// inside this directory now?" checks.
	Recheck func() string `json:"-"`
}

// IsCommand reports whether the item runs a command.
func (it Item) IsCommand() bool { return it.Command != nil }

// Skip is a rule that found something but declined to act, with the reason.
type Skip struct {
	Rule   string `json:"rule"`
	Path   string `json:"path,omitempty"`
	Reason string `json:"reason"`
}

// Env is everything a rule may consult.
type Env struct {
	Paths   config.Paths
	Cfg     *config.Config
	Runner  run.Runner
	Procs   proc.Lister
	Checker *safety.Remover // used read-only (Check) to drop refused items
	Now     time.Time
	// Fast skips anything that runs external commands or walks project trees.
	Fast bool
	// MoleClean is true when 'mo clean' is part of the plan; rules Mole
	// already covers then step aside.
	MoleClean bool
}

func (e *Env) home(rel string) string  { return filepath.Join(e.Paths.Home, rel) }
func (e *Env) cache(rel string) string { return filepath.Join(e.Paths.CacheHome, rel) }
func (e *Env) data(rel string) string  { return filepath.Join(e.Paths.DataHome, rel) }

func (e *Env) has(tool string) bool {
	if e.Runner == nil {
		return false
	}
	_, err := e.Runner.LookPath(tool)
	return err == nil
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// Rule discovers items.
type Rule struct {
	Name  string
	Level Level
	// MoleCovers marks rules 'mo clean' already handles.
	MoleCovers bool
	Scan       func(ctx context.Context, e *Env) ([]Item, []Skip)
}

// All returns every rule in plan order.
func All() []Rule {
	return []Rule{
		{Name: "bun-cache", Level: Safe, MoleCovers: true, Scan: scanBun},
		{Name: "pnpm-store", Level: Safe, Scan: scanPnpm},
		{Name: "npm-cache", Level: Safe, MoleCovers: true, Scan: scanNpm},
		{Name: "yarn-cache", Level: Safe, Scan: scanYarn},
		{Name: "uv-cache", Level: Safe, Scan: scanUv},
		{Name: "aged-dev-caches", Level: Safe, Scan: scanAgedCaches},
		{Name: "flatpak-cache", Level: Safe, MoleCovers: true, Scan: scanFlatpak},
		{Name: "aur-build-cache", Level: Safe, MoleCovers: true, Scan: scanAUR},
		{Name: "trash", Level: Safe, Scan: scanTrash},
		{Name: "turbo", Level: Deep, Scan: scanTurbo},
		{Name: "agent-worktree-node-modules", Level: Deep, Scan: scanWorktrees},
		{Name: "docker-builder", Level: Deep, Scan: scanDocker},
	}
}

// Result is the output of Discover.
type Result struct {
	Items []Item `json:"items"`
	Skips []Skip `json:"skipped"`
}

// Total sums item bytes.
func (r Result) Total() int64 {
	var t int64
	for _, it := range r.Items {
		t += it.Bytes
	}
	return t
}

// Discover runs every rule up to level concurrently and filters out items
// the safety checker would refuse.
func Discover(ctx context.Context, e *Env, level Level) Result {
	rs := All()
	type out struct {
		items []Item
		skips []Skip
	}
	outs := make([]out, len(rs))
	var wg sync.WaitGroup
	for i, r := range rs {
		if r.Level == Deep && level != Deep {
			continue
		}
		if r.MoleCovers && e.MoleClean {
			continue
		}
		wg.Add(1)
		go func(i int, r Rule) {
			defer wg.Done()
			items, skips := r.Scan(ctx, e)
			for j := range items {
				items[j].Rule = r.Name
				items[j].Level = r.Level
			}
			for j := range skips {
				skips[j].Rule = r.Name
			}
			outs[i] = out{items, skips}
		}(i, r)
	}
	wg.Wait()
	var res Result
	for _, o := range outs {
		for _, it := range o.items {
			if it.Path != "" && !it.IsCommand() && e.Checker != nil {
				if _, err := e.Checker.Check(it.Path, it.Allow); err != nil {
					if err != safety.ErrGone {
						res.Skips = append(res.Skips, Skip{Rule: it.Rule, Path: it.Path, Reason: err.Error()})
					}
					continue
				}
			}
			res.Items = append(res.Items, it)
		}
		res.Skips = append(res.Skips, o.skips...)
	}
	return res
}

// SortBySize orders items largest first.
func SortBySize(items []Item) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Bytes > items[j].Bytes })
}
