// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package proc inspects running processes through /proc without cgo.
package proc

import (
	"os"
	"path/filepath"
	"strings"
)

// Lister reports facts about running processes. Fakes are used in tests.
type Lister interface {
	// Cwds returns the working directory of every readable process.
	Cwds() []string
	// Running reports whether a process whose comm is one of names runs.
	Running(names ...string) bool
}

// System reads the real /proc.
type System struct{ Root string }

func (s System) root() string {
	if s.Root == "" {
		return "/proc"
	}
	return s.Root
}

func (s System) pids() []string {
	entries, err := os.ReadDir(s.root())
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if n == "" || n[0] < '0' || n[0] > '9' {
			continue
		}
		out = append(out, n)
	}
	return out
}

// Cwds lists process working directories, skipping unreadable ones.
func (s System) Cwds() []string {
	var out []string
	for _, pid := range s.pids() {
		cwd, err := os.Readlink(filepath.Join(s.root(), pid, "cwd"))
		if err != nil {
			continue
		}
		out = append(out, strings.TrimSuffix(cwd, " (deleted)"))
	}
	return out
}

// Running checks /proc/*/comm for any of names.
func (s System) Running(names ...string) bool {
	want := map[string]bool{}
	for _, n := range names {
		if len(n) > 15 {
			n = n[:15] // comm is truncated by the kernel
		}
		want[n] = true
	}
	for _, pid := range s.pids() {
		b, err := os.ReadFile(filepath.Join(s.root(), pid, "comm"))
		if err != nil {
			continue
		}
		if want[strings.TrimSpace(string(b))] {
			return true
		}
	}
	return false
}

// AnyInside reports whether any cwd equals dir or lies below it.
func AnyInside(cwds []string, dir string) bool {
	dir = filepath.Clean(dir)
	for _, c := range cwds {
		c = filepath.Clean(c)
		if c == dir || strings.HasPrefix(c, dir+"/") {
			return true
		}
	}
	return false
}
