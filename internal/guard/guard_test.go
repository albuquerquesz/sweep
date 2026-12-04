// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package guard

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/testutil"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestUnitsGolden(t *testing.T) {
	units := Units("/home/u/.local/bin/sweep", "/home/u")
	for _, n := range UnitNames {
		golden := filepath.Join("testdata", n+".golden")
		if *update {
			if err := os.WriteFile(golden, []byte(units[n]), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatalf("%v (run go test ./internal/guard -update)", err)
		}
		if units[n] != string(want) {
			t.Errorf("%s differs from golden:\n%s", n, units[n])
		}
	}
}

func TestExecPath(t *testing.T) {
	tests := map[string]string{
		"/home/u/.local/bin/sweep": "%h/.local/bin/sweep",
		"/usr/bin/sweep":           "/usr/bin/sweep",
		"/home/u/my bin/sweep":     `"%h/my bin/sweep"`,
		"/home/u/100%/sweep":       "%h/100%%/sweep",
		"/opt/50%off/sweep":        "/opt/50%%off/sweep",
	}
	for in, want := range tests {
		if got := ExecPath(in, "/home/u"); got != want {
			t.Errorf("ExecPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParu(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", "[options]\nCleanAfter\n"},
		{"[options]\nBottomUp\n", "[options]\nCleanAfter\nBottomUp\n"},
		{"[bin]\nSudo = doas", "[bin]\nSudo = doas\n[options]\nCleanAfter\n"},
		{"[options]\nCleanAfter\n", "[options]\nCleanAfter\n"},
	}
	for _, tt := range tests {
		if got := AddParuCleanAfter(tt.in); got != tt.want {
			t.Errorf("AddParuCleanAfter(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if !ParuCleanAfter(AddParuCleanAfter(tt.in)) {
			t.Errorf("not detected after add: %q", tt.in)
		}
	}
	if ParuCleanAfter("[bin]\nCleanAfter\n") {
		t.Error("CleanAfter outside [options] accepted")
	}
}

func fakeGuard(t *testing.T, dry bool) (*Guard, *testutil.Runner, *bytes.Buffer, *testutil.Home) {
	h := testutil.NewHome(t)
	sys := t.TempDir()
	os.MkdirAll(filepath.Join(sys, "usr/bin"), 0o755)
	os.WriteFile(filepath.Join(sys, "usr/bin/pacman"), nil, 0o755)
	os.MkdirAll(filepath.Join(sys, "etc/systemd/journald.conf.d"), 0o755)
	os.WriteFile(filepath.Join(sys, "etc/systemd/journald.conf.d/size.conf"), []byte("[Journal]\nSystemMaxUse=500M\n"), 0o644)
	r := &testutil.Runner{Tools: map[string]bool{"yay": true, "paru": true}, Handle: func(c run.Cmd) (run.Result, error) {
		if len(c.Args) >= 3 && c.Args[1] == "is-enabled" && strings.HasPrefix(c.Args[2], "disk-guard") {
			return run.Result{Output: "enabled\n"}, nil
		}
		return run.Result{Output: "disabled\n"}, nil
	}}
	var out bytes.Buffer
	g := &Guard{Paths: h.Paths, Runner: r, SysRoot: sys, Exe: h.P(".local/bin/sweep"), Out: &out, DryRun: dry}
	return g, r, &out, h
}

func TestInstallDryRunWritesNothing(t *testing.T) {
	g, r, out, h := fakeGuard(t, true)
	before := testutil.Snapshot(t, h.Paths.Home)
	if err := g.Install(context.Background(), InstallOptions{ReplaceDiskGuard: true}); err != nil {
		t.Fatal(err)
	}
	if after := testutil.Snapshot(t, h.Paths.Home); len(after) != len(before) {
		t.Errorf("dry-run wrote files: %d -> %d", len(before), len(after))
	}
	for _, c := range r.CallStrings() {
		if !strings.Contains(c, "is-enabled") {
			t.Errorf("dry-run ran a mutating command: %s", c)
		}
	}
	s := out.String()
	for _, want := range []string{"[dry-run] write", "sweep-check.timer", "[dry-run] systemctl --user enable --now", "yay -Y --cleanafter --save", "pacman paccache hook", "sudo tee /etc/pacman.d/hooks/sweep-paccache.hook", "disable --now disk-guard-check.timer", "ok        journald SystemMaxUse"} {
		if !strings.Contains(s, want) {
			t.Errorf("dry-run output missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "$ sudo") {
		t.Error("dry-run claimed to run sudo")
	}
}

func TestInstallAndUninstall(t *testing.T) {
	g, r, _, h := fakeGuard(t, false)
	if err := g.Install(context.Background(), InstallOptions{System: true, TTY: false}); err != nil {
		t.Fatal(err)
	}
	dir := UserUnitDir(h.Paths.ConfigHome)
	for _, n := range UnitNames {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil || !strings.Contains(string(b), "Managed by sweep") {
			t.Errorf("%s not written: %v", n, err)
		}
	}
	calls := strings.Join(r.CallStrings(), "\n")
	for _, want := range []string{"systemctl --user daemon-reload", "systemctl --user enable --now sweep-check.timer sweep-clean.timer", "yay -Y --cleanafter --save"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing call %q in:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "sudo") {
		t.Error("sudo was run without a TTY")
	}
	if strings.Contains(calls, "disable --now disk-guard") {
		t.Error("disk-guard disabled without --replace-disk-guard")
	}
	paru, _ := os.ReadFile(filepath.Join(h.Paths.ConfigHome, "paru/paru.conf"))
	if !ParuCleanAfter(string(paru)) {
		t.Error("paru CleanAfter not written")
	}

	rep := g.Status(context.Background())
	for _, u := range rep.Units {
		if !u.Present || !u.UpToDate {
			t.Errorf("status %+v", u)
		}
	}
	if len(rep.DiskGuard) != 2 {
		t.Errorf("legacy timers = %v", rep.DiskGuard)
	}

	if err := g.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, n := range UnitNames {
		if testutil.Exists(filepath.Join(dir, n)) {
			t.Errorf("%s still present", n)
		}
	}
}

func TestYayCleanAfter(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{"cleanAfter": true, "x": 1}`), 0o644)
	if !YayCleanAfter(p) {
		t.Error("cleanAfter true not detected")
	}
	os.WriteFile(p, []byte(`{"cleanAfter": false}`), 0o644)
	if YayCleanAfter(p) || YayCleanAfter(p+".missing") {
		t.Error("false/missing detected as true")
	}
}

// paru reads one config file; a new user paru.conf must start from
// /etc/paru.conf so the system-wide settings are not dropped.
func TestParuUserConfigSeededFromSystem(t *testing.T) {
	t.Setenv("PARU_CONF", "")
	g, _, _, h := fakeGuard(t, false)
	os.WriteFile(filepath.Join(g.SysRoot, "etc/paru.conf"), []byte("[options]\nBottomUp\nSudoLoop\n\n[bin]\nSudo = doas\n"), 0o644)
	if err := g.Install(context.Background(), InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(h.Paths.ConfigHome, "paru/paru.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"BottomUp", "SudoLoop", "Sudo = doas", "CleanAfter"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("user paru.conf lost %q:\n%s", want, b)
		}
	}

	// An existing file keeps its mode; a symlinked one is left alone.
	p := filepath.Join(h.Paths.ConfigHome, "paru/paru.conf")
	os.WriteFile(p, []byte("[options]\n"), 0o600)
	os.Chmod(p, 0o600)
	if err := g.enableParuCleanAfter(p); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
	target := filepath.Join(h.Paths.Home, "dotfiles/paru.conf")
	os.MkdirAll(filepath.Dir(target), 0o755)
	os.WriteFile(target, []byte("[options]\n"), 0o644)
	os.Remove(p)
	os.Symlink(target, p)
	if err := g.enableParuCleanAfter(p); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); strings.Contains(string(b), "CleanAfter") {
		t.Error("followed a symlinked paru.conf")
	}
	if fi, _ := os.Lstat(p); fi.Mode()&os.ModeSymlink == 0 {
		t.Error("symlink replaced by a regular file")
	}
}
