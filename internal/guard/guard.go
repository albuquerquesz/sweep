// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package guard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/run"
)

// Legacy disk-guard units sweep can replace.
var LegacyTimers = []string{"disk-guard-check.timer", "disk-guard-clean.timer"}

// Guard performs prevention setup.
type Guard struct {
	Paths   config.Paths
	Runner  run.Runner
	SysRoot string // "/" in production; a temp dir in tests
	Exe     string // absolute path of the sweep binary for ExecStart
	Out     io.Writer
	DryRun  bool
}

func (g *Guard) sys(p string) string {
	root := g.SysRoot
	if root == "" {
		root = "/"
	}
	return filepath.Join(root, p)
}

func (g *Guard) printf(format string, a ...any) { fmt.Fprintf(g.Out, format+"\n", a...) }

func (g *Guard) systemctlUser(ctx context.Context, args ...string) (run.Result, error) {
	return g.Runner.Run(ctx, run.Cmd{Name: "systemctl", Args: append([]string{"--user"}, args...), Timeout: 30 * time.Second})
}

// UnitState is one unit's installation state.
type UnitState struct {
	Name     string `json:"name"`
	Present  bool   `json:"present"`
	UpToDate bool   `json:"up_to_date"`
	Enabled  string `json:"enabled,omitempty"`
	Active   string `json:"active,omitempty"`
}

// SystemItem is one system-level prevention setting.
type SystemItem struct {
	Name       string   `json:"name"`
	OK         bool     `json:"ok"`
	Detail     string   `json:"detail"`
	Commands   []string `json:"commands,omitempty"` // run after the file is installed
	Pre        []string `json:"pre,omitempty"`      // run before the file is installed
	Content    string   `json:"-"`
	TargetPath string   `json:"-"`
}

// Report is the full guard status.
type Report struct {
	Units      []UnitState  `json:"units"`
	AUR        []SystemItem `json:"aur"`
	System     []SystemItem `json:"system"`
	DiskGuard  []string     `json:"legacy_disk_guard,omitempty"`
	DiskScript bool         `json:"legacy_disk_guard_script"`
}

// Status inspects everything without changing anything.
func (g *Guard) Status(ctx context.Context) Report {
	var r Report
	dir := UserUnitDir(g.Paths.ConfigHome)
	want := Units(g.Exe, g.Paths.Home)
	for _, n := range UnitNames {
		us := UnitState{Name: n}
		if b, err := os.ReadFile(filepath.Join(dir, n)); err == nil {
			us.Present = true
			us.UpToDate = string(b) == want[n]
		}
		if strings.HasSuffix(n, ".timer") && us.Present {
			if res, err := g.systemctlUser(ctx, "is-enabled", n); err == nil || res.Output != "" {
				us.Enabled = strings.TrimSpace(res.Output)
			}
			if res, err := g.systemctlUser(ctx, "is-active", n); err == nil || res.Output != "" {
				us.Active = strings.TrimSpace(res.Output)
			}
		}
		r.Units = append(r.Units, us)
	}
	r.AUR = g.aurStatus()
	r.System = g.systemStatus(ctx)
	r.DiskGuard, r.DiskScript = g.legacy(ctx)
	return r
}

// --- AUR helpers -------------------------------------------------------------

func (g *Guard) has(tool string) bool {
	_, err := g.Runner.LookPath(tool)
	return err == nil
}

func (g *Guard) yayConfig() string { return filepath.Join(g.Paths.ConfigHome, "yay", "config.json") }
func (g *Guard) paruConfig() string {
	if p := os.Getenv("PARU_CONF"); filepath.IsAbs(p) {
		return p // paru reads only this file when it is set
	}
	return filepath.Join(g.Paths.ConfigHome, "paru", "paru.conf")
}

// enableParuCleanAfter adds CleanAfter to the user's paru.conf. paru reads a
// single config file (the user one when it exists, else /etc/paru.conf), so
// a new user file is seeded from /etc/paru.conf instead of starting empty,
// which would silently drop every system-wide setting. The file is replaced
// atomically, keeps its mode, and a symlinked file (dotfile managers) is not
// touched.
func (g *Guard) enableParuCleanAfter(p string) error {
	content := ""
	mode := fs.FileMode(0o644)
	fi, err := os.Lstat(p)
	switch {
	case err == nil && fi.Mode()&fs.ModeSymlink != 0:
		g.printf("  %s is a symlink; add 'CleanAfter' under [options] in its target yourself", p)
		return nil
	case err == nil:
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		content, mode = string(b), fi.Mode().Perm()
	case errors.Is(err, fs.ErrNotExist):
		if b, rerr := os.ReadFile(g.sys("etc/paru.conf")); rerr == nil {
			content = string(b)
			g.printf("  %s did not exist: copied /etc/paru.conf first (paru reads only one config file)", p)
		}
	default:
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".paru.conf-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.WriteString(AddParuCleanAfter(content))
	if werr == nil {
		werr = f.Chmod(mode)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, p)
	}
	if werr != nil {
		os.Remove(tmp)
	}
	return werr
}

// YayCleanAfter reports whether yay's config.json has cleanAfter=true.
func YayCleanAfter(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return false
	}
	v, _ := m["cleanAfter"].(bool)
	return v
}

// ParuCleanAfter reports whether paru.conf enables CleanAfter in [options].
func ParuCleanAfter(content string) bool {
	section := ""
	for _, l := range strings.Split(content, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			section = t
			continue
		}
		if section == "[options]" && t == "CleanAfter" {
			return true
		}
	}
	return false
}

// AddParuCleanAfter returns content with CleanAfter added under [options].
func AddParuCleanAfter(content string) string {
	if ParuCleanAfter(content) {
		return content
	}
	lines := strings.Split(content, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == "[options]" {
			out := append([]string{}, lines[:i+1]...)
			out = append(out, "CleanAfter")
			return strings.Join(append(out, lines[i+1:]...), "\n")
		}
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + "[options]\nCleanAfter\n"
}

func (g *Guard) aurStatus() []SystemItem {
	var out []SystemItem
	if g.has("yay") {
		ok := YayCleanAfter(g.yayConfig())
		it := SystemItem{Name: "yay cleanAfter", OK: ok, Detail: g.yayConfig()}
		if !ok {
			it.Commands = []string{"yay -Y --cleanafter --save"}
		}
		out = append(out, it)
	}
	if g.has("paru") {
		b, _ := os.ReadFile(g.paruConfig())
		ok := ParuCleanAfter(string(b))
		it := SystemItem{Name: "paru CleanAfter", OK: ok, Detail: g.paruConfig()}
		if !ok {
			it.Commands = []string{"add 'CleanAfter' under [options] in " + g.paruConfig()}
		}
		out = append(out, it)
	}
	return out
}

// --- system level ------------------------------------------------------------

func grepDir(dir, glob, needle string) (string, bool) {
	matches, _ := filepath.Glob(filepath.Join(dir, glob))
	for _, m := range matches {
		if b, err := os.ReadFile(m); err == nil && strings.Contains(string(b), needle) {
			return m, true
		}
	}
	return "", false
}

func (g *Guard) isPacman() bool {
	_, err := os.Stat(g.sys("usr/bin/pacman"))
	return err == nil
}

func (g *Guard) systemStatus(ctx context.Context) []SystemItem {
	var out []SystemItem
	if g.isPacman() {
		hookDir := g.sys("etc/pacman.d/hooks")
		target := "/etc/pacman.d/hooks/sweep-paccache.hook"
		if f, ok := grepDir(hookDir, "*.hook", "paccache"); ok {
			out = append(out, SystemItem{Name: "pacman paccache hook", OK: true, Detail: f})
		} else {
			out = append(out, SystemItem{
				Name: "pacman paccache hook", Detail: "no hook in /etc/pacman.d/hooks runs paccache",
				Content: PaccacheHook, TargetPath: target,
				Pre: []string{"sudo pacman -S --needed pacman-contrib"},
			})
		}
		en := ""
		if res, err := g.Runner.Run(ctx, run.Cmd{Name: "systemctl", Args: []string{"is-enabled", "paccache.timer"}, Timeout: 15 * time.Second}); err == nil || res.Output != "" {
			en = strings.TrimSpace(res.Output)
		}
		it := SystemItem{Name: "paccache.timer", OK: en == "enabled", Detail: "is-enabled: " + orDash(en)}
		if !it.OK {
			it.Commands = []string{"sudo systemctl enable --now paccache.timer"}
		}
		out = append(out, it)
	}
	jdir := g.sys("etc/systemd/journald.conf.d")
	target := "/etc/systemd/journald.conf.d/sweep-size.conf"
	if f, ok := grepDir(jdir, "*.conf", "SystemMaxUse"); ok {
		out = append(out, SystemItem{Name: "journald SystemMaxUse", OK: true, Detail: f})
	} else {
		out = append(out, SystemItem{
			Name: "journald SystemMaxUse", Detail: "no drop-in caps the journal",
			Content: JournaldDropIn, TargetPath: target,
			Commands: []string{"sudo systemctl restart systemd-journald"},
		})
	}
	return out
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// --- legacy disk-guard -------------------------------------------------------

func (g *Guard) legacy(ctx context.Context) ([]string, bool) {
	var found []string
	dir := UserUnitDir(g.Paths.ConfigHome)
	for _, t := range LegacyTimers {
		present := false
		if _, err := os.Stat(filepath.Join(dir, t)); err == nil {
			present = true
		}
		if !present {
			if res, _ := g.systemctlUser(ctx, "is-enabled", t); strings.TrimSpace(res.Output) == "enabled" {
				present = true
			}
		}
		if present {
			found = append(found, t)
		}
	}
	_, err := os.Stat(filepath.Join(g.Paths.Home, ".local/bin/disk-guard"))
	return found, err == nil
}

// --- install / uninstall -----------------------------------------------------

// InstallOptions tune Install.
type InstallOptions struct {
	ReplaceDiskGuard bool
	System           bool // run the sudo commands (requires TTY)
	TTY              bool
}

// Install writes and enables the user units, configures yay/paru, and prints
// (or with System on a TTY, runs) the system-level commands.
func (g *Guard) Install(ctx context.Context, o InstallOptions) error {
	if g.Exe == "" || !filepath.IsAbs(g.Exe) {
		return errors.New("cannot determine the absolute path of the sweep binary")
	}
	if strings.HasPrefix(g.Exe, os.TempDir()) || strings.Contains(g.Exe, "/go-build") {
		g.printf("warning: %s looks temporary; install sweep to ~/.local/bin first (make install)", g.Exe)
	}
	pre := ""
	if g.DryRun {
		pre = "[dry-run] "
	}
	dir := UserUnitDir(g.Paths.ConfigHome)
	units := Units(g.Exe, g.Paths.Home)
	g.printf("User timers (%s), ExecStart uses %s:", dir, ExecPath(g.Exe, g.Paths.Home))
	changed := false
	for _, n := range UnitNames {
		p := filepath.Join(dir, n)
		cur, err := os.ReadFile(p)
		if err == nil && string(cur) == units[n] {
			g.printf("  ok        %s (already up to date)", n)
			continue
		}
		changed = true
		g.printf("  %swrite  %s", pre, p)
		if g.DryRun {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(units[n]), 0o644); err != nil {
			return err
		}
	}
	steps := [][]string{}
	if changed {
		steps = append(steps, []string{"daemon-reload"})
	}
	steps = append(steps, []string{"enable", "--now", CheckTimer, CleanTimer})
	for _, s := range steps {
		g.printf("  %ssystemctl --user %s", pre, strings.Join(s, " "))
		if g.DryRun {
			continue
		}
		if res, err := g.systemctlUser(ctx, s...); err != nil {
			return fmt.Errorf("systemctl --user %s: %v: %s", strings.Join(s, " "), err, run.Tail(res.Output, 300))
		}
	}

	// Legacy disk-guard.
	legacy, script := g.legacy(ctx)
	if len(legacy) > 0 {
		if o.ReplaceDiskGuard {
			args := append([]string{"disable", "--now"}, legacy...)
			g.printf("Legacy disk-guard: %ssystemctl --user %s (the script itself is kept)", pre, strings.Join(args, " "))
			if !g.DryRun {
				if res, err := g.systemctlUser(ctx, args...); err != nil {
					g.printf("  failed: %v %s", err, run.Tail(res.Output, 200))
				}
			}
		} else {
			g.printf("Legacy disk-guard timers found: %s", strings.Join(legacy, ", "))
			g.printf("  They overlap with sweep. Run 'sweep guard install --replace-disk-guard' to disable them.")
		}
	} else if script {
		g.printf("Legacy ~/.local/bin/disk-guard script found (no active timers); it is left untouched.")
	}

	// AUR helpers.
	for _, it := range g.aurStatus() {
		if it.OK {
			g.printf("  ok        %s", it.Name)
			continue
		}
		switch it.Name {
		case "yay cleanAfter":
			g.printf("  %syay -Y --cleanafter --save", pre)
			if !g.DryRun {
				if res, err := g.Runner.Run(ctx, run.Cmd{Name: "yay", Args: []string{"-Y", "--cleanafter", "--save"}, Timeout: time.Minute}); err != nil {
					g.printf("  failed: %v %s", err, run.Tail(res.Output, 200))
				}
			}
		case "paru CleanAfter":
			p := g.paruConfig()
			g.printf("  %sadd CleanAfter under [options] in %s", pre, p)
			if !g.DryRun {
				if err := g.enableParuCleanAfter(p); err != nil {
					return err
				}
			}
		}
	}

	return g.systemLevel(ctx, o)
}

func (g *Guard) systemLevel(ctx context.Context, o InstallOptions) error {
	var todo []SystemItem
	g.printf("System level (needs root; sweep never runs sudo on its own):")
	for _, it := range g.systemStatus(ctx) {
		if it.OK {
			g.printf("  ok        %s (%s)", it.Name, it.Detail)
			continue
		}
		todo = append(todo, it)
		g.printf("  missing   %s: %s", it.Name, it.Detail)
	}
	if len(todo) == 0 {
		return nil
	}
	runIt := o.System && o.TTY && !g.DryRun && os.Getenv("INVOCATION_ID") == ""
	if o.System && !o.TTY {
		g.printf("  --system needs an interactive terminal; printing the commands instead.")
	}
	for _, it := range todo {
		g.printf("\n  # %s", it.Name)
		if !runIt {
			for _, c := range it.Pre {
				g.printf("  %s", c)
			}
			if it.Content != "" {
				g.printf("  sudo mkdir -p %s", filepath.Dir(it.TargetPath))
				g.printf("  sudo tee %s >/dev/null <<'EOF'\n%sEOF", it.TargetPath, it.Content)
			}
			for _, c := range it.Commands {
				g.printf("  %s", c)
			}
			continue
		}
		cmds := append([]string{}, it.Pre...)
		if it.Content != "" {
			f, err := os.CreateTemp("", "sweep-*.conf")
			if err != nil {
				return err
			}
			_, werr := f.WriteString(it.Content)
			f.Close()
			if werr != nil {
				os.Remove(f.Name())
				return werr
			}
			_ = os.Chmod(f.Name(), 0o644)
			defer os.Remove(f.Name())
			cmds = append(cmds, "sudo install -Dm644 "+f.Name()+" "+it.TargetPath)
		}
		cmds = append(cmds, it.Commands...)
		for _, c := range cmds {
			g.printf("  $ %s", c)
			if err := sudoRun(ctx, strings.Fields(c)); err != nil {
				return fmt.Errorf("%s: %w", c, err)
			}
		}
	}
	if !runIt {
		g.printf("\n  Run 'sweep guard install --system' in a terminal to apply these with sudo.")
	}
	return nil
}

// sudoRun runs argv (which starts with "sudo") with the terminal attached so
// sudo can prompt. Only reachable with --system on a TTY.
func sudoRun(ctx context.Context, argv []string) error {
	if len(argv) == 0 || argv[0] != "sudo" {
		return fmt.Errorf("refusing to run non-sudo command %q", argv)
	}
	cmd := exec.CommandContext(ctx, "sudo", argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// Uninstall disables and removes the user units sweep owns.
func (g *Guard) Uninstall(ctx context.Context) error {
	pre := ""
	if g.DryRun {
		pre = "[dry-run] "
	}
	g.printf("%ssystemctl --user disable --now %s %s", pre, CheckTimer, CleanTimer)
	if !g.DryRun {
		_, _ = g.systemctlUser(ctx, "disable", "--now", CheckTimer, CleanTimer)
	}
	dir := UserUnitDir(g.Paths.ConfigHome)
	for _, n := range UnitNames {
		p := filepath.Join(dir, n)
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		g.printf("%sremove %s", pre, p)
		if !g.DryRun {
			if err := os.Remove(p); err != nil {
				return err
			}
		}
	}
	g.printf("%ssystemctl --user daemon-reload", pre)
	if !g.DryRun {
		_, _ = g.systemctlUser(ctx, "daemon-reload")
	}
	g.printf("yay/paru settings and system-level settings are left as they are.")
	return nil
}
