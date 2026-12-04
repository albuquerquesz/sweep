// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package testutil holds fakes shared by sweep's tests.
package testutil

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/proc"
	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/safety"
)

// Runner is a fake run.Runner. Tools lists what LookPath finds; Handle
// answers Run calls (nil = success with empty output).
type Runner struct {
	Tools  map[string]bool
	Handle func(c run.Cmd) (run.Result, error)
	mu     sync.Mutex
	Calls  []run.Cmd
}

// LookPath implements run.Runner.
func (r *Runner) LookPath(name string) (string, error) {
	if r.Tools[name] {
		return "/usr/bin/" + name, nil
	}
	return "", exec.ErrNotFound
}

// Run implements run.Runner.
func (r *Runner) Run(_ context.Context, c run.Cmd) (run.Result, error) {
	r.mu.Lock()
	r.Calls = append(r.Calls, c)
	r.mu.Unlock()
	if r.Handle != nil {
		return r.Handle(c)
	}
	return run.Result{}, nil
}

// CallStrings renders recorded calls.
func (r *Runner) CallStrings() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.Calls {
		out = append(out, c.String())
	}
	return out
}

// FailRunner fails every Run: used to prove dry runs execute nothing.
type FailRunner struct{ Runner }

// Run always fails the test.
func (f *FailRunner) Run(_ context.Context, c run.Cmd) (run.Result, error) {
	return run.Result{}, errors.New("command executed in dry run: " + c.String())
}

// Procs is a fake proc.Lister.
type Procs struct {
	CwdList []string
	Names   map[string]bool
}

// Cwds implements proc.Lister.
func (p Procs) Cwds() []string { return p.CwdList }

// Running implements proc.Lister.
func (p Procs) Running(names ...string) bool {
	for _, n := range names {
		if p.Names[n] {
			return true
		}
	}
	return false
}

var _ proc.Lister = Procs{}

// FailFS reads from disk and fails (and records) every mutation.
type FailFS struct {
	safety.OSFS
	mu        sync.Mutex
	Mutations []string
}

func (f *FailFS) note(s string) error {
	f.mu.Lock()
	f.Mutations = append(f.Mutations, s)
	f.mu.Unlock()
	return errors.New("mutation attempted: " + s)
}

// OpenDir implements safety.FS; the returned directory fails every mutation.
func (f *FailFS) OpenDir(p string) (safety.Dir, error) {
	d, err := f.OSFS.OpenDir(p)
	if err != nil {
		return nil, err
	}
	return &failDir{Dir: d, fs: f, path: p}, nil
}

type failDir struct {
	safety.Dir
	fs   *FailFS
	path string
}

func (d *failDir) OpenDir(n string) (safety.Dir, error) {
	s, err := d.Dir.OpenDir(n)
	if err != nil {
		return nil, err
	}
	return &failDir{Dir: s, fs: d.fs, path: filepath.Join(d.path, n)}, nil
}

func (d *failDir) Unlink(n string, _ bool) error {
	return d.fs.note("remove " + filepath.Join(d.path, n))
}

func (d *failDir) ChmodDir(n string, _ fs.FileMode, _ fs.FileInfo) error {
	return d.fs.note("chmod " + filepath.Join(d.path, n))
}

// Home is a fake $HOME with XDG paths.
type Home struct {
	T     *testing.T
	Paths config.Paths
}

// NewHome creates a fake home under t.TempDir() (symlinks resolved).
func NewHome(t *testing.T) *Home {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := filepath.Join(base, "home")
	return &Home{T: t, Paths: config.Paths{
		Home:       h,
		ConfigHome: filepath.Join(h, ".config"),
		StateHome:  filepath.Join(h, ".local/state"),
		CacheHome:  filepath.Join(h, ".cache"),
		DataHome:   filepath.Join(h, ".local/share"),
	}}
}

// P joins rel onto home.
func (h *Home) P(rel string) string { return filepath.Join(h.Paths.Home, rel) }

// Dir creates a directory (relative to home unless absolute).
func (h *Home) Dir(rel string) string {
	h.T.Helper()
	p := rel
	if !filepath.IsAbs(p) {
		p = h.P(rel)
	}
	if err := os.MkdirAll(p, 0o755); err != nil {
		h.T.Fatal(err)
	}
	return p
}

// File creates a file of size bytes, optionally aged.
func (h *Home) File(rel string, size int, age time.Duration) string {
	h.T.Helper()
	p := rel
	if !filepath.IsAbs(p) {
		p = h.P(rel)
	}
	h.Dir(filepath.Dir(p))
	if err := os.WriteFile(p, []byte(strings.Repeat("x", size)), 0o644); err != nil {
		h.T.Fatal(err)
	}
	if age > 0 {
		h.Age(p, age)
	}
	return p
}

// Age sets mtime/atime to now-age.
func (h *Home) Age(p string, age time.Duration) {
	t := time.Now().Add(-age)
	if err := os.Chtimes(p, t, t); err != nil {
		h.T.Fatal(err)
	}
}

// Exists reports whether p exists (Lstat).
func Exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// Config returns the validated default config for home with overrides.
func (h *Home) Config(mod func(*config.Raw)) *config.Config {
	h.T.Helper()
	r := config.DefaultRaw()
	if mod != nil {
		mod(&r)
	}
	c, err := config.Validate(r, h.Paths.Home)
	if err != nil {
		h.T.Fatal(err)
	}
	return c
}

// Snapshot lists every path under root with its size, for before/after checks.
func Snapshot(t *testing.T, root string) map[string]int64 {
	t.Helper()
	m := map[string]int64{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			m[p] = fi.Size()
		}
		return nil
	})
	return m
}
