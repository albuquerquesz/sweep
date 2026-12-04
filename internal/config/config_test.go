// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseSize(t *testing.T) {
	tests := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"40G", 40 * GiB, false},
		{"40g", 40 * GiB, false},
		{"40GB", 40 * GiB, false},
		{"40GiB", 40 * GiB, false},
		{"512M", 512 * MiB, false},
		{"1.5T", TiB + TiB/2, false},
		{"100K", 100 * KiB, false},
		{"1024", 1024, false},
		{" 15G ", 15 * GiB, false},
		{"", 0, true},
		{"G", 0, true},
		{"-5G", 0, true},
		{"abc", 0, true},
		{"10%", 0, true},
		{"40iB", 0, true},
		{"15iB", 0, true},
		{"iB", 0, true},
		{"2 GiB", 2 * GiB, false},
		{"512B", 512, false},
	}
	for _, tt := range tests {
		got, err := ParseSize(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseSize(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if got != tt.want {
			t.Errorf("ParseSize(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestParseThreshold(t *testing.T) {
	tests := []struct {
		in        string
		total     int64
		wantBytes int64
		wantErr   bool
	}{
		{"40G", 500 * GiB, 40 * GiB, false},
		{"10%", 500 * GiB, 50 * GiB, false},
		{"10 %", 1000, 100, false},
		{"2.5%", 1000, 25, false},
		{"100%", 1000, 1000, false},
		{"0%", 0, 0, true},
		{"101%", 0, 0, true},
		{"-1%", 0, 0, true},
		{"x%", 0, 0, true},
	}
	for _, tt := range tests {
		th, err := ParseThreshold(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseThreshold(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if err == nil && th.For(tt.total) != tt.wantBytes {
			t.Errorf("ParseThreshold(%q).For(%d) = %d, want %d", tt.in, tt.total, th.For(tt.total), tt.wantBytes)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	tests := map[int64]string{0: "0B", 1023: "1023B", 1024: "1.0K", 40 * GiB: "40.0G", 181 * GiB: "181G", -2 * MiB: "-2.0M"}
	for in, want := range tests {
		if got := FormatBytes(in); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestValidate(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "www"), 0o755); err != nil {
		t.Fatal(err)
	}
	c, err := Validate(DefaultRaw(), home)
	if err != nil {
		t.Fatalf("defaults invalid: %v", err)
	}
	if got := c.ProjectRoots; len(got) != 1 || got[0] != filepath.Join(home, "www") {
		t.Errorf("project roots = %v, want only existing ~/www", got)
	}
	if c.Cooldown != 6*time.Hour || c.TurboMax != 5*GiB || c.AutoLevelOnAct != "safe" {
		t.Errorf("unexpected defaults: %+v", c)
	}

	bad := []struct {
		name string
		mod  func(*Raw)
		msg  string
	}{
		{"warn below act", func(r *Raw) { r.WarnFree, r.ActFree = "10G", "20G" }, "must be larger"},
		{"bad level", func(r *Raw) { r.AutoLevelOnAct = "nuke" }, "auto_level_on_act"},
		{"bad cooldown", func(r *Raw) { r.Cooldown = "soon" }, "cooldown"},
		{"bad turbo", func(r *Raw) { r.TurboMax = "big" }, "turbo_max"},
		{"home as project root", func(r *Raw) { r.ProjectRoots = []string{"~"} }, "too broad"},
		{"root as project root", func(r *Raw) { r.ProjectRoots = []string{"/"} }, "too broad"},
		{"relative protect", func(r *Raw) { r.Protect = []string{"foo"} }, "protect"},
		{"absolute glob", func(r *Raw) { r.AgentWorktreeGlobs = []string{"/x/*"} }, "agent_worktree_globs"},
		{"dotdot glob", func(r *Raw) { r.AgentWorktreeGlobs = []string{"../*"} }, "agent_worktree_globs"},
		{"no mounts", func(r *Raw) { r.Mounts = nil }, "mounts"},
		{"stale 0", func(r *Raw) { r.StaleDays = 0 }, "stale_days"},
	}
	for _, tt := range bad {
		r := DefaultRaw()
		tt.mod(&r)
		_, err := Validate(r, home)
		if err == nil || !strings.Contains(err.Error(), tt.msg) {
			t.Errorf("%s: err = %v, want containing %q", tt.name, err, tt.msg)
		}
	}
}

func TestLoadFile(t *testing.T) {
	home := t.TempDir()
	p := Paths{Home: home, ConfigHome: filepath.Join(home, ".config")}
	if err := os.MkdirAll(filepath.Dir(p.File()), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "warn_free = \"10%\"\nact_free = \"5%\"\nprotect = [\"~/keep\"]\nbogus = 1\n"
	if err := os.WriteFile(p.File(), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.WarnFree.Percent != 10 || c.ActFree.Percent != 5 {
		t.Errorf("thresholds = %+v %+v", c.WarnFree, c.ActFree)
	}
	if len(c.Protect) != 1 || c.Protect[0] != filepath.Join(home, "keep") {
		t.Errorf("protect = %v", c.Protect)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "bogus") {
		t.Errorf("warnings = %v", c.Warnings)
	}
	// Missing file: defaults.
	p2 := Paths{Home: home, ConfigHome: filepath.Join(home, "nope")}
	if c, err := Load(p2); err != nil || c.Source != "" {
		t.Errorf("Load(missing) = %v, %v", c, err)
	}
}

func TestDefaultTOMLMatchesDefaults(t *testing.T) {
	home := t.TempDir()
	p := Paths{Home: home, ConfigHome: filepath.Join(home, ".config")}
	os.MkdirAll(filepath.Dir(p.File()), 0o755)
	os.WriteFile(p.File(), []byte(DefaultTOML), 0o644)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := Validate(DefaultRaw(), home)
	if c.WarnFree != d.WarnFree || c.ActFree != d.ActFree || c.Cooldown != d.Cooldown || c.StaleDays != d.StaleDays || len(c.Warnings) != 0 {
		t.Errorf("DefaultTOML drifted from DefaultRaw: %+v vs %+v", c, d)
	}
}

func TestThresholdProblemMixedKinds(t *testing.T) {
	c, err := Validate(func() Raw { r := DefaultRaw(); r.WarnFree, r.ActFree = "10%", "15G"; return r }(), "/home/u")
	if err != nil {
		t.Fatal(err)
	}
	if p := c.ThresholdProblem(100 * GiB); p == "" {
		t.Error("10% of 100G is below act_free=15G but no problem was reported")
	}
	if p := c.ThresholdProblem(1000 * GiB); p != "" {
		t.Errorf("unexpected problem on a 1T disk: %s", p)
	}
}
