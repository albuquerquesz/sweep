// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/guard"
	"github.com/albuquerquesz/sweep/internal/history"
	"github.com/albuquerquesz/sweep/internal/state"
)

var (
	decide        = state.Decide
	applyDecision = state.Apply
)

// --- guard -------------------------------------------------------------------

func (a *App) guard(dry bool) *guard.Guard {
	return &guard.Guard{Paths: a.Paths, Runner: a.Runner, SysRoot: a.SysRoot, Exe: a.Exe, Out: a.Out, DryRun: dry}
}

func (a *App) cmdGuard(ctx context.Context, args []string) error {
	fs := a.flags("guard")
	dry := fs.Bool("dry-run", false, "print what would change, change nothing")
	sys := fs.Bool("system", false, "also apply system-level settings with sudo (interactive terminal only)")
	replace := fs.Bool("replace-disk-guard", false, "disable the legacy disk-guard timers")
	asJSON := fs.Bool("json", false, "status as JSON")
	if err := a.parse(fs, args); err != nil {
		return err
	}
	sub := "status"
	if fs.NArg() > 0 {
		sub = fs.Arg(0)
	}
	g := a.guard(*dry)
	switch sub {
	case "install":
		if a.Root {
			return errors.New("run 'sweep guard install' as your user; system-level steps use sudo only with --system")
		}
		return g.Install(ctx, guard.InstallOptions{ReplaceDiskGuard: *replace, System: *sys, TTY: a.StdinTTY && a.StdoutTTY})
	case "uninstall":
		return g.Uninstall(ctx)
	case "status":
		r := g.Status(ctx)
		if *asJSON {
			enc := json.NewEncoder(a.Out)
			enc.SetIndent("", "  ")
			return enc.Encode(r)
		}
		a.printGuard(r)
		return nil
	}
	return usageError{"usage: sweep guard install|uninstall|status [--dry-run] [--system] [--replace-disk-guard]"}
}

func mark(ok bool) string {
	if ok {
		return "ok  "
	}
	return "MISS"
}

func (a *App) printGuard(r guard.Report) {
	w := a.Out
	fmt.Fprintln(w, "User timers:")
	for _, u := range r.Units {
		state := "not installed"
		if u.Present {
			state = "installed"
			if !u.UpToDate {
				state += ", outdated (re-run sweep guard install)"
			}
		}
		if u.Enabled != "" {
			state += ", " + u.Enabled
		}
		if u.Active != "" {
			state += ", " + u.Active
		}
		fmt.Fprintf(w, "  [%s] %-20s %s\n", mark(u.Present && u.UpToDate), u.Name, state)
	}
	if len(r.AUR) > 0 {
		fmt.Fprintln(w, "AUR helpers:")
		for _, it := range r.AUR {
			fmt.Fprintf(w, "  [%s] %-22s %s\n", mark(it.OK), it.Name, it.Detail)
		}
	}
	fmt.Fprintln(w, "System (root):")
	for _, it := range r.System {
		fmt.Fprintf(w, "  [%s] %-22s %s\n", mark(it.OK), it.Name, it.Detail)
	}
	if len(r.DiskGuard) > 0 {
		fmt.Fprintf(w, "Legacy disk-guard timers active: %s\n  -> sweep guard install --replace-disk-guard\n", strings.Join(r.DiskGuard, ", "))
	} else if r.DiskScript {
		fmt.Fprintln(w, "Legacy ~/.local/bin/disk-guard script present (no timers).")
	}
}

// --- config ------------------------------------------------------------------

func (a *App) cmdConfig(ctx context.Context, args []string) error {
	fs := a.flags("config")
	force := fs.Bool("force", false, "overwrite an existing file (init)")
	if err := a.parse(fs, args); err != nil {
		return err
	}
	path := a.Paths.File()
	switch fs.Arg(0) {
	case "path":
		fmt.Fprintln(a.Out, path)
		return nil
	case "init":
		if _, err := os.Stat(path); err == nil && !*force {
			return fmt.Errorf("%s exists (use --force to overwrite)", path)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(config.DefaultTOML), 0o644); err != nil {
			return err
		}
		fmt.Fprintln(a.Out, "wrote", path)
		return nil
	case "edit":
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(config.DefaultTOML), 0o644); err != nil {
				return err
			}
		}
		ed := os.Getenv("VISUAL")
		if ed == "" {
			ed = os.Getenv("EDITOR")
		}
		if ed == "" {
			for _, c := range []string{"nano", "vim", "vi"} {
				if _, err := exec.LookPath(c); err == nil {
					ed = c
					break
				}
			}
		}
		if ed == "" {
			return fmt.Errorf("no editor found: set $EDITOR (or edit %s directly)", path)
		}
		parts := strings.Fields(ed)
		cmd := exec.CommandContext(ctx, parts[0], append(parts[1:], path)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
		if _, err := config.Load(a.Paths); err != nil {
			return fmt.Errorf("config saved but invalid: %w", err)
		}
		return nil
	case "":
		if err := a.loadConfig(); err != nil {
			return err
		}
		c := a.Cfg
		src := c.Source
		if src == "" {
			src = "(defaults; " + path + " does not exist - 'sweep config init' writes it)"
		}
		// Print the values as configured (the same spelling 'config init'
		// writes), so the output can be pasted back into config.toml.
		r := c.Raw
		w := a.Out
		fmt.Fprintf(w, "# source: %s\n", src)
		fmt.Fprintf(w, "mounts = %s\n", tomlList(r.Mounts))
		fmt.Fprintf(w, "warn_free = %q\nact_free = %q\nauto_level_on_act = %q\n", r.WarnFree, r.ActFree, c.AutoLevelOnAct)
		fmt.Fprintf(w, "project_roots = %s\n", tomlList(r.ProjectRoots))
		fmt.Fprintf(w, "# project roots that exist and are used: %s\n", tomlList(c.ProjectRoots))
		fmt.Fprintf(w, "agent_worktree_globs = %s\n", tomlList(r.AgentWorktreeGlobs))
		fmt.Fprintf(w, "stale_days = %d\nturbo_max = %q\ncache_max_age_days = %d\ntrash_max_age_days = %d\n", r.StaleDays, r.TurboMax, r.CacheMaxAgeDays, r.TrashMaxAgeDays)
		fmt.Fprintf(w, "notify = %t\ncooldown = %q\nprotect = %s\nwaybar_signal = %d\nmole_purge = %t\n", r.Notify, r.Cooldown, tomlList(r.Protect), r.WaybarSignal, r.MolePurge)
		return nil
	}
	return usageError{"usage: sweep config [path|edit|init [--force]]"}
}

func tomlList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = strconv.Quote(x)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// --- history -----------------------------------------------------------------

func (a *App) cmdHistory(args []string) error {
	fs := a.flags("history")
	asJSON := fs.Bool("json", false, "print JSON")
	limit := fs.Int("limit", 20, "number of entries")
	if err := a.parse(fs, args); err != nil {
		return err
	}
	es, err := a.history().Read()
	if err != nil {
		return err
	}
	if *limit > 0 && len(es) > *limit {
		es = es[len(es)-*limit:]
	}
	if *asJSON {
		if es == nil {
			es = []history.Entry{}
		}
		enc := json.NewEncoder(a.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(es)
	}
	if len(es) == 0 {
		fmt.Fprintln(a.Out, "No history yet:", a.history().Path)
		return nil
	}
	for _, e := range es {
		lvl := e.Level
		if lvl == "" {
			lvl = "-"
		}
		line := fmt.Sprintf("%s  %-6s %-5s freed %-8s", e.Time.Local().Format("2006-01-02 15:04"), e.Command, lvl, human(e.Freed))
		if e.Estimated > 0 {
			line += " est " + human(e.Estimated)
		}
		if n := len(e.Actions); n > 0 {
			line += fmt.Sprintf("  %d action(s)", n)
		}
		if len(e.Errors) > 0 {
			line += fmt.Sprintf("  %d error(s)", len(e.Errors))
		}
		if e.Note != "" {
			line += "  " + e.Note
		}
		fmt.Fprintln(a.Out, line)
	}
	return nil
}
