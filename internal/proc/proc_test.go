// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package proc

import (
	"os"
	"testing"
)

func TestAnyInside(t *testing.T) {
	cwds := []string{"/home/u/www/repo/.claude/worktrees/a/src", "/home/u"}
	tests := map[string]bool{
		"/home/u/www/repo/.claude/worktrees/a":  true,
		"/home/u/www/repo/.claude/worktrees/ab": false,
		"/home/u/www/repo/.claude/worktrees/b":  false,
		"/home/u":                               true,
		"/home/u/":                              true,
	}
	for dir, want := range tests {
		if got := AnyInside(cwds, dir); got != want {
			t.Errorf("AnyInside(%q) = %v, want %v", dir, got, want)
		}
	}
}

func TestSystemSeesSelf(t *testing.T) {
	wd, _ := os.Getwd()
	if !AnyInside(System{}.Cwds(), wd) {
		t.Skip("/proc not readable here")
	}
}
