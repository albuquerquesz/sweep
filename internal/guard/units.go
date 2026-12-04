// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package guard installs sweep's prevention layer: systemd user timers,
// AUR helper clean-after settings, and (printed, never silently applied)
// system-level pacman/journald settings.
package guard

import (
	"path/filepath"
	"strings"
)

// Unit names.
const (
	CheckService = "sweep-check.service"
	CheckTimer   = "sweep-check.timer"
	CleanService = "sweep-clean.service"
	CleanTimer   = "sweep-clean.timer"
)

// UnitNames lists the units sweep owns, in install order.
var UnitNames = []string{CheckService, CheckTimer, CleanService, CleanTimer}

// ExecPath renders the binary path for ExecStart, using %h for $HOME.
// A literal % is a specifier in unit files, so it is written as %%.
func ExecPath(exe, home string) string {
	p := strings.ReplaceAll(exe, "%", "%%")
	if strings.HasPrefix(exe, home+"/") {
		p = "%h/" + strings.ReplaceAll(strings.TrimPrefix(exe, home+"/"), "%", "%%")
	}
	if strings.ContainsAny(p, " \t\"'\\") {
		p = `"` + strings.ReplaceAll(strings.ReplaceAll(p, `\`, `\\`), `"`, `\"`) + `"`
	}
	return p
}

// Units returns the unit file contents keyed by file name.
func Units(exe, home string) map[string]string {
	bin := ExecPath(exe, home)
	return map[string]string{
		CheckService: `# Managed by sweep (sweep guard install). Do not edit; re-run the installer.
[Unit]
Description=sweep: check free disk space and act before it runs out
Documentation=https://github.com/albuquerquesz/sweep

[Service]
Type=oneshot
ExecStart=` + bin + ` check
Nice=19
CPUSchedulingPolicy=idle
IOSchedulingClass=idle
IOSchedulingPriority=7
TimeoutStartSec=45min
`,
		CheckTimer: `# Managed by sweep (sweep guard install). Do not edit; re-run the installer.
[Unit]
Description=sweep: hourly disk space check

[Timer]
OnBootSec=5min
OnCalendar=hourly
Persistent=true
AccuracySec=1min
RandomizedDelaySec=2min

[Install]
WantedBy=timers.target
`,
		CleanService: `# Managed by sweep (sweep guard install). Do not edit; re-run the installer.
[Unit]
Description=sweep: weekly safe clean
Documentation=https://github.com/albuquerquesz/sweep

[Service]
Type=oneshot
ExecStart=` + bin + ` clean --level safe --yes --notify
Nice=19
CPUSchedulingPolicy=idle
IOSchedulingClass=idle
IOSchedulingPriority=7
TimeoutStartSec=2h
`,
		CleanTimer: `# Managed by sweep (sweep guard install). Do not edit; re-run the installer.
[Unit]
Description=sweep: weekly safe clean

[Timer]
OnCalendar=weekly
Persistent=true
RandomizedDelaySec=1h
AccuracySec=1h

[Install]
WantedBy=timers.target
`,
	}
}

// UserUnitDir is where user units live.
func UserUnitDir(configHome string) string { return filepath.Join(configHome, "systemd", "user") }

// PaccacheHook is the pacman hook sweep proposes.
const PaccacheHook = `# Installed by sweep: keep the 2 newest versions of installed packages and
# drop every cached version of uninstalled packages after each transaction.
[Trigger]
Operation = Upgrade
Operation = Install
Operation = Remove
Type = Package
Target = *

[Action]
Description = Cleaning pacman cache (keep 2 versions)...
When = PostTransaction
Exec = /bin/sh -c "/usr/bin/paccache -rk2; /usr/bin/paccache -ruk0"
Depends = pacman-contrib
`

// JournaldDropIn caps the system journal.
const JournaldDropIn = `# Installed by sweep: cap the persistent journal.
[Journal]
SystemMaxUse=500M
`
