// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package actions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/mole"
	"github.com/albuquerquesz/sweep/internal/rules"
	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/safety"
	"github.com/albuquerquesz/sweep/internal/testutil"
)

const day = 24 * time.Hour

func populate(t *testing.T, h *testutil.Home) {
	h.File(".bun/install/cache/pkg/f", 4096, 0)
	h.File(".npm/_cacache/content-v2/f", 4096, 0)
	h.File(".local/share/pnpm/store/v10/index/aa/empty.json", 0, 0)
	h.File(".cache/puppeteer/chrome/old", 4096, 40*day)
	h.Age(h.P(".cache/puppeteer/chrome"), 40*day)
	h.File(".cache/yay/pkg/PKGBUILD", 4096, 0)
	os.Chmod(h.P(".cache/yay/pkg"), 0o500)
	t.Cleanup(func() { os.Chmod(h.P(".cache/yay/pkg"), 0o755) })
	h.File("www/repo/.turbo/blob", 8192, 0)
	h.File("www/repo/package.json", 1, 0)
}

func newEnv(h *testutil.Home, r run.Runner, fsys safety.FS) (*rules.Env, *safety.Remover) {
	cfg := h.Config(func(raw *config.Raw) { raw.TurboMax = "1K" })
	pol := safety.DefaultPolicy(h.Paths.Home, nil, cfg.ProjectRoots, cfg.Protect)
	rem := &safety.Remover{FS: fsys, Policy: pol}
	return &rules.Env{Paths: h.Paths, Cfg: cfg, Runner: r, Procs: testutil.Procs{}, Checker: rem, Now: time.Now()}, rem
}

// TestDryRunZeroMutations runs a full deep plan (with Mole and tool commands)
// in dry-run mode against a filesystem and runner that fail on any mutation.
func TestDryRunZeroMutations(t *testing.T) {
	h := testutil.NewHome(t)
	populate(t, h)
	tools := map[string]bool{"npm": true, "pnpm": true, "docker": true}
	// Discovery may run read-only commands (docker system df); execution may not.
	disc := &testutil.Runner{Tools: tools, Handle: func(c run.Cmd) (run.Result, error) {
		if c.Name == "docker" && c.Args[0] == "system" {
			return run.Result{Output: "Build Cache\t1GB\n"}, nil
		}
		return run.Result{}, fmt.Errorf("unexpected discovery command %s", c)
	}}
	fsys := &testutil.FailFS{}
	e, rem := newEnv(h, disc, fsys)
	mo := &mole.Install{Bin: "/fake/mo"}
	plan := Build(context.Background(), e, rules.Deep, mo)
	if len(plan.Items) < 5 {
		t.Fatalf("plan too small to be meaningful: %d items", len(plan.Items))
	}
	before := testutil.Snapshot(t, h.Paths.Home)
	fr := &testutil.FailRunner{Runner: testutil.Runner{Tools: tools}}
	x := &Executor{Remover: rem, Runner: fr, DryRun: true, Log: io.Discard}
	outs := x.Execute(context.Background(), plan)
	for _, o := range outs {
		if o.Status != "dry-run" {
			t.Errorf("%s: status %s (%s)", o.Rule, o.Status, o.Error)
		}
	}
	if len(fsys.Mutations) != 0 {
		t.Errorf("dry run attempted mutations: %v", fsys.Mutations)
	}
	if len(fr.Calls) != 0 {
		t.Errorf("dry run executed commands: %v", fr.CallStrings())
	}
	after := testutil.Snapshot(t, h.Paths.Home)
	if len(before) != len(after) {
		t.Errorf("filesystem changed during dry run: %d -> %d entries", len(before), len(after))
	}

	// Sanity: the same plan executed for real against FailFS does attempt
	// mutations, so the fake would have caught a dry-run leak.
	x.DryRun = false
	x.Execute(context.Background(), plan)
	if len(fsys.Mutations) == 0 {
		t.Fatal("FailFS saw no mutations in a real run; the dry-run test proves nothing")
	}
}

func TestExecuteRemovesAndRecords(t *testing.T) {
	h := testutil.NewHome(t)
	populate(t, h)
	r := &testutil.Runner{}
	e, rem := newEnv(h, r, safety.OSFS{})
	plan := Build(context.Background(), e, rules.Deep, nil)
	x := &Executor{Remover: rem, Runner: r, Log: io.Discard}
	outs := x.Execute(context.Background(), plan)
	freed, failed := Summary(outs)
	if failed != 0 {
		t.Fatalf("failures: %+v", outs)
	}
	if freed <= 0 {
		t.Errorf("freed = %d", freed)
	}
	for _, gone := range []string{".bun/install/cache/pkg", ".npm/_cacache/content-v2", ".cache/puppeteer/chrome", ".cache/yay/pkg", "www/repo/.turbo"} {
		if testutil.Exists(h.P(gone)) {
			t.Errorf("%s not removed", gone)
		}
	}
	for _, kept := range []string{".bun/install/cache", ".npm/_cacache", ".cache/yay", "www/repo/package.json"} {
		if !testutil.Exists(h.P(kept)) {
			t.Errorf("%s was removed", kept)
		}
	}
}

func TestCommandFallbackAndRetry(t *testing.T) {
	h := testutil.NewHome(t)
	h.File(".npm/_cacache/content-v2/f", 4096, 0)
	h.File(".local/share/pnpm/store/v10/index/aa/empty.json", 0, 0)
	pnpmCalls := 0
	r := &testutil.Runner{Tools: map[string]bool{"npm": true, "pnpm": true}, Handle: func(c run.Cmd) (run.Result, error) {
		switch c.Name {
		case "npm":
			return run.Result{Output: "EACCES"}, errors.New("npm failed")
		case "pnpm":
			pnpmCalls++
			if pnpmCalls == 1 {
				return run.Result{Output: "Unexpected end of JSON input"}, errors.New("exit 1")
			}
			return run.Result{}, nil
		}
		return run.Result{}, nil
	}}
	e, rem := newEnv(h, r, safety.OSFS{})
	plan := Build(context.Background(), e, rules.Safe, nil)
	outs := (&Executor{Remover: rem, Runner: r, Log: io.Discard}).Execute(context.Background(), plan)
	st := map[string]Outcome{}
	for _, o := range outs {
		st[o.Rule] = o
	}
	if o := st["npm-cache"]; o.Status != "done" || !strings.Contains(o.Error, "fallback") {
		t.Errorf("npm outcome = %+v", o)
	}
	if testutil.Exists(h.P(".npm/_cacache/content-v2")) {
		t.Error("npm fallback did not remove the cache")
	}
	if pnpmCalls != 2 || st["pnpm-store"].Status != "done" {
		t.Errorf("pnpm calls = %d, outcome %+v", pnpmCalls, st["pnpm-store"])
	}
	if testutil.Exists(h.P(".local/share/pnpm/store/v10/index/aa/empty.json")) {
		t.Error("empty pnpm index file not removed before prune")
	}
}

func TestExecutorRefusesForgedItem(t *testing.T) {
	h := testutil.NewHome(t)
	secret := h.File("Documents/thesis.pdf", 10, 0)
	h.Dir(".cache/x")
	e, rem := newEnv(h, &testutil.Runner{}, safety.OSFS{})
	_ = e
	plan := Plan{Items: []rules.Item{{Rule: "evil", Path: secret, Allow: safety.Allow{Roots: []string{h.P(".cache/x")}}}}}
	outs := (&Executor{Remover: rem, Runner: &testutil.Runner{}}).Execute(context.Background(), plan)
	if outs[0].Status != "refused" || !testutil.Exists(secret) {
		t.Fatalf("forged item not refused: %+v", outs[0])
	}
}

func TestMoleItemsFirst(t *testing.T) {
	h := testutil.NewHome(t)
	h.File(".npm/_cacache/x", 10, 0)
	e, _ := newEnv(h, &testutil.Runner{}, safety.OSFS{})
	e.Cfg.MolePurge = true
	p := Build(context.Background(), e, rules.Deep, &mole.Install{Bin: "/x/mo"})
	if len(p.Items) < 2 || p.Items[0].CmdLine != "mo clean" || p.Items[1].CmdLine != "mo purge --yes" {
		t.Fatalf("mole items not first: %+v", p.Items)
	}
	c := p.Items[1].Command.Cmd
	if c.Name != "/x/mo" || strings.Join(c.Args, " ") != "purge --yes" || c.Timeout == 0 {
		t.Errorf("purge cmd = %+v", c)
	}
	for _, it := range p.Items {
		if it.Rule == "npm-cache" {
			t.Error("npm cache planned although mo clean covers it")
		}
	}
}

func TestRecheckSkipsAtExecution(t *testing.T) {
	h := testutil.NewHome(t)
	p := h.File(".cache/x/blob", 10, 0)
	_, rem := newEnv(h, &testutil.Runner{}, safety.OSFS{})
	plan := Plan{Items: []rules.Item{{Rule: "turbo", Path: h.P(".cache/x/blob"), Allow: safety.Allow{Roots: []string{h.P(".cache/x")}},
		Recheck: func() string { return "busy now" }}}}
	outs := (&Executor{Remover: rem, Runner: &testutil.Runner{}}).Execute(context.Background(), plan)
	if outs[0].Status != "skipped" || !testutil.Exists(p) {
		t.Fatalf("recheck ignored: %+v", outs[0])
	}
}

// mo purge deletes outside sweep's safety checks (main checkouts included),
// so it never runs unless the config opts in.
func TestMolePurgeNeedsOptIn(t *testing.T) {
	h := testutil.NewHome(t)
	e, _ := newEnv(h, &testutil.Runner{}, safety.OSFS{})
	p := Build(context.Background(), e, rules.Deep, &mole.Install{Bin: "/x/mo"})
	for _, it := range p.Items {
		if it.Rule == "mole-purge" {
			t.Fatal("mo purge planned without mole_purge = true")
		}
	}
	found := false
	for _, s := range p.Skips {
		found = found || s.Rule == "mole-purge"
	}
	if !found || len(p.Items) == 0 || p.Items[0].Rule != "mole-clean" {
		t.Errorf("want mo clean planned and mo purge skipped: items=%+v skips=%+v", p.Items, p.Skips)
	}
}

// With protect set, Mole (which knows nothing about it) is not run at all,
// and sweep's own checked rules take over.
func TestMoleSkippedWhenProtectSet(t *testing.T) {
	h := testutil.NewHome(t)
	h.File(".npm/_cacache/x/f", 10, 0)
	cfg := h.Config(func(r *config.Raw) { r.Protect = []string{"~/Documents"}; r.MolePurge = true })
	pol := safety.DefaultPolicy(h.Paths.Home, nil, cfg.ProjectRoots, cfg.Protect)
	e := &rules.Env{Paths: h.Paths, Cfg: cfg, Runner: &testutil.Runner{}, Procs: testutil.Procs{}, Checker: &safety.Remover{FS: safety.OSFS{}, Policy: pol}, Now: time.Now()}
	p := Build(context.Background(), e, rules.Deep, &mole.Install{Bin: "/x/mo"})
	npm := false
	for _, it := range p.Items {
		if it.Command != nil && it.Command.Mole {
			t.Fatalf("Mole planned although protect is set: %+v", it)
		}
		npm = npm || it.Rule == "npm-cache"
	}
	if !npm {
		t.Error("sweep's own npm rule should replace Mole")
	}
}

// When removing a trash entry fails, its .trashinfo must stay so the entry
// remains visible (and is retried) instead of becoming an orphan.
func TestTrashInfoKeptWhenFileRemovalFails(t *testing.T) {
	h := testutil.NewHome(t)
	files := h.Dir(".local/share/Trash/files")
	info := h.Dir(".local/share/Trash/info")
	data := h.File(".local/share/Trash/files/big/a", 10, 0)
	ti := h.File(".local/share/Trash/info/big.trashinfo", 10, 0)
	_, rem := newEnv(h, &testutil.Runner{}, safety.OSFS{})
	// Protect the data: the first removal is refused.
	rem.Policy.Protect = append(rem.Policy.Protect, h.P(".local/share/Trash/files/big"))
	plan := Plan{Items: []rules.Item{{Rule: "trash", Path: h.P(".local/share/Trash/files/big"), AlsoRemove: []string{ti},
		Allow: safety.Allow{Roots: []string{files, info}}}}}
	outs := (&Executor{Remover: rem, Runner: &testutil.Runner{}}).Execute(context.Background(), plan)
	if outs[0].Status == "done" {
		t.Fatalf("outcome = %+v", outs[0])
	}
	if !testutil.Exists(data) || !testutil.Exists(ti) {
		t.Fatal(".trashinfo removed although the trashed file is still there")
	}
}
