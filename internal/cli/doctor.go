// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/albuquerquesz/sweep/internal/mole"
	"github.com/albuquerquesz/sweep/internal/notify"
	"github.com/albuquerquesz/sweep/internal/run"
)

type finding struct {
	status string // ok, warn, fail, info
	name   string
	detail string
	fix    []string
}

func (a *App) cmdDoctor(ctx context.Context, args []string) error {
	fs := a.flags("doctor")
	if err := a.parse(fs, args); err != nil {
		return err
	}
	var fs2 []finding
	add := func(f finding) { fs2 = append(fs2, f) }

	// Config.
	src := a.Cfg.Source
	if src == "" {
		src = "defaults (no config file)"
	}
	add(finding{status: "ok", name: "config", detail: src})
	for _, w := range a.Cfg.Warnings {
		add(finding{status: "warn", name: "config", detail: w})
	}
	if len(a.Cfg.ProjectRoots) == 0 {
		add(finding{status: "info", name: "project roots", detail: "none of the configured project_roots exist; .turbo and worktree rules find nothing"})
	}
	if a.Root {
		add(finding{status: "fail", name: "user", detail: "running as root", fix: []string{"run sweep as your normal user"}})
	}

	// Disk.
	if us, err := a.usages(); err == nil {
		for _, u := range us {
			if u.Btrfs {
				add(finding{status: "info", name: "btrfs " + u.Mount, detail: "freed space shows up after the transaction commits; snapshots (snapper/timeshift) keep deleted data referenced"})
			}
		}
	}

	// Mole.
	if in, ok := a.mole(); ok {
		v := in.Version
		if v == "" {
			v = "unknown version"
		}
		add(finding{status: "ok", name: "Mole", detail: fmt.Sprintf("%s (%s) - sweep delegates mo clean / mo purge to it", in.Bin, v)})
	} else {
		add(finding{status: "info", name: "Mole", detail: "not installed; sweep uses only its own rules",
			fix: []string{"optional, review the script first: " + mole.InstallOneLiner}})
	}

	// Notifications.
	if ok, err := notify.NotifySendSupportsActions(); err != nil {
		add(finding{status: "warn", name: "notify-send", detail: "not found (D-Bus is used directly; notify-send is the fallback)", fix: []string{"sudo pacman -S libnotify   # or your distro's libnotify package"}})
	} else if !ok {
		add(finding{status: "warn", name: "notify-send", detail: "no --action support (libnotify < 0.7.10); the \"Clean now\" button needs the D-Bus path"})
	} else {
		add(finding{status: "ok", name: "notify-send", detail: "supports --action"})
	}
	if si, err := notify.Probe(); err != nil {
		add(finding{status: "warn", name: "notification daemon", detail: err.Error(),
			fix: []string{"start a daemon such as swaync, mako or dunst in your compositor's autostart"}})
	} else {
		caps := strings.Join(si.Capabilities, ",")
		st := "ok"
		detail := fmt.Sprintf("%s %s (%s)", si.Name, si.Version, caps)
		if !strings.Contains(","+caps+",", ",actions,") {
			st = "warn"
			detail += " - no 'actions' capability: the \"Clean now\" button will not show"
		}
		add(finding{status: st, name: "notification daemon", detail: detail})
	}

	// Session environment for systemd user units.
	for _, v := range []string{"DBUS_SESSION_BUS_ADDRESS", "WAYLAND_DISPLAY"} {
		if os.Getenv(v) == "" {
			add(finding{status: "info", name: v, detail: "unset in this shell"})
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	res, err := a.Runner.Run(cctx, run.Cmd{Name: "systemctl", Args: []string{"--user", "show-environment"}, Timeout: 10 * time.Second})
	cancel()
	if err != nil {
		add(finding{status: "warn", name: "systemd user session", detail: "systemctl --user unavailable: " + run.Tail(res.Output, 120),
			fix: []string{"timers need a systemd user session (loginctl enable-linger $USER for headless use)"}})
	} else {
		var missing []string
		for _, v := range []string{"DBUS_SESSION_BUS_ADDRESS", "WAYLAND_DISPLAY"} {
			if !strings.Contains(res.Output, v+"=") {
				missing = append(missing, v)
			}
		}
		if len(missing) == 0 {
			add(finding{status: "ok", name: "systemd user env", detail: "DBUS_SESSION_BUS_ADDRESS and WAYLAND_DISPLAY are exported to user units"})
		} else {
			st := "warn"
			if len(missing) == 1 && missing[0] == "WAYLAND_DISPLAY" {
				st = "info" // notifications only need the bus
			}
			add(finding{status: st, name: "systemd user env", detail: "missing in user units: " + strings.Join(missing, ", "),
				fix: []string{"add to your compositor autostart: dbus-update-activation-environment --systemd WAYLAND_DISPLAY XDG_CURRENT_DESKTOP",
					"or once: systemctl --user import-environment " + strings.Join(missing, " ")}})
		}
	}

	// Guard: timers, AUR helpers, system settings, legacy disk-guard.
	r := a.guard(true).Status(ctx)
	for _, u := range r.Units {
		if !strings.HasSuffix(u.Name, ".timer") {
			continue
		}
		switch {
		case !u.Present:
			add(finding{status: "warn", name: u.Name, detail: "not installed", fix: []string{"sweep guard install"}})
		case !u.UpToDate:
			add(finding{status: "warn", name: u.Name, detail: "unit file differs from this sweep version", fix: []string{"sweep guard install"}})
		case u.Enabled != "enabled":
			add(finding{status: "warn", name: u.Name, detail: "installed but " + u.Enabled, fix: []string{"systemctl --user enable --now " + u.Name}})
		default:
			add(finding{status: "ok", name: u.Name, detail: u.Enabled + ", " + u.Active})
		}
	}
	for _, it := range append(r.AUR, r.System...) {
		f := finding{status: "ok", name: it.Name, detail: it.Detail}
		if !it.OK {
			f.status = "warn"
			f.fix = append(append([]string{}, it.Pre...), it.Commands...)
			if it.TargetPath != "" {
				f.fix = append([]string{"sweep guard install   # prints the file content and exact sudo commands"}, f.fix...)
			}
		}
		add(f)
	}
	if len(r.DiskGuard) > 0 {
		add(finding{status: "warn", name: "legacy disk-guard", detail: "timers active: " + strings.Join(r.DiskGuard, ", "),
			fix: []string{"sweep guard install --replace-disk-guard   # disables the timers, keeps the script"}})
	}

	worst := 0
	for _, f := range fs2 {
		tag := map[string]string{"ok": "[ ok ]", "warn": "[warn]", "fail": "[FAIL]", "info": "[info]"}[f.status]
		fmt.Fprintf(a.Out, "%s %-22s %s\n", tag, f.name, f.detail)
		for _, fx := range f.fix {
			fmt.Fprintf(a.Out, "       fix: %s\n", fx)
		}
		if f.status == "fail" {
			worst = 2
		} else if f.status == "warn" && worst < 1 {
			worst = 1
		}
	}
	if worst == 2 {
		return fmt.Errorf("doctor found failures")
	}
	return nil
}
