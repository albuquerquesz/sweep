// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package mole detects Mole (https://github.com/tw93/Mole, Linux branch) and
// builds the commands sweep delegates to it.
//
// Mole decides interactivity from [[ -t 0 ]], so every invocation runs with
// stdin=/dev/null and in a new session (see package run). With no TTY,
// 'mo clean' skips its sudo steps ("skipped without sudo") instead of
// prompting, and 'mo purge' requires --yes. A timeout bounds every call.
package mole

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/albuquerquesz/sweep/internal/run"
)

// InstallOneLiner is the install command from Mole's README. sweep prints
// it; it never runs it.
const InstallOneLiner = "curl -fsSL https://raw.githubusercontent.com/tw93/Mole/linux/install.sh | bash"

// Install describes a detected Mole installation.
type Install struct {
	Bin     string // the mo entry point to execute
	Root    string // install root holding VERSION
	Version string
}

// Detect finds Mole. It requires the resolved directory of `mo` to look like
// a Mole tree (a `mole` script plus VERSION or lib/core/common.sh), so an
// unrelated `mo` binary (e.g. the mustache tool) is never mistaken for it.
func Detect(lookPath func(string) (string, error), home string) (*Install, bool) {
	var candidates []string
	if p, err := lookPath("mo"); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, filepath.Join(home, ".local/bin/mo"))
	for _, c := range candidates {
		real, err := filepath.EvalSymlinks(c)
		if err != nil {
			continue
		}
		dir := filepath.Dir(real)
		if !looksLikeMole(dir) {
			continue
		}
		in := &Install{Bin: c, Root: dir}
		if b, err := os.ReadFile(filepath.Join(dir, "VERSION")); err == nil {
			in.Version = strings.TrimSpace(string(b))
		}
		return in, true
	}
	return nil, false
}

func looksLikeMole(dir string) bool {
	if fi, err := os.Stat(filepath.Join(dir, "mole")); err != nil || fi.IsDir() {
		return false
	}
	for _, f := range []string{"VERSION", "lib/core/common.sh"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			return true
		}
	}
	return false
}

// Env is passed to every Mole run: no colors, plain output.
var Env = []string{"NO_COLOR=1", "TERM=dumb"}

// CleanCmd is `mo clean` (Mole has no --yes for clean; it runs straight away
// when not on a TTY and skips sudo steps).
func (in *Install) CleanCmd(home string) run.Cmd {
	return run.Cmd{Name: in.Bin, Args: []string{"clean"}, Dir: home, Env: Env, Timeout: 30 * time.Minute}
}

// PurgeCmd is `mo purge --yes`, which only selects rows Mole rates "old".
func (in *Install) PurgeCmd(home string) run.Cmd {
	return run.Cmd{Name: in.Bin, Args: []string{"purge", "--yes"}, Dir: home, Env: Env, Timeout: 45 * time.Minute}
}
