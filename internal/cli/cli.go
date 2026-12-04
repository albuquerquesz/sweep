// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package cli implements sweep's command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/disk"
	"github.com/albuquerquesz/sweep/internal/history"
	"github.com/albuquerquesz/sweep/internal/mole"
	"github.com/albuquerquesz/sweep/internal/notify"
	"github.com/albuquerquesz/sweep/internal/proc"
	"github.com/albuquerquesz/sweep/internal/rules"
	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/safety"
	"github.com/albuquerquesz/sweep/internal/state"
	"golang.org/x/sys/unix"
)

// Version is set at build time with -ldflags "-X .../cli.Version=v0.1.0".
var Version = "dev"

// App wires sweep's dependencies. Tests replace fields with fakes.
type App struct {
	Out, Err io.Writer
	In       io.Reader

	Paths    config.Paths
	Cfg      *config.Config
	Runner   run.Runner
	Procs    proc.Lister
	Disk     disk.Provider
	Notifier notify.Notifier
	FS       safety.FS
	Now      func() time.Time
	Exe      string
	SysRoot  string

	StdinTTY, StdoutTTY bool
	Root                bool // running as uid 0

	SettleInterval, SettleTimeout time.Duration
	NotifyWait                    time.Duration
	// LookMole finds Mole; nil means mole.Detect with Runner.LookPath.
	LookMole func() (*mole.Install, bool)
}

// isTTY reports whether f is a terminal. A character-device check is not
// enough: /dev/null (the stdin of systemd units and cron jobs) is one too.
func isTTY(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}

// stableExe returns the path the systemd units should run. os.Executable is
// already symlink-resolved on Linux, which pins versioned install paths
// (Homebrew Cellar, Nix store) that disappear on upgrade; when the 'sweep'
// found on PATH is the same file, its unresolved path is used instead.
func stableExe() string {
	exe, _ := os.Executable()
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	if onPath, err := exec.LookPath("sweep"); err == nil && filepath.IsAbs(onPath) {
		if r, err := filepath.EvalSymlinks(onPath); err == nil && r == exe {
			return filepath.Clean(onPath)
		}
	}
	return exe
}

// NewApp builds the production App.
func NewApp() (*App, error) {
	p, err := config.ResolvePaths()
	if err != nil {
		return nil, err
	}
	exe := stableExe()
	return &App{
		Out: os.Stdout, Err: os.Stderr, In: os.Stdin,
		Paths:          p,
		Runner:         run.Exec{},
		Procs:          proc.System{},
		Disk:           disk.Statfs{},
		Notifier:       notify.Desktop{},
		FS:             safety.OSFS{},
		Now:            time.Now,
		Exe:            exe,
		SysRoot:        "/",
		StdinTTY:       isTTY(os.Stdin),
		StdoutTTY:      isTTY(os.Stdout),
		Root:           os.Geteuid() == 0,
		SettleInterval: 2 * time.Second,
		SettleTimeout:  60 * time.Second,
		NotifyWait:     4 * time.Minute,
	}, nil
}

// Main runs sweep with args (without the program name) and returns the exit code.
func Main(args []string) int {
	a, err := NewApp()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sweep:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return a.Run(ctx, args)
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// Run dispatches a command.
func (a *App) Run(ctx context.Context, args []string) int {
	cmd := "status"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	if strings.HasPrefix(cmd, "-") {
		switch cmd {
		case "-h", "--help":
			fmt.Fprint(a.Out, usage)
			return 0
		case "-v", "--version":
			cmd = "version"
		default:
			// Flags without a command belong to status (e.g. `sweep --json`).
			args = append([]string{cmd}, args...)
			cmd = "status"
		}
	}
	var err error
	switch cmd {
	case "help":
		fmt.Fprint(a.Out, usage)
		return 0
	case "version":
		fmt.Fprintf(a.Out, "sweep %s\n", Version)
		return 0
	case "completion":
		err = a.cmdCompletion(args)
	case "config":
		err = a.cmdConfig(ctx, args)
	default:
		if err = a.loadConfig(); err != nil {
			if wantsWaybar(cmd, args) {
				// Never leave the bar module blank: report the problem in it.
				a.waybarError(err)
				return 0
			}
			break
		}
		switch cmd {
		case "status":
			err = a.cmdStatus(ctx, "status", args)
		case "waybar":
			err = a.cmdStatus(ctx, "waybar", append([]string{"--waybar"}, args...))
		case "check":
			err = a.cmdCheck(ctx, args)
		case "clean":
			err = a.cmdClean(ctx, args)
		case "scan":
			err = a.cmdScan(ctx, args)
		case "guard":
			err = a.cmdGuard(ctx, args)
		case "history":
			err = a.cmdHistory(args)
		case "doctor":
			err = a.cmdDoctor(ctx, args)
		default:
			err = usageError{fmt.Sprintf("unknown command %q (see sweep --help)", cmd)}
		}
	}
	if err == nil {
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	fmt.Fprintln(a.Err, "sweep:", err)
	var ue usageError
	if errors.As(err, &ue) {
		return 2
	}
	return 1
}

func wantsWaybar(cmd string, args []string) bool {
	if cmd == "waybar" {
		return true
	}
	if cmd != "status" {
		return false
	}
	for _, x := range args {
		if x == "--waybar" || x == "-waybar" || x == "--waybar=true" {
			return true
		}
	}
	return false
}

func (a *App) loadConfig() error {
	if a.Cfg != nil {
		return nil
	}
	c, err := config.Load(a.Paths)
	if err != nil {
		return err
	}
	for _, w := range c.Warnings {
		fmt.Fprintln(a.Err, "sweep: warning:", w)
	}
	a.Cfg = c
	return nil
}

// synopses are the per-command --help texts.
var synopses = map[string]string{
	"status":  "sweep [status] [--json | --waybar]\n\nFree space, level, thresholds and a reclaimable estimate.",
	"waybar":  "sweep waybar\n\nOne JSON line for a waybar custom module (same as 'sweep status --waybar').",
	"check":   "sweep check [--dry-run] [--no-wait]\n\nEvaluate the thresholds: notify below warn_free, run auto_level_on_act below act_free.",
	"clean":   "sweep clean [--level safe|deep | --safe | --deep] [--dry-run] [--yes | -y] [--notify]\n\nRun the cleanup plan. Asks first on a terminal; without one it needs --yes.",
	"scan":    "sweep scan [--json]\n\nList everything reclaimable, largest first. Deletes nothing.",
	"guard":   "sweep guard [install | uninstall | status] [--dry-run] [--system] [--replace-disk-guard] [--json]\n\nInstall or inspect the systemd user timers, AUR helper clean-after settings\nand the system-level pacman/journald advice (applied with sudo only with --system).",
	"config":  "sweep config [path | edit | init [--force]]\n\nWithout an argument, print the effective configuration.",
	"history": "sweep history [--json] [--limit N]\n\nPast runs, oldest first.",
	"doctor":  "sweep doctor\n\nCheck notifications, timers, Mole and system settings.",
}

func (a *App) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("sweep "+name, flag.ContinueOnError)
	// flag's own messages use single dashes and are printed twice with
	// ours; errors are reported once by Run, help by Usage below.
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	return fs
}

// printHelp prints a command's synopsis and its flags with double dashes.
func (a *App) printHelp(fs *flag.FlagSet) {
	name := strings.TrimPrefix(fs.Name(), "sweep ")
	fmt.Fprintf(a.Out, "Usage: %s\n", synopses[name])
	if name == "waybar" {
		return
	}
	var lines []string
	fs.VisitAll(func(f *flag.Flag) {
		n := "--" + f.Name
		if len(f.Name) == 1 {
			n = "-" + f.Name
		}
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
			n += " " + strings.ToUpper(f.Name[:1])
			if f.Name == "level" {
				n = "--level safe|deep"
			} else if f.Name == "limit" {
				n = "--limit N"
			}
		}
		u := f.Usage
		if f.DefValue != "" && f.DefValue != "false" && f.DefValue != "0" {
			u += " (default " + f.DefValue + ")"
		}
		lines = append(lines, fmt.Sprintf("  %-22s %s", n, u))
	})
	if len(lines) > 0 {
		fmt.Fprintf(a.Out, "\nFlags:\n%s\n", strings.Join(lines, "\n"))
	}
}

func (a *App) parse(fs *flag.FlagSet, args []string) error {
	// Allow flags after positional arguments ("guard install --dry-run").
	var flagsFirst, pos []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(args[i], "-") {
			flagsFirst = append(flagsFirst, args[i])
			name := strings.TrimLeft(args[i], "-")
			if !strings.Contains(name, "=") {
				if f := fs.Lookup(name); f != nil {
					if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
						if i+1 < len(args) {
							i++
							flagsFirst = append(flagsFirst, args[i])
						}
					}
				}
			}
			continue
		}
		pos = append(pos, args[i])
	}
	if err := fs.Parse(append(flagsFirst, append([]string{"--"}, pos...)...)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			a.printHelp(fs)
			return err
		}
		msg := err.Error()
		if name, ok := strings.CutPrefix(msg, "flag provided but not defined: -"); ok {
			msg = "unknown flag --" + strings.TrimPrefix(name, "-")
		}
		return usageError{fmt.Sprintf("%s (see '%s --help')", msg, fs.Name())}
	}
	return nil
}

func (a *App) mole() (*mole.Install, bool) {
	if a.LookMole != nil {
		return a.LookMole()
	}
	return mole.Detect(a.Runner.LookPath, a.Paths.Home)
}

func (a *App) policy() safety.Policy {
	p := safety.DefaultPolicy(a.Paths.Home,
		[]string{a.Paths.CacheHome, a.Paths.ConfigHome, a.Paths.DataHome, a.Paths.StateHome},
		a.Cfg.ProjectRoots, a.Cfg.Protect)
	return p
}

func (a *App) remover() *safety.Remover {
	return &safety.Remover{FS: a.FS, Policy: a.policy()}
}

func (a *App) env(fast bool) *rules.Env {
	return &rules.Env{
		Paths:   a.Paths,
		Cfg:     a.Cfg,
		Runner:  a.Runner,
		Procs:   a.Procs,
		Checker: a.remover(),
		Now:     a.Now(),
		Fast:    fast,
	}
}

func (a *App) history() history.Log { return history.New(a.Paths.StateDir()) }
func (a *App) state() state.Store   { return state.New(a.Paths.StateDir()) }

func (a *App) usages() ([]disk.Usage, error) {
	us, errs := disk.Collect(a.Disk, a.Cfg.Mounts)
	for _, e := range errs {
		fmt.Fprintln(a.Err, "sweep: warning:", e)
	}
	if len(us) == 0 {
		return nil, errors.New("no watched mount could be read")
	}
	for _, u := range us {
		if p := a.Cfg.ThresholdProblem(u.Total); p != "" {
			fmt.Fprintf(a.Err, "sweep: warning: %s: %s\n", u.Mount, p)
		}
	}
	return us, nil
}

func (a *App) levels(us []disk.Usage) (disk.Level, []disk.Level) {
	ls := make([]disk.Level, len(us))
	for i, u := range us {
		ls[i] = disk.Evaluate(u, a.Cfg.WarnFree, a.Cfg.ActFree)
	}
	return disk.Worst(ls...), ls
}

func human(n int64) string { return config.FormatBytes(n) }

func (a *App) tilde(p string) string {
	if p == a.Paths.Home {
		return "~"
	}
	if strings.HasPrefix(p, a.Paths.Home+"/") {
		return "~/" + p[len(a.Paths.Home)+1:]
	}
	return p
}

func ago(now, t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

const usage = `sweep - keeps your disk from filling up (the proactive companion to Mole)

Usage:
  sweep [status] [--json|--waybar]   free space, level, thresholds, reclaimable estimate
  sweep check [--dry-run] [--no-wait]
                                     evaluate thresholds: notify on warn, auto-clean on act
  sweep clean [--level safe|deep | --safe | --deep] [--dry-run] [--yes|-y] [--notify]
                                     run the cleanup plan (asks first on a terminal)
  sweep scan [--json]                list everything reclaimable, largest first (deletes nothing)
  sweep guard [install|uninstall|status] [--dry-run] [--system] [--replace-disk-guard] [--json]
                                     timers, AUR helper settings, pacman/journald advice
  sweep waybar                       one JSON line for a waybar custom module
  sweep config [path|edit|init [--force]]
                                     show or edit $XDG_CONFIG_HOME/sweep/config.toml
  sweep history [--json] [--limit N] past runs
  sweep doctor                       check notifications, timers, Mole and system settings
  sweep completion bash|zsh|fish     shell completion script (sweep completion --help)
  sweep version

Run 'sweep <command> --help' for a command's flags.

Levels:
  safe  mo clean (if Mole is installed and protect is empty) + dev caches (bun,
        pnpm store prune, npm, yarn, uv, old playwright/puppeteer/electron/gradle,
        old flatpak app caches, AUR build caches, trash older than
        trash_max_age_days)
  deep  safe + large .turbo dirs under project roots + node_modules in stale
        agent worktrees + docker builder prune (>168h) + mo purge --yes (only
        with mole_purge = true)

Every path sweep deletes itself is checked: it must sit strictly inside $HOME,
under the rule's own root, outside protected paths, and symlinks are never
followed. Delegated commands (mo, docker, pnpm, npm, bun, yarn, uv) decide on
their own what they remove; see "Delegated commands" in the README.
`
