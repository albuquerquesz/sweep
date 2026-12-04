// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package rules

import (
	"bufio"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/albuquerquesz/sweep/internal/disk"
	"github.com/albuquerquesz/sweep/internal/proc"
	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/safety"
)

const projectWalkDepth = 6

// --- .turbo ------------------------------------------------------------------

// findNamed walks root up to maxDepth looking for directories literally named
// name. It never descends into node_modules, .git, other dot directories or
// symlinks.
func findNamed(ctx context.Context, root, name string, maxDepth int) []string {
	var out []string
	base := strings.Count(root, "/")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !d.IsDir() || p == root {
			return nil
		}
		n := d.Name()
		if n == name {
			out = append(out, p)
			return fs.SkipDir
		}
		if n == "node_modules" || strings.HasPrefix(n, ".") {
			return fs.SkipDir
		}
		if strings.Count(p, "/")-base >= maxDepth {
			return fs.SkipDir
		}
		return nil
	})
	return out
}

func scanTurbo(ctx context.Context, e *Env) ([]Item, []Skip) {
	if e.Fast {
		return nil, nil
	}
	var out []Item
	var skips []Skip
	cwds := procCwds(e)
	for _, root := range e.Cfg.ProjectRoots {
		dirs := findNamed(ctx, root, ".turbo", projectWalkDepth)
		stats := disk.MeasureAll(ctx, dirs)
		for _, st := range stats {
			if st.Bytes <= e.Cfg.TurboMax {
				continue
			}
			project := filepath.Dir(st.Path)
			if proc.AnyInside(cwds, resolved(project)) {
				skips = append(skips, Skip{Path: st.Path, Reason: "a process is running inside the project"})
				continue
			}
			out = append(out, Item{
				Label:   ".turbo above " + humanSize(e.Cfg.TurboMax),
				Path:    st.Path,
				Bytes:   st.Bytes,
				Allow:   safety.Allow{Roots: []string{root}, Name: ".turbo"},
				Recheck: busyCheck(e, resolved(project)),
			})
		}
	}
	return out, skips
}

// busyCheck re-reads /proc right before deletion.
func busyCheck(e *Env, dir string) func() string {
	return func() string {
		if proc.AnyInside(procCwds(e), dir) {
			return "a process is now running inside " + dir
		}
		return ""
	}
}

// worktreeRecheck repeats the cheap staleness signals right before deletion:
// no process inside, and HEAD/index/top-level entries still old.
func worktreeRecheck(e *Env, w Worktree) func() string {
	cutoff := e.Now.Add(-time.Duration(e.Cfg.StaleDays) * 24 * time.Hour)
	return func() string {
		if proc.AnyInside(procCwds(e), w.Path) {
			return "a process is now running inside the worktree"
		}
		act := newer(time.Time{}, filepath.Join(w.GitDir, "HEAD"), filepath.Join(w.GitDir, "index"), filepath.Join(w.GitDir, "logs", "HEAD"))
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		edits, ok := treeActivity(ctx, w.Path)
		if !ok {
			return "cannot check the worktree for recent edits"
		}
		if edits.After(act) {
			act = edits
		}
		if !act.Before(cutoff) {
			return "the worktree became active"
		}
		return ""
	}
}

func procCwds(e *Env) []string {
	if e.Procs == nil {
		return nil
	}
	return e.Procs.Cwds()
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// --- agent worktrees ---------------------------------------------------------

// Worktree is a linked git worktree that matched an agent glob.
type Worktree struct {
	Path     string    `json:"path"`
	GitDir   string    `json:"gitdir"`
	Activity time.Time `json:"last_activity"`
	Stale    bool      `json:"stale"`
	Reason   string    `json:"reason,omitempty"`
}

// globBases returns the directories agent globs are matched against: $HOME,
// each project root, and directories up to two levels below a project root.
func globBases(e *Env) []string {
	bases := []string{e.Paths.Home}
	for _, r := range e.Cfg.ProjectRoots {
		bases = append(bases, r)
		for _, a := range subdirs(r) {
			bases = append(bases, a)
			bases = append(bases, subdirs(a)...)
		}
	}
	return bases
}

func subdirs(p string) []string {
	entries, err := os.ReadDir(p)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == "node_modules" {
			continue
		}
		out = append(out, filepath.Join(p, e.Name()))
	}
	return out
}

// readGitFile returns the gitdir a worktree's .git FILE points to. A .git
// directory (a main checkout) returns "" — main checkouts are never touched.
func readGitFile(wt string) string {
	p := filepath.Join(wt, ".git")
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
	gd, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return ""
	}
	gd = strings.TrimSpace(gd)
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(wt, gd)
	}
	gd = filepath.Clean(gd)
	// Linked worktrees live in <common>/worktrees/<name>.
	if filepath.Base(filepath.Dir(gd)) != "worktrees" {
		return ""
	}
	return gd
}

// FindWorktrees discovers agent worktrees and evaluates staleness.
func FindWorktrees(ctx context.Context, e *Env) []Worktree {
	seen := map[string]bool{}
	var out []Worktree
	cwds := procCwds(e)
	cutoff := e.Now.Add(-time.Duration(e.Cfg.StaleDays) * 24 * time.Hour)
	for _, base := range globBases(e) {
		for _, g := range e.Cfg.AgentWorktreeGlobs {
			matches, _ := filepath.Glob(filepath.Join(base, g))
			for _, m := range matches {
				fi, err := os.Lstat(m)
				if err != nil || !fi.IsDir() {
					continue
				}
				m = resolved(m)
				if seen[m] {
					continue
				}
				seen[m] = true
				gd := readGitFile(m)
				if gd == "" {
					continue
				}
				out = append(out, evalWorktree(ctx, e, m, gd, cutoff, cwds))
			}
		}
	}
	return out
}

// maxActivityEntries bounds the edit scan of one worktree. A larger tree is
// treated as active: sweep cannot prove it idle cheaply.
const maxActivityEntries = 200_000

// treeActivity returns the newest mtime of any entry below wt (wt itself
// excluded), skipping node_modules and .git directories and never following
// symlinks. ok is false when the scan was cut short.
func treeActivity(ctx context.Context, wt string) (newest time.Time, ok bool) {
	n := 0
	ok = true
	_ = filepath.WalkDir(wt, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == wt {
			return nil
		}
		if ctx.Err() != nil {
			ok = false
			return fs.SkipAll
		}
		if n++; n > maxActivityEntries {
			ok = false
			return fs.SkipAll
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git") {
			return fs.SkipDir
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
		return nil
	})
	return newest, ok
}

func newer(a time.Time, paths ...string) time.Time {
	for _, p := range paths {
		if fi, err := os.Lstat(p); err == nil && fi.ModTime().After(a) {
			a = fi.ModTime()
		}
	}
	return a
}

func evalWorktree(ctx context.Context, e *Env, wt, gd string, cutoff time.Time, cwds []string) Worktree {
	w := Worktree{Path: wt, GitDir: gd}
	if _, err := os.Stat(filepath.Join(gd, "locked")); err == nil {
		w.Reason = "worktree is locked"
		return w
	}
	act := newer(time.Time{},
		filepath.Join(gd, "HEAD"),
		filepath.Join(gd, "index"),
		filepath.Join(gd, "logs", "HEAD"),
	)
	// Uncommitted edits anywhere in the tree (except node_modules and .git):
	// writing src/app/page.tsx in place does not touch src/'s mtime.
	edits, ok := treeActivity(ctx, wt)
	if !ok {
		w.Activity = act
		w.Reason = "too many files to check for recent edits"
		return w
	}
	if edits.After(act) {
		act = edits
	}
	if e.Fast || !e.has("git") {
		w.Activity = act
		w.Reason = "cannot read last commit time (git unavailable)"
		return w
	}
	res, err := e.Runner.Run(ctx, run.Cmd{Name: "git", Args: []string{"-C", wt, "log", "-1", "--format=%ct"}, Timeout: 20 * time.Second})
	if err != nil {
		w.Activity = act
		w.Reason = "cannot read last commit time"
		return w
	}
	sec, err := strconv.ParseInt(strings.TrimSpace(res.Output), 10, 64)
	if err != nil {
		w.Activity = act
		w.Reason = "cannot parse last commit time"
		return w
	}
	if ct := time.Unix(sec, 0); ct.After(act) {
		act = ct
	}
	w.Activity = act
	if !act.Before(cutoff) {
		w.Reason = "active within " + strconv.Itoa(e.Cfg.StaleDays) + " days"
		return w
	}
	if proc.AnyInside(cwds, wt) {
		w.Reason = "a process has its working directory inside"
		return w
	}
	w.Stale = true
	return w
}

// nodeModulesIn finds node_modules directories inside a worktree (top level
// and workspace packages), never descending into node_modules or dot dirs.
func nodeModulesIn(ctx context.Context, wt string) []string {
	return findNamed(ctx, wt, "node_modules", 4)
}

func scanWorktrees(ctx context.Context, e *Env) ([]Item, []Skip) {
	if e.Fast {
		return nil, nil
	}
	var out []Item
	var skips []Skip
	for _, w := range FindWorktrees(ctx, e) {
		nms := nodeModulesIn(ctx, w.Path)
		if len(nms) == 0 {
			continue
		}
		if !w.Stale {
			skips = append(skips, Skip{Path: w.Path, Reason: w.Reason})
			continue
		}
		for _, st := range disk.MeasureAll(ctx, nms) {
			out = append(out, Item{
				Label:   "node_modules in stale agent worktrees (>" + strconv.Itoa(e.Cfg.StaleDays) + "d)",
				Path:    st.Path,
				Bytes:   st.Bytes,
				Allow:   safety.Allow{Roots: []string{w.Path}, Name: "node_modules"},
				Recheck: worktreeRecheck(e, w),
			})
		}
	}
	return out, skips
}

// --- docker ------------------------------------------------------------------

// ParseDockerSize parses docker's human sizes ("42.99GB", "1.2kB", "0B").
// Docker uses decimal units.
func ParseDockerSize(s string) int64 {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, ' '); i >= 0 {
		s = s[:i]
	}
	mult := map[string]float64{"B": 1, "kB": 1e3, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12}
	for _, u := range []string{"kB", "KB", "MB", "GB", "TB", "B"} {
		if num, ok := strings.CutSuffix(s, u); ok {
			f, err := strconv.ParseFloat(num, 64)
			if err != nil {
				return 0
			}
			return int64(f * mult[u])
		}
	}
	return 0
}

func scanDocker(ctx context.Context, e *Env) ([]Item, []Skip) {
	if e.Fast || !e.has("docker") {
		return nil, nil
	}
	res, err := e.Runner.Run(ctx, run.Cmd{Name: "docker", Args: []string{"system", "df", "--format", "{{.Type}}\t{{.Reclaimable}}"}, Timeout: 30 * time.Second})
	if err != nil {
		return nil, []Skip{{Path: "docker", Reason: "docker daemon not reachable: " + run.Tail(res.Output, 120)}}
	}
	var size int64
	sc := bufio.NewScanner(strings.NewReader(res.Output))
	for sc.Scan() {
		parts := strings.SplitN(sc.Text(), "\t", 2)
		if len(parts) == 2 && strings.TrimSpace(parts[0]) == "Build Cache" {
			size = ParseDockerSize(parts[1])
		}
	}
	if size == 0 {
		return nil, nil
	}
	return []Item{{
		Label:   "Docker build cache older than 7 days",
		Path:    "docker builder",
		Bytes:   size,
		Approx:  true,
		Note:    "upper bound: all reclaimable build cache; only entries unused for 168h go",
		Command: &Command{Cmd: run.Cmd{Name: "docker", Args: []string{"builder", "prune", "-f", "--filter", "until=168h"}, Dir: e.Paths.Home, Timeout: 30 * time.Minute}},
		CmdLine: "docker builder prune -f --filter until=168h",
	}}, nil
}
