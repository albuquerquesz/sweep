// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package config loads and validates sweep's TOML configuration and resolves
// the XDG locations sweep uses.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Raw mirrors the TOML file. Sizes and durations are strings so the file stays
// human friendly ("40G", "10%", "6h").
type Raw struct {
	Mounts             []string `toml:"mounts"`
	WarnFree           string   `toml:"warn_free"`
	ActFree            string   `toml:"act_free"`
	AutoLevelOnAct     string   `toml:"auto_level_on_act"`
	ProjectRoots       []string `toml:"project_roots"`
	AgentWorktreeGlobs []string `toml:"agent_worktree_globs"`
	StaleDays          int      `toml:"stale_days"`
	TurboMax           string   `toml:"turbo_max"`
	CacheMaxAgeDays    int      `toml:"cache_max_age_days"`
	TrashMaxAgeDays    int      `toml:"trash_max_age_days"`
	Notify             bool     `toml:"notify"`
	Cooldown           string   `toml:"cooldown"`
	Protect            []string `toml:"protect"`
	WaybarSignal       int      `toml:"waybar_signal"`
	MolePurge          bool     `toml:"mole_purge"`
}

// Config is the validated, expanded configuration.
type Config struct {
	Mounts             []string
	WarnFree           Threshold
	ActFree            Threshold
	AutoLevelOnAct     string // "safe", "deep" or "none"
	ProjectRoots       []string
	AgentWorktreeGlobs []string
	StaleDays          int
	TurboMax           int64
	CacheMaxAgeDays    int
	TrashMaxAgeDays    int
	Notify             bool
	Cooldown           time.Duration
	Protect            []string
	WaybarSignal       int
	MolePurge          bool

	Raw      Raw      // the values as configured, before expansion
	Source   string   // file the config was read from ("" = defaults)
	Warnings []string // non-fatal problems (unknown keys, missing roots)
}

// DefaultRaw returns the documented defaults.
func DefaultRaw() Raw {
	return Raw{
		Mounts:             []string{"/"},
		WarnFree:           "40G",
		ActFree:            "15G",
		AutoLevelOnAct:     "safe",
		ProjectRoots:       []string{"~/www", "~/projects", "~/code", "~/dev", "~/src"},
		AgentWorktreeGlobs: []string{".claude/worktrees/*", "orca/workspaces/*/*"},
		StaleDays:          7,
		TurboMax:           "5G",
		CacheMaxAgeDays:    30,
		TrashMaxAgeDays:    30,
		Notify:             true,
		Cooldown:           "6h",
		Protect:            []string{},
		WaybarSignal:       0,
		MolePurge:          false,
	}
}

// DefaultTOML is written by `sweep config init`.
const DefaultTOML = `# sweep configuration
# Location: $XDG_CONFIG_HOME/sweep/config.toml (default ~/.config/sweep/config.toml)

# Mount points to watch. Mounts on the same filesystem are reported once.
mounts = ["/"]

# Thresholds on FREE space. Absolute sizes ("40G", "512M") or a percentage of
# the filesystem size ("10%"). warn_free must be larger than act_free.
warn_free = "40G"   # below this: desktop notification with a "Clean now" button
act_free  = "15G"   # below this: run the automatic clean level below

# What 'sweep check' runs on its own when free space drops below act_free:
# "safe" (default), "deep" (explicit opt-in) or "none".
auto_level_on_act = "safe"

# Where your code lives. Only directories that exist are used.
project_roots = ["~/www", "~/projects", "~/code", "~/dev", "~/src"]

# Agent worktrees (relative to $HOME, each project root, and repos up to two
# levels below a project root). Only node_modules inside STALE worktrees are
# removed, and only by 'sweep clean --level deep'.
# Other common locations: ".codex/worktrees/*", ".cursor/worktrees/*", ".t3/worktrees/*/*"
agent_worktree_globs = [".claude/worktrees/*", "orca/workspaces/*/*"]

# A worktree is stale when its last commit, index and HEAD are older than this.
stale_days = 7

# .turbo directories under project roots larger than this are removed (deep).
turbo_max = "5G"

# Dev caches (playwright, puppeteer, electron, gradle, flatpak app caches)
# untouched for this many days are removed.
cache_max_age_days = 30

# Trash entries deleted more than this many days ago are emptied.
trash_max_age_days = 30

# Desktop notifications.
notify = true

# Minimum time between two notifications for the same level, and between two
# automatic cleans.
cooldown = "6h"

# Paths sweep never touches (nor anything inside them, nor their parents).
protect = []

# Mole (optional): when installed, 'sweep clean' runs 'mo clean' first. Mole
# decides on its own what to delete: protect, the worktree staleness rules and
# the "main checkouts are never touched" rule do NOT apply to it, so sweep
# skips Mole entirely while protect is non-empty.
# 'mo purge --yes' (deep level) deletes build artifacts such as node_modules
# in every project Mole rates old, main checkouts included. It only runs
# when you opt in here.
mole_purge = false

# Waybar: if > 0, sweep runs 'pkill -RTMIN+N waybar' after a clean so a
# custom module with "signal": N refreshes. See docs/waybar.md.
waybar_signal = 0
`

// Paths groups the XDG locations sweep uses.
type Paths struct {
	Home       string
	ConfigHome string
	StateHome  string
	CacheHome  string
	DataHome   string
}

// ResolvePaths reads HOME and the XDG variables. Relative XDG values are
// ignored, as the spec requires.
func ResolvePaths() (Paths, error) {
	home := os.Getenv("HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, err
		}
		home = h
	}
	if !filepath.IsAbs(home) {
		return Paths{}, fmt.Errorf("HOME %q is not absolute", home)
	}
	home = filepath.Clean(home)
	xdg := func(env, def string) string {
		v := os.Getenv(env)
		if v != "" && filepath.IsAbs(v) {
			return filepath.Clean(v)
		}
		return filepath.Join(home, def)
	}
	return Paths{
		Home:       home,
		ConfigHome: xdg("XDG_CONFIG_HOME", ".config"),
		StateHome:  xdg("XDG_STATE_HOME", ".local/state"),
		CacheHome:  xdg("XDG_CACHE_HOME", ".cache"),
		DataHome:   xdg("XDG_DATA_HOME", ".local/share"),
	}, nil
}

// File returns the config file path.
func (p Paths) File() string { return filepath.Join(p.ConfigHome, "sweep", "config.toml") }

// StateDir returns sweep's state directory.
func (p Paths) StateDir() string { return filepath.Join(p.StateHome, "sweep") }

// Expand replaces a leading ~ with home and cleans the path.
func Expand(p, home string) string {
	p = strings.TrimSpace(p)
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// Load reads the config file (if present) on top of the defaults.
func Load(p Paths) (*Config, error) {
	raw := DefaultRaw()
	src := ""
	data, err := os.ReadFile(p.File())
	switch {
	case err == nil:
		md, derr := toml.Decode(string(data), &raw)
		if derr != nil {
			return nil, fmt.Errorf("%s: %w", p.File(), derr)
		}
		src = p.File()
		cfg, verr := Validate(raw, p.Home)
		if verr != nil {
			return nil, fmt.Errorf("%s: %w", p.File(), verr)
		}
		var unknown []string
		for _, k := range md.Undecoded() {
			unknown = append(unknown, k.String())
		}
		sort.Strings(unknown)
		for _, k := range unknown {
			cfg.Warnings = append(cfg.Warnings, "unknown config key: "+k)
		}
		cfg.Source = src
		return cfg, nil
	case errors.Is(err, fs.ErrNotExist):
		return Validate(raw, p.Home)
	default:
		return nil, err
	}
}

// Validate converts a Raw config into a Config.
func Validate(r Raw, home string) (*Config, error) {
	c := &Config{
		AgentWorktreeGlobs: r.AgentWorktreeGlobs,
		StaleDays:          r.StaleDays,
		CacheMaxAgeDays:    r.CacheMaxAgeDays,
		TrashMaxAgeDays:    r.TrashMaxAgeDays,
		Notify:             r.Notify,
		WaybarSignal:       r.WaybarSignal,
		MolePurge:          r.MolePurge,
		Raw:                r,
	}
	var err error
	if c.WarnFree, err = ParseThreshold(r.WarnFree); err != nil {
		return nil, fmt.Errorf("warn_free: %w", err)
	}
	if c.ActFree, err = ParseThreshold(r.ActFree); err != nil {
		return nil, fmt.Errorf("act_free: %w", err)
	}
	// Same-kind thresholds can be compared now; mixed kinds are checked per
	// mount (ThresholdProblem, reported by every command that reads a mount).
	if (c.WarnFree.Percent > 0) == (c.ActFree.Percent > 0) {
		if c.WarnFree.For(100*TiB) <= c.ActFree.For(100*TiB) {
			return nil, fmt.Errorf("warn_free (%s) must be larger than act_free (%s)", c.WarnFree, c.ActFree)
		}
	}
	switch r.AutoLevelOnAct {
	case "safe", "deep", "none":
		c.AutoLevelOnAct = r.AutoLevelOnAct
	case "":
		c.AutoLevelOnAct = "none"
	default:
		return nil, fmt.Errorf("auto_level_on_act: %q (want safe, deep or none)", r.AutoLevelOnAct)
	}
	if c.TurboMax, err = ParseSize(r.TurboMax); err != nil {
		return nil, fmt.Errorf("turbo_max: %w", err)
	}
	if c.Cooldown, err = time.ParseDuration(strings.TrimSpace(r.Cooldown)); err != nil || c.Cooldown < 0 {
		return nil, fmt.Errorf("cooldown: invalid duration %q (want e.g. 6h, 30m)", r.Cooldown)
	}
	if c.StaleDays < 1 {
		return nil, fmt.Errorf("stale_days must be >= 1")
	}
	if c.CacheMaxAgeDays < 1 {
		return nil, fmt.Errorf("cache_max_age_days must be >= 1")
	}
	if c.TrashMaxAgeDays < 1 {
		return nil, fmt.Errorf("trash_max_age_days must be >= 1")
	}
	if c.WaybarSignal < 0 || c.WaybarSignal > 30 {
		return nil, fmt.Errorf("waybar_signal must be between 0 and 30")
	}
	if len(r.Mounts) == 0 {
		return nil, fmt.Errorf("mounts: at least one mount is required")
	}
	for _, m := range r.Mounts {
		e := Expand(m, home)
		if !filepath.IsAbs(e) {
			return nil, fmt.Errorf("mounts: %q is not absolute", m)
		}
		c.Mounts = append(c.Mounts, e)
	}
	for _, g := range c.AgentWorktreeGlobs {
		if filepath.IsAbs(g) || strings.Contains(g, "..") {
			return nil, fmt.Errorf("agent_worktree_globs: %q must be relative and must not contain ..", g)
		}
		if _, err := filepath.Match(g, ""); err != nil {
			return nil, fmt.Errorf("agent_worktree_globs: %q: %w", g, err)
		}
	}
	for _, pr := range r.ProjectRoots {
		e := Expand(pr, home)
		if !filepath.IsAbs(e) {
			return nil, fmt.Errorf("project_roots: %q is not absolute", pr)
		}
		if e == "/" || e == home {
			return nil, fmt.Errorf("project_roots: %q is too broad (/ and $HOME are not allowed)", pr)
		}
		if st, err := os.Stat(e); err == nil && st.IsDir() {
			c.ProjectRoots = append(c.ProjectRoots, e)
		}
	}
	for _, p := range r.Protect {
		e := Expand(p, home)
		if !filepath.IsAbs(e) {
			return nil, fmt.Errorf("protect: %q is not absolute", p)
		}
		c.Protect = append(c.Protect, e)
	}
	return c, nil
}

// ThresholdProblem describes why the thresholds do not work for a filesystem
// of the given size ("" when they do). With mixed kinds (warn_free="10%",
// act_free="15G") warn can fall at or below act on small disks, which makes
// the warn level (and its "Clean now" notification) unreachable.
func (c *Config) ThresholdProblem(total int64) string {
	w, a := c.WarnFree.For(total), c.ActFree.For(total)
	if w > a {
		return ""
	}
	return fmt.Sprintf("warn_free (%s = %s) is not larger than act_free (%s = %s) on a %s filesystem: the warn level is skipped",
		c.WarnFree, FormatBytes(w), c.ActFree, FormatBytes(a), FormatBytes(total))
}
