// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package rules

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/safety"
	"github.com/albuquerquesz/sweep/internal/testutil"
)

const day = 24 * time.Hour

func env(h *testutil.Home, cfg *config.Config, r *testutil.Runner, p testutil.Procs) *Env {
	pol := safety.DefaultPolicy(h.Paths.Home, nil, cfg.ProjectRoots, cfg.Protect)
	return &Env{
		Paths: h.Paths, Cfg: cfg, Runner: r, Procs: p, Now: time.Now(),
		Checker: &safety.Remover{FS: safety.OSFS{}, Policy: pol},
	}
}

func paths(items []Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Path)
	}
	sort.Strings(out)
	return out
}

func byRule(items []Item, rule string) []Item {
	var out []Item
	for _, it := range items {
		if it.Rule == rule {
			out = append(out, it)
		}
	}
	return out
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestSafeCachesWithoutTools(t *testing.T) {
	h := testutil.NewHome(t)
	h.File(".bun/install/cache/pkg@1/index.js", 4096, 0)
	h.File(".npm/_cacache/content-v2/x", 4096, 0)
	h.File(".yarn/berry/cache/a.zip", 4096, 0)
	// Playwright: two old chromium revisions + one old firefox; newest per family is kept.
	h.File(".cache/ms-playwright/chromium-1000/chrome", 4096, 60*day)
	h.Age(h.P(".cache/ms-playwright/chromium-1000"), 60*day)
	h.File(".cache/ms-playwright/chromium-1100/chrome", 4096, 50*day)
	h.Age(h.P(".cache/ms-playwright/chromium-1100"), 50*day)
	h.File(".cache/ms-playwright/firefox-900/ff", 4096, 50*day)
	h.Age(h.P(".cache/ms-playwright/firefox-900"), 50*day)
	h.File(".cache/puppeteer/chrome/old", 4096, 40*day)
	h.Age(h.P(".cache/puppeteer/chrome"), 40*day)
	h.File(".cache/puppeteer/fresh/new", 4096, 0)
	h.File(".var/app/org.app.Old/cache/blob", 4096, 45*day)
	h.Age(h.P(".var/app/org.app.Old/cache/blob"), 45*day)
	h.File(".var/app/org.app.New/cache/blob", 4096, 0)
	h.File(".cache/yay/somepkg/PKGBUILD", 4096, 0)
	// Trash: one old entry, one recent.
	h.File(".local/share/Trash/files/old.txt", 4096, 0)
	h.File(".local/share/Trash/files/new.txt", 4096, 0)
	oldDate := time.Now().Add(-45 * day).Format("2006-01-02T15:04:05")
	newDate := time.Now().Add(-2 * day).Format("2006-01-02T15:04:05")
	os.WriteFile(h.File(".local/share/Trash/info/old.txt.trashinfo", 0, 0), []byte("[Trash Info]\nPath=/x/old.txt\nDeletionDate="+oldDate+"\n"), 0o644)
	os.WriteFile(h.File(".local/share/Trash/info/new.txt.trashinfo", 0, 0), []byte("[Trash Info]\nPath=/x/new.txt\nDeletionDate="+newDate+"\n"), 0o644)

	cfg := h.Config(nil)
	e := env(h, cfg, &testutil.Runner{}, testutil.Procs{})
	res := Discover(context.Background(), e, Safe)
	got := paths(res.Items)
	want := []string{
		h.P(".bun/install/cache/pkg@1"),
		h.P(".cache/ms-playwright/chromium-1000"),
		h.P(".cache/puppeteer/chrome"),
		h.P(".cache/yay/somepkg"),
		h.P(".local/share/Trash/files/old.txt"),
		h.P(".npm/_cacache/content-v2"),
		h.P(".var/app/org.app.Old/cache/blob"),
		h.P(".yarn/berry/cache/a.zip"),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("items:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, it := range res.Items {
		if it.Level != Safe {
			t.Errorf("%s has level %s", it.Path, it.Level)
		}
		if _, err := e.Checker.Check(it.Path, it.Allow); err != nil {
			t.Errorf("item %s would be refused: %v", it.Path, err)
		}
		if it.Rule == "trash" && (len(it.AlsoRemove) != 1 || !strings.HasSuffix(it.AlsoRemove[0], "old.txt.trashinfo")) {
			t.Errorf("trash item missing trashinfo: %+v", it)
		}
	}

	// With Mole running 'mo clean', Mole-covered rules step aside.
	e.MoleClean = true
	res = Discover(context.Background(), e, Safe)
	for _, p := range paths(res.Items) {
		for _, covered := range []string{".bun/", ".npm/", ".var/app/", ".cache/yay/"} {
			if strings.Contains(p, covered) {
				t.Errorf("Mole-covered path %s still planned", p)
			}
		}
	}
}

func TestToolCommandsPreferred(t *testing.T) {
	h := testutil.NewHome(t)
	h.File(".bun/install/cache/pkg/f", 100, 0)
	h.File(".npm/_cacache/x/f", 100, 0)
	h.File(".local/share/pnpm/store/v10/index/ab/empty.json", 0, 0)
	h.File(".local/share/pnpm/store/v10/index/ab/ok.json", 10, 0)
	h.Dir(".cache/uv/x")
	r := &testutil.Runner{Tools: map[string]bool{"bun": true, "npm": true, "pnpm": true, "uv": true}}
	e := env(h, h.Config(nil), r, testutil.Procs{})
	res := Discover(context.Background(), e, Safe)
	cmds := map[string]Item{}
	for _, it := range res.Items {
		if it.IsCommand() {
			cmds[it.CmdLine] = it
		}
	}
	for _, c := range []string{"bun pm cache rm -g", "npm cache clean --force", "pnpm store prune", "uv cache prune"} {
		if _, ok := cmds[c]; !ok {
			t.Errorf("missing command item %q (have %v)", c, cmds)
		}
	}
	if fb := cmds["npm cache clean --force"].Fallback; len(fb) != 1 {
		t.Errorf("npm fallback = %+v", fb)
	}
	pn := cmds["pnpm store prune"]
	if len(pn.Pre) != 1 || !strings.HasSuffix(pn.Pre[0].Path, "empty.json") || pn.Command.RetryIf == "" {
		t.Errorf("pnpm empty-index fix missing: %+v", pn.Pre)
	}
}

func TestAURSkippedWhileBuilding(t *testing.T) {
	h := testutil.NewHome(t)
	h.File(".cache/yay/pkg/f", 10, 0)
	e := env(h, h.Config(nil), &testutil.Runner{}, testutil.Procs{Names: map[string]bool{"makepkg": true}})
	items, skips := scanAUR(context.Background(), e)
	if len(items) != 0 || len(skips) != 1 {
		t.Errorf("items=%v skips=%v", items, skips)
	}
}

func TestFlatpakRunningAppSkipped(t *testing.T) {
	h := testutil.NewHome(t)
	h.File(".var/app/org.Run/cache/x", 10, 90*day)
	h.Age(h.P(".var/app/org.Run/cache/x"), 90*day)
	r := &testutil.Runner{Tools: map[string]bool{"flatpak": true}, Handle: func(c run.Cmd) (run.Result, error) {
		return run.Result{Output: "org.Run\n"}, nil
	}}
	e := env(h, h.Config(nil), r, testutil.Procs{})
	items, skips := scanFlatpak(context.Background(), e)
	if len(items) != 0 || len(skips) != 1 || skips[0].Reason != "app is running" {
		t.Errorf("items=%v skips=%v", items, skips)
	}
}

// worktreeFixture builds ~/www/repo (main checkout) with agent worktrees.
func worktreeFixture(t *testing.T, h *testutil.Home) (repo string) {
	repo = h.Dir("www/repo")
	h.Dir("www/repo/.git/worktrees")
	h.File("www/repo/package.json", 10, 0)
	h.File("www/repo/node_modules/dep/index.js", 4096, 0) // main checkout: never touched
	h.File("www/repo/.turbo/cache/blob", 65536, 0)
	h.File("www/repo/node_modules/x/.turbo/blob", 8192, 0) // inside node_modules: never found
	h.File("www/repo/apps/web/.turbo/blob", 65536, 0)
	h.File("www/repo/apps/tiny/.turbo/blob", 1, 0)
	for _, wt := range []string{"stale", "fresh", "busy", "locked"} {
		gd := h.Dir("www/repo/.git/worktrees/" + wt)
		for _, f := range []string{"HEAD", "index"} {
			h.File(filepath.Join(gd, f), 10, 30*day)
		}
		w := h.Dir("www/repo/.claude/worktrees/" + wt)
		os.WriteFile(filepath.Join(w, ".git"), []byte("gitdir: "+gd+"\n"), 0o644)
		h.Age(filepath.Join(w, ".git"), 30*day)
		h.File(filepath.Join(w, "src/main.ts"), 10, 30*day)
		h.Age(filepath.Join(w, "src"), 30*day)
		h.File(filepath.Join(w, "node_modules/dep/index.js"), 4096, 0)
		h.File(filepath.Join(w, "packages/a/node_modules/dep/index.js"), 4096, 0)
		h.Age(filepath.Join(w, "packages/a"), 30*day)
		h.Age(filepath.Join(w, "packages"), 30*day)
	}
	h.File("www/repo/.git/worktrees/locked/locked", 0, 30*day)
	// "fresh" was touched recently.
	h.File("www/repo/.git/worktrees/fresh/index", 10, 0)
	// A main checkout that matches an agent glob must be ignored entirely.
	h.File("orca/workspaces/proj/main/.git/HEAD", 10, 30*day)
	h.File("orca/workspaces/proj/main/node_modules/x", 4096, 0)
	return repo
}

func TestStaleWorktreeNodeModules(t *testing.T) {
	h := testutil.NewHome(t)
	repo := worktreeFixture(t, h)
	cfg := h.Config(func(r *config.Raw) { r.TurboMax = "32K" }) // well above one 4K block (ext4), below the 64K fixtures
	old := fmt.Sprint(time.Now().Add(-30 * day).Unix())
	r := &testutil.Runner{Tools: map[string]bool{"git": true}, Handle: func(c run.Cmd) (run.Result, error) {
		if c.Name == "git" {
			return run.Result{Output: old + "\n"}, nil
		}
		return run.Result{}, fmt.Errorf("unexpected %s", c)
	}}
	busy := filepath.Join(repo, ".claude/worktrees/busy/src")
	e := env(h, cfg, r, testutil.Procs{CwdList: []string{"/", busy}})
	res := Discover(context.Background(), e, Deep)

	wtItems := paths(byRule(res.Items, "agent-worktree-node-modules"))
	want := []string{
		filepath.Join(repo, ".claude/worktrees/stale/node_modules"),
		filepath.Join(repo, ".claude/worktrees/stale/packages/a/node_modules"),
	}
	if strings.Join(wtItems, "\n") != strings.Join(want, "\n") {
		t.Errorf("worktree items:\n%s\nwant:\n%s", strings.Join(wtItems, "\n"), strings.Join(want, "\n"))
	}
	for _, it := range byRule(res.Items, "agent-worktree-node-modules") {
		if it.Allow.Name != "node_modules" {
			t.Errorf("worktree item without name guard: %+v", it)
		}
	}
	reasons := map[string]string{}
	for _, s := range res.Skips {
		reasons[filepath.Base(s.Path)] = s.Reason
	}
	if !strings.Contains(reasons[".turbo"], "process") {
		t.Errorf("repo/.turbo should be skipped as busy: %v", reasons)
	}
	if !strings.Contains(reasons["fresh"], "active") || !strings.Contains(reasons["busy"], "working directory") || !strings.Contains(reasons["locked"], "locked") {
		t.Errorf("skip reasons = %v", reasons)
	}

	turbo := paths(byRule(res.Items, "turbo"))
	// repo/.turbo is skipped: a process (the busy worktree) runs inside repo.
	wantT := []string{filepath.Join(repo, "apps/web/.turbo")}
	if strings.Join(turbo, "\n") != strings.Join(wantT, "\n") {
		t.Errorf("turbo items = %v, want %v", turbo, wantT)
	}
	all := paths(res.Items)
	for _, never := range []string{filepath.Join(repo, "node_modules"), h.P("orca/workspaces/proj/main/node_modules"), filepath.Join(repo, ".claude/worktrees/stale/src")} {
		if contains(all, never) {
			t.Errorf("planned forbidden path %s", never)
		}
	}
}

func TestWorktreeWithoutGitIsNotStale(t *testing.T) {
	h := testutil.NewHome(t)
	worktreeFixture(t, h)
	e := env(h, h.Config(nil), &testutil.Runner{}, testutil.Procs{})
	items, _ := scanWorktrees(context.Background(), e)
	if len(items) != 0 {
		t.Errorf("without git, nothing may be considered stale: %v", paths(items))
	}
}

func TestDocker(t *testing.T) {
	h := testutil.NewHome(t)
	r := &testutil.Runner{Tools: map[string]bool{"docker": true}, Handle: func(c run.Cmd) (run.Result, error) {
		return run.Result{Output: "Images\t29GB (50%)\nBuild Cache\t42.99GB\nLocal Volumes\t3.3GB (40%)\n"}, nil
	}}
	e := env(h, h.Config(nil), r, testutil.Procs{})
	items, _ := scanDocker(context.Background(), e)
	if len(items) != 1 || items[0].Bytes != 42_990_000_000 || items[0].CmdLine != "docker builder prune -f --filter until=168h" {
		t.Errorf("docker items = %+v", items)
	}
	for in, want := range map[string]int64{"0B": 0, "1.5kB": 1500, "2MB (10%)": 2_000_000, "1TB": 1e12, "junk": 0} {
		if got := ParseDockerSize(in); got != want {
			t.Errorf("ParseDockerSize(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestFastSkipsCommandsAndWalks(t *testing.T) {
	h := testutil.NewHome(t)
	worktreeFixture(t, h)
	fr := &testutil.FailRunner{Runner: testutil.Runner{Tools: map[string]bool{"git": true, "docker": true, "flatpak": true, "pnpm": true}}}
	e := env(h, h.Config(func(r *config.Raw) { r.TurboMax = "1K" }), nil, testutil.Procs{})
	e.Runner = fr
	e.Fast = true
	res := Discover(context.Background(), e, Deep)
	if len(fr.Calls) != 0 {
		t.Errorf("fast mode ran commands: %v", fr.CallStrings())
	}
	if n := len(byRule(res.Items, "turbo")) + len(byRule(res.Items, "agent-worktree-node-modules")); n != 0 {
		t.Errorf("fast mode walked projects: %d items", n)
	}
}

func TestWorktreeRecheckDetectsNewProcess(t *testing.T) {
	h := testutil.NewHome(t)
	repo := worktreeFixture(t, h)
	old := fmt.Sprint(time.Now().Add(-30 * day).Unix())
	r := &testutil.Runner{Tools: map[string]bool{"git": true}, Handle: func(c run.Cmd) (run.Result, error) {
		return run.Result{Output: old}, nil
	}}
	procs := &mutableProcs{}
	e := env(h, h.Config(nil), r, testutil.Procs{})
	e.Procs = procs
	items, _ := scanWorktrees(context.Background(), e)
	var it *Item
	for i := range items {
		if strings.Contains(items[i].Path, "/worktrees/stale/") {
			it = &items[i]
		}
	}
	if it == nil {
		t.Fatal("no item for the stale worktree")
	}
	if why := it.Recheck(); why != "" {
		t.Fatalf("recheck before process: %q", why)
	}
	procs.cwds = []string{filepath.Join(repo, ".claude/worktrees/stale")}
	if why := it.Recheck(); why == "" {
		t.Error("recheck missed a process that started after planning")
	}
}

type mutableProcs struct{ cwds []string }

func (m *mutableProcs) Cwds() []string         { return m.cwds }
func (m *mutableProcs) Running(...string) bool { return false }

// An in-place edit deep in the tree (src/app/page.tsx) does not change any
// top-level mtime; the worktree must still count as active.
func TestWorktreeDeepEditIsActive(t *testing.T) {
	h := testutil.NewHome(t)
	repo := worktreeFixture(t, h)
	w := filepath.Join(repo, ".claude/worktrees/stale")
	h.File(filepath.Join(w, "src/app/page.tsx"), 10, 0)
	h.Age(filepath.Join(w, "src/app"), 30*day)
	h.Age(filepath.Join(w, "src"), 30*day)
	old := fmt.Sprint(time.Now().Add(-30 * day).Unix())
	r := &testutil.Runner{Tools: map[string]bool{"git": true}, Handle: func(c run.Cmd) (run.Result, error) {
		return run.Result{Output: old}, nil
	}}
	e := env(h, h.Config(nil), r, testutil.Procs{})
	items, _ := scanWorktrees(context.Background(), e)
	for _, it := range items {
		if strings.Contains(it.Path, "/worktrees/stale/") {
			t.Fatalf("recently edited worktree judged stale: %s", it.Path)
		}
	}
}

// The recheck right before deletion sees an edit made after planning.
func TestWorktreeRecheckSeesDeepEdit(t *testing.T) {
	h := testutil.NewHome(t)
	repo := worktreeFixture(t, h)
	old := fmt.Sprint(time.Now().Add(-30 * day).Unix())
	r := &testutil.Runner{Tools: map[string]bool{"git": true}, Handle: func(c run.Cmd) (run.Result, error) {
		return run.Result{Output: old}, nil
	}}
	e := env(h, h.Config(nil), r, testutil.Procs{})
	items, _ := scanWorktrees(context.Background(), e)
	var it *Item
	for i := range items {
		if strings.Contains(items[i].Path, "/worktrees/stale/") {
			it = &items[i]
		}
	}
	if it == nil {
		t.Fatal("no item for the stale worktree")
	}
	src := filepath.Join(repo, ".claude/worktrees/stale/src")
	os.WriteFile(filepath.Join(src, "main.ts"), []byte("edited"), 0o644)
	h.Age(src, 30*day)
	if why := it.Recheck(); why == "" {
		t.Error("recheck missed an edit made after planning")
	}
}

// A cache rule root that is a symlink (~/.cache/yay -> ~/Documents) must not
// put the link target's files in the plan.
func TestSymlinkedCacheRootNotPlanned(t *testing.T) {
	h := testutil.NewHome(t)
	h.File("Documents/thesis.tex", 10, 0)
	h.Dir(".cache")
	if err := os.Symlink(h.P("Documents"), h.P(".cache/yay")); err != nil {
		t.Fatal(err)
	}
	e := env(h, h.Config(nil), &testutil.Runner{}, testutil.Procs{})
	res := Discover(context.Background(), e, Safe)
	for _, it := range res.Items {
		if strings.Contains(it.Path, "thesis") {
			t.Fatalf("planned a file behind a symlinked cache root: %+v", it)
		}
	}
}
