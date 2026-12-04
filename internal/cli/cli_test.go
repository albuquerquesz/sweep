// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/disk"
	"github.com/albuquerquesz/sweep/internal/history"
	"github.com/albuquerquesz/sweep/internal/mole"
	"github.com/albuquerquesz/sweep/internal/notify"
	"github.com/albuquerquesz/sweep/internal/safety"
	"github.com/albuquerquesz/sweep/internal/testutil"
)

const G = config.GiB

type fakeDisk struct{ free, total int64 }

func (f *fakeDisk) Usage(p string) (disk.Usage, error) {
	return disk.Usage{Mount: p, Total: f.total, Free: f.free, Used: f.total - f.free, FSID: "x"}, nil
}

type harness struct {
	app      *App
	out, err *bytes.Buffer
	home     *testutil.Home
	notes    *notify.Recorder
	runner   *testutil.Runner
	disk     *fakeDisk
}

func newHarness(t *testing.T, freeGiB int64) *harness {
	h := testutil.NewHome(t)
	h.File(".npm/_cacache/content-v2/blob", 8192, 0)
	h.File(".cache/puppeteer/chrome/old", 8192, 0)
	h.Age(h.P(".cache/puppeteer/chrome/old"), 60*24*time.Hour)
	h.Age(h.P(".cache/puppeteer/chrome"), 60*24*time.Hour)
	var out, errb bytes.Buffer
	rec := &notify.Recorder{}
	r := &testutil.Runner{}
	d := &fakeDisk{free: freeGiB * G, total: 500 * G}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	a := &App{
		Out: &out, Err: &errb, In: strings.NewReader(""),
		Paths: h.Paths, Runner: r, Procs: testutil.Procs{}, Disk: d, Notifier: rec,
		FS: safety.OSFS{}, Now: func() time.Time { return now }, Exe: h.P(".local/bin/sweep"),
		SysRoot: t.TempDir(), SettleInterval: time.Millisecond, SettleTimeout: 10 * time.Millisecond,
		NotifyWait: time.Millisecond,
		LookMole:   func() (*mole.Install, bool) { return nil, false },
	}
	return &harness{app: a, out: &out, err: &errb, home: h, notes: rec, runner: r, disk: d}
}

func (h *harness) run(args ...string) int {
	h.out.Reset()
	h.err.Reset()
	h.app.Cfg = nil
	return h.app.Run(context.Background(), args)
}

func TestWaybarJSON(t *testing.T) {
	for _, tc := range []struct {
		free  int64
		class string
	}{{100, "ok"}, {30, "warn"}, {10, "critical"}} {
		h := newHarness(t, tc.free)
		if code := h.run("waybar"); code != 0 {
			t.Fatalf("exit %d: %s", code, h.err)
		}
		lines := strings.Split(strings.TrimSpace(h.out.String()), "\n")
		if len(lines) != 1 {
			t.Fatalf("waybar must print exactly one line, got %d", len(lines))
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
			t.Fatal(err)
		}
		var keys []string
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if strings.Join(keys, ",") != "alt,class,percentage,text,tooltip" {
			t.Errorf("keys = %v", keys)
		}
		if m["class"] != tc.class || m["alt"] != tc.class {
			t.Errorf("free %dG: class = %v, want %s", tc.free, m["class"], tc.class)
		}
		wantPct := float64(disk.Usage{Used: 500*G - tc.free*G, Free: tc.free * G}.UsedPercent())
		if m["percentage"] != wantPct {
			t.Errorf("percentage = %v, want %v", m["percentage"], wantPct)
		}
		if !strings.Contains(m["tooltip"].(string), "reclaimable") {
			t.Errorf("tooltip = %q", m["tooltip"])
		}
	}
}

func TestStatusJSON(t *testing.T) {
	h := newHarness(t, 30)
	if code := h.run("status", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	var s Status
	if err := json.Unmarshal(h.out.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Level != disk.Warn || len(s.Mounts) != 1 || s.Mounts[0].WarnBelow != 40*G || s.Mole || s.Reclaimable <= 0 {
		t.Errorf("status = %+v", s)
	}
}

func TestCheckDryRunChangesNothing(t *testing.T) {
	h := newHarness(t, 10) // critical
	ffs := &testutil.FailFS{}
	h.app.FS = ffs
	fr := &testutil.FailRunner{}
	h.app.Runner = fr
	before := testutil.Snapshot(t, h.home.Paths.Home)
	if code := h.run("check", "--dry-run"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if !strings.Contains(h.out.String(), "Would run: sweep clean --level safe") || !strings.Contains(h.out.String(), "Dry run") {
		t.Errorf("output:\n%s", h.out)
	}
	if len(h.notes.Sent) != 0 || len(ffs.Mutations) != 0 || len(fr.Calls) != 0 {
		t.Errorf("dry run had effects: notes=%d mutations=%v calls=%v", len(h.notes.Sent), ffs.Mutations, fr.CallStrings())
	}
	if after := testutil.Snapshot(t, h.home.Paths.Home); len(after) != len(before) {
		t.Errorf("files changed: %d -> %d", len(before), len(after))
	}
}

func TestCheckWarnNotifiesWithCooldown(t *testing.T) {
	h := newHarness(t, 30)
	h.notes.Answer = ""
	if code := h.run("check"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if len(h.notes.Sent) != 1 {
		t.Fatalf("notifications = %d", len(h.notes.Sent))
	}
	m := h.notes.Sent[0]
	if len(m.Actions) != 1 || m.Actions[0] != [2]string{"clean", "Clean now"} || m.Wait <= 0 {
		t.Errorf("warn notification = %+v", m)
	}
	h.run("check")
	if len(h.notes.Sent) != 1 {
		t.Errorf("second check within cooldown notified again")
	}
	if !testutil.Exists(h.home.P(".npm/_cacache/content-v2")) {
		t.Error("warn level must not clean")
	}
}

func TestCheckCriticalAutoCleans(t *testing.T) {
	h := newHarness(t, 10)
	if code := h.run("check"); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, h.err, h.out)
	}
	if testutil.Exists(h.home.P(".npm/_cacache/content-v2")) || testutil.Exists(h.home.P(".cache/puppeteer/chrome")) {
		t.Error("auto clean did not remove caches")
	}
	if len(h.notes.Sent) != 1 || !strings.Contains(h.notes.Sent[0].Summary, "cleaned") {
		t.Errorf("notifications = %+v", h.notes.Sent)
	}
	es, _ := history.New(h.home.Paths.StateHome + "/sweep").Read()
	if e, ok := history.Last(es, "check"); !ok || e.Level != "safe" || len(e.Actions) == 0 {
		t.Errorf("history = %+v", es)
	}
}

func TestCheckCriticalAutoNone(t *testing.T) {
	h := newHarness(t, 10)
	os.MkdirAll(h.home.Paths.ConfigHome+"/sweep", 0o755)
	os.WriteFile(h.home.Paths.ConfigHome+"/sweep/config.toml", []byte("auto_level_on_act = \"none\"\n"), 0o644)
	if code := h.run("check"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if !testutil.Exists(h.home.P(".npm/_cacache/content-v2")) {
		t.Error("auto_level_on_act=none still cleaned")
	}
}

func TestCleanNonTTYNeedsYes(t *testing.T) {
	h := newHarness(t, 100)
	if code := h.run("clean"); code != 2 || !strings.Contains(h.err.String(), "--yes") {
		t.Errorf("exit %d, err %q", code, h.err)
	}
	if !testutil.Exists(h.home.P(".npm/_cacache/content-v2")) {
		t.Error("removed without --yes")
	}
}

func TestCleanDryRunYes(t *testing.T) {
	h := newHarness(t, 100)
	ffs := &testutil.FailFS{}
	h.app.FS = ffs
	if code := h.run("clean", "--level", "deep", "--dry-run", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if len(ffs.Mutations) != 0 || !strings.Contains(h.out.String(), "would remove") {
		t.Errorf("mutations=%v out=%s", ffs.Mutations, h.out)
	}
}

func TestCleanTTYPromptDeclined(t *testing.T) {
	h := newHarness(t, 100)
	h.app.StdinTTY = true
	h.app.In = strings.NewReader("n\n")
	if code := h.run("clean"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(h.out.String(), "Aborted") || !testutil.Exists(h.home.P(".npm/_cacache/content-v2")) {
		t.Errorf("decline did not abort:\n%s", h.out)
	}
	h.app.In = strings.NewReader("y\n")
	if code := h.run("clean"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if testutil.Exists(h.home.P(".npm/_cacache/content-v2")) {
		t.Error("accepted clean did not remove")
	}
}

func TestRootRefused(t *testing.T) {
	h := newHarness(t, 100)
	h.app.Root = true
	if code := h.run("clean", "--yes"); code == 0 || !strings.Contains(h.err.String(), "root") {
		t.Errorf("root clean allowed: %d %s", code, h.err)
	}
}

func TestUsageAndVersion(t *testing.T) {
	h := newHarness(t, 100)
	if h.run("bogus") != 2 {
		t.Error("unknown command should exit 2")
	}
	if h.run("version") != 0 || !strings.HasPrefix(h.out.String(), "sweep ") {
		t.Error("version")
	}
	for _, sh := range []string{"bash", "zsh", "fish"} {
		if h.run("completion", sh) != 0 || !strings.Contains(h.out.String(), "sweep") {
			t.Errorf("completion %s", sh)
		}
	}
	if h.run("config", "path") != 0 || !strings.HasSuffix(strings.TrimSpace(h.out.String()), "sweep/config.toml") {
		t.Error("config path")
	}
	if h.run("config", "init") != 0 || h.run("config", "init") == 0 {
		t.Error("config init should create once and refuse to overwrite")
	}
	if h.run("guard", "install", "--dry-run") != 0 || !strings.Contains(h.out.String(), "[dry-run]") {
		t.Errorf("guard install --dry-run:\n%s%s", h.out, h.err)
	}
}

// A notification that was never shown must not start the cooldown.
func TestCheckNotifyFailureDoesNotStartCooldown(t *testing.T) {
	h := newHarness(t, 30)
	h.notes.Err = errors.New("no notification daemon")
	h.run("check")
	h.notes.Err = nil
	h.run("check")
	if len(h.notes.Sent) != 2 {
		t.Fatalf("second check after a failed notification sent %d total, want 2", len(h.notes.Sent))
	}
	h.run("check")
	if len(h.notes.Sent) != 2 {
		t.Error("cooldown not applied after a successful notification")
	}
}

// A clean whose actions fail must exit non-zero so systemd marks it failed.
func TestCleanFailedActionsExitNonZero(t *testing.T) {
	h := newHarness(t, 100)
	h.app.FS = &testutil.FailFS{}
	if code := h.run("clean", "--yes"); code != 1 {
		t.Fatalf("exit %d, want 1\n%s%s", code, h.out, h.err)
	}
	if !strings.Contains(h.err.String(), "failed") {
		t.Errorf("stderr = %q", h.err)
	}
}

// /dev/null is a character device but not a terminal.
func TestIsTTYDevNull(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	if isTTY(f) {
		t.Error("isTTY(/dev/null) = true")
	}
}

// A broken config must not blank the waybar module.
func TestWaybarConfigError(t *testing.T) {
	h := newHarness(t, 100)
	os.MkdirAll(h.home.Paths.ConfigHome+"/sweep", 0o755)
	os.WriteFile(h.home.Paths.ConfigHome+"/sweep/config.toml", []byte("warn_free = 40G\n"), 0o644)
	for _, args := range [][]string{{"waybar"}, {"status", "--waybar"}} {
		if code := h.run(args...); code != 0 {
			t.Fatalf("%v: exit %d", args, code)
		}
		var w Waybar
		if err := json.Unmarshal(h.out.Bytes(), &w); err != nil || w.Class != "error" || w.Text != "?" {
			t.Errorf("%v: out = %q (%v)", args, h.out, err)
		}
	}
}

// 'sweep config' output must load back to the same configuration.
func TestConfigOutputRoundTrips(t *testing.T) {
	h := newHarness(t, 100)
	if code := h.run("config"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	out := h.out.String()
	for _, want := range []string{`turbo_max = "5G"`, `cooldown = "6h"`, `project_roots = ["~/www"`} {
		if !strings.Contains(out, want) {
			t.Errorf("config output missing %s:\n%s", want, out)
		}
	}
	os.MkdirAll(h.home.Paths.ConfigHome+"/sweep", 0o755)
	os.WriteFile(h.home.Paths.ConfigHome+"/sweep/config.toml", []byte(out), 0o644)
	c, err := config.Load(h.home.Paths)
	if err != nil {
		t.Fatal(err)
	}
	def := h.home.Config(nil)
	if strings.Join(c.Raw.ProjectRoots, ",") != strings.Join(def.Raw.ProjectRoots, ",") || c.TurboMax != def.TurboMax || c.Cooldown != def.Cooldown || len(c.Warnings) != 0 {
		t.Errorf("round trip changed the config: %+v (warnings %v)", c.Raw, c.Warnings)
	}
}
