# sweep

**Mole cleans when you ask. sweep watches, and acts before the disk fills.**

sweep is a small, static Go binary for Linux desktops (built on Arch +
Hyprland/Wayland, works on any systemd distro). It watches free space, warns
you with a desktop notification that has a **Clean now** button, cleans on its
own when space gets critical, and installs the timers and package-manager
settings that keep the disk from filling up again.

When [Mole](https://github.com/tw93/Mole) is installed, sweep runs `mo clean`
first (and `mo purge` only if you opt in). When it isn't, sweep falls back to
its own rules. [Leia em português](README.pt-BR.md).

```
$ sweep
Level: ok

  /                181G free of 476G      61% used  ok       (warn < 40.0G, act < 15.0G)  btrfs

Thresholds:   warn_free=40G  act_free=15G  auto on act: safe
Last check:   12m ago
Last clean:   3d ago (freed 6.2G)
Mole:         installed (0.8.0) - safe/deep cleans delegate to mo
Reclaimable:  ~1.9G in known dev caches ('sweep scan' for the full list)
```

## Why sweep

| | Mole | sweep |
|---|---|---|
| When | when you run it | all the time: an hourly check plus a weekly clean |
| Trigger | you | thresholds (`warn_free`, `act_free`, absolute or %) |
| Feedback | terminal | desktop notification with a **Clean now** button, waybar module |
| Dev caches | many system and app caches | adds pnpm store prune, yarn berry, uv, Playwright and Puppeteer browsers, Electron, Gradle, age-filtered where it matters |
| AI agent worktrees | `mo purge` removes build artifacts from projects it rates old (see Mole's README) | `node_modules` inside **stale** linked worktrees under your project roots (`<repo>/.claude/worktrees/*`, `orca/workspaces/*/*`, …); main checkouts are never touched |
| Docker | see Mole's README | `docker builder prune --filter until=168h` (deep) |
| Prevention | — | systemd user timers, yay/paru clean-after, pacman paccache hook and journald cap (printed, applied only with `--system`) |

sweep complements Mole; it does not replace it. With Mole installed, a sweep
clean runs `mo clean` first and skips its own rules for whatever Mole already
covers. Mole decides on its own what it deletes, so sweep's safety checks do
not apply to it (see [Delegated commands](#delegated-commands)).

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/albuquerquesz/sweep/main/install.sh | sh
```

The script downloads the latest release for amd64 or arm64, checks it against
`checksums.txt` (SHA-256) and installs it to `~/.local/bin/sweep`. It needs no
sudo. To build from source (Go 1.24+):

```sh
git clone https://github.com/albuquerquesz/sweep && cd sweep
make install            # CGO_ENABLED=0 static build into ~/.local/bin
```

Then:

```sh
sweep doctor                     # what works, what is missing, exact fixes
sweep guard install --dry-run    # review
sweep guard install              # hourly check + weekly safe clean
```

Mole is optional. Its install command, from Mole's README, is
`curl -fsSL https://raw.githubusercontent.com/tw93/Mole/linux/install.sh | bash`.
`sweep doctor` prints it and never runs it.

### Shell completions

```sh
sweep completion bash > ~/.local/share/bash-completion/completions/sweep
sweep completion fish > ~/.config/fish/completions/sweep.fish
sweep completion zsh  > "${fpath[1]}/_sweep"   # or, in ~/.zshrc: source <(sweep completion zsh)
```

### Uninstall

```sh
sweep guard uninstall                 # stops and removes the user timers
rm ~/.local/bin/sweep
rm -r ~/.config/sweep ~/.local/state/sweep   # config, history and state (optional)
```

`guard uninstall` leaves yay/paru and system-level settings as they are.

## Commands

| command | what it does |
|---|---|
| `sweep` / `sweep status [--json\|--waybar]` | free space per mount, level, thresholds, last check and clean, Mole, reclaimable estimate |
| `sweep check [--dry-run] [--no-wait]` | evaluates the policy below; never interactive |
| `sweep clean [--level safe\|deep \| --safe \| --deep] [--dry-run] [--yes\|-y] [--notify]` | shows the plan with sizes, asks on a terminal, then cleans and reports the space actually freed; exits 1 if any action failed |
| `sweep scan [--json]` | everything sweep's rules could reclaim, largest first; deletes nothing |
| `sweep guard install\|uninstall\|status [--dry-run] [--system] [--replace-disk-guard] [--json]` | prevention (see below) |
| `sweep waybar` | one JSON line for a waybar module ([docs/waybar.md](docs/waybar.md)) |
| `sweep config [path\|edit\|init [--force]]` | show the effective config, its path, open it in `$EDITOR`, or write the documented defaults |
| `sweep history [--json] [--limit N]` | past runs from `$XDG_STATE_HOME/sweep/history.jsonl` |
| `sweep doctor` | Mole, notify-send actions, notification daemon, systemd user env, timers, yay/paru, pacman hook, journald |
| `sweep completion bash\|zsh\|fish` | shell completion (see [Shell completions](#shell-completions)) |
| `sweep version` | version |

### `check` policy

| level | condition | action |
|---|---|---|
| ok | free ≥ `warn_free` | nothing; the cooldown resets |
| warn | free < `warn_free` | notification with **Clean now**, which starts `sweep clean --level safe --yes --notify` as a transient user unit |
| critical | free < `act_free` | runs `auto_level_on_act` (default `safe`), then notifies how much was freed |

A notification repeats only when the level gets worse or `cooldown` (default
6h) has passed. An automatic clean repeats only under the same rule. The
wait for the button is bounded (4 minutes), and then the notification is
closed so it doesn't linger in swaync.

### Clean levels

Every command takes `--help`.

**safe**
- `mo clean` if Mole is installed and `protect` is empty. It runs with stdin set to `/dev/null`, in a
  new session with no controlling terminal, and with a timeout, so Mole skips
  its sudo steps ("skipped without sudo") instead of prompting. Its output goes
  to the history.
- bun (`bun pm cache rm -g`), npm (`npm cache clean --force`) and yarn v1
  (`yarn cache clean`). sweep prefers each tool's own command and falls back to
  removing the cache's contents. When `mo clean` runs, sweep skips these because
  Mole covers them.
- The pnpm store via `pnpm store prune`. Zero-byte index files, which make
  prune fail with a JSON error, are removed first, and prune is retried once.
- The yarn berry global cache, and `uv cache prune`.
- Playwright (always keeping the newest revision of each browser), Puppeteer,
  Electron, electron-builder and Gradle caches older than `cache_max_age_days`.
- `~/.var/app/*/cache` entries older than `cache_max_age_days`, skipping apps
  that are running.
- `~/.cache/yay` and `~/.cache/paru/clone`, skipped while yay, paru, makepkg or
  pacman runs. Read-only build directories are handled.
- Trash entries deleted more than `trash_max_age_days` ago, together with their
  `.trashinfo` files.

**deep**: safe, plus:
- `mo purge --yes`, only if Mole is installed, `protect` is empty and you set
  `mole_purge = true`. Mole's purge removes build artifacts (`node_modules`,
  `target`, `dist`, …) in every project it rates old, **main checkouts
  included**, by its own rules.
- `.turbo` directories under your project roots larger than `turbo_max`.
- `node_modules` inside **stale** agent worktrees (see the safety model below).
- `docker builder prune -f --filter until=168h`.

After cleaning, sweep syncs and polls free space until it stops changing,
because btrfs returns freed extents only after the transaction commits. It
then reports both the estimated and the observed amount.

### Prevention: `sweep guard`

**User level** (no sudo):
- `sweep-check.timer`: hourly, with `OnBootSec=5min` and `Persistent=true`.
- `sweep-clean.timer`: weekly, with `Persistent=true`. The service runs with
  `Nice=19`, `CPUSchedulingPolicy=idle` and `IOSchedulingClass=idle`.
- yay: `yay -Y --cleanafter --save`. paru: `CleanAfter` in
  `~/.config/paru/paru.conf` (or `$PARU_CONF`). paru reads only one config
  file, so when the user file does not exist yet sweep first copies
  `/etc/paru.conf` into it; a symlinked file is left for you to edit.

**System level** (root):
- A pacman hook that runs `paccache -rk2` and `paccache -ruk0`.
- `paccache.timer`.
- A journald drop-in with `SystemMaxUse=500M`.

sweep checks these settings by their content, so an existing hook counts.
Missing ones are printed as exact commands and file contents. They are applied
only with `sweep guard install --system`, and only on an interactive terminal,
where sudo can prompt you. sweep never runs sudo from a timer.

Legacy `disk-guard` timers (`disk-guard-check.timer`, `disk-guard-clean.timer`)
are detected and reported. `--replace-disk-guard` disables them and leaves the
script in place.

## Configuration

`$XDG_CONFIG_HOME/sweep/config.toml`. `sweep config init` writes this file with
comments:

```toml
mounts = ["/"]
warn_free = "40G"          # or "10%"
act_free  = "15G"          # or "5%"
auto_level_on_act = "safe" # "deep" is an explicit opt-in; "none" only notifies
project_roots = ["~/www", "~/projects", "~/code", "~/dev", "~/src"]  # existing only
agent_worktree_globs = [".claude/worktrees/*", "orca/workspaces/*/*"]
stale_days = 7
turbo_max = "5G"
cache_max_age_days = 30
trash_max_age_days = 30
notify = true
cooldown = "6h"
protect = []               # never touched by sweep's own rules, nor anything inside or above them
waybar_signal = 0          # e.g. 9: pkill -RTMIN+9 waybar after each clean
mole_purge = false         # true: deep level also runs 'mo purge --yes'
```

`protect` binds sweep's own deletions. Mole knows nothing about it, so while
`protect` is non-empty sweep does not run Mole at all and uses its own rules.
With mixed threshold kinds (`warn_free = "10%"`, `act_free = "15G"`) sweep
warns when, for a mount's size, warn would not be above act.

Sizes use binary units, as `df -h` does (`40G` = 40 GiB). Unknown keys produce
a warning.

## Safety model

Every path sweep deletes **itself** goes through one function
(`internal/safety`). Commands sweep delegates to are listed under
[Delegated commands](#delegated-commands). Before it removes anything,
`internal/safety` checks all of the following:

- The path is absolute and clean. Its parent is resolved through symlinks, so a
  symlinked directory can't lead the delete outside its root.
- The resolved path is **strictly inside** one of the rule's own allowed roots.
  It is never the root itself: only a root's contents go.
- Every allowed root is strictly inside `$HOME`, and no part of it below
  `$HOME` is a symlink. Exceptions: the XDG base directories and your project
  roots, and a link that resolves inside its own tool directory (Steam's
  `~/.var/app/<id>/cache -> .cache`). A planted `~/.cache/yay -> ~/Documents`
  is refused, not followed.
- The path is not refused:
  - `/` and `$HOME` are refused.
  - So are the XDG base directories and `~/.local`, the project roots, and any
    parent of these.
  - So is anything **equal to, inside, or above** a `protect` entry or a
    built-in secret (`~/.ssh`, `~/.gnupg`, keyrings, `~/.password-store`).
- Rules that target a name (`.turbo`, `node_modules`) must match it exactly.
- You own the path, and it is on the same filesystem as its root. Mount points
  are refused.

The removal itself never follows a symlink. A symlink is unlinked and its
target is left alone. The walk works on open directory handles (`openat` with
`O_NOFOLLOW`, `unlinkat`), so a directory swapped for a symlink while sweep
is deleting is refused instead of followed. It makes read-only directories
writable before emptying them. A tree with anything mounted inside it,
including same-device bind mounts (read from `/proc/self/mountinfo`), is
refused before anything is removed, and each directory's mount ID is checked
again during the walk.

Agent worktree `node_modules` are removed only when all of these hold:
- The directory is a **linked** worktree: its `.git` is a file pointing into
  `<repo>/.git/worktrees/`. Main checkouts are never touched.
- It is not locked.
- Its last commit, its index, HEAD, `logs/HEAD` and every file and directory
  in the tree (except `node_modules` and `.git`) are all older than
  `stale_days`, so an uncommitted edit deep in `src/` counts as activity.
- No process has its working directory inside it. sweep checks this and the
  edit times again right before the deletion. (An editor or language server
  started from outside the worktree is not detected; the edit times are what
  protect active work there.)

Only `node_modules` directories inside the worktree go. sweep never deletes
source files.

### Delegated commands

These run the tool's own cleanup. The tool, not `internal/safety`, decides what
goes, so `protect`, the staleness rules and the main-checkout guarantee do not
apply to them:

| command | level | what it may remove |
|---|---|---|
| `mo clean` | safe | system and app caches, by Mole's rules (sudo steps are skipped unattended). Not run while `protect` is set. |
| `mo purge --yes` | deep, only with `mole_purge = true` | build artifacts (`node_modules`, `target`, `dist`, …) in projects Mole rates old, **main checkouts included**. Not run while `protect` is set. |
| `bun pm cache rm -g`, `npm cache clean --force`, `yarn cache clean` | safe | the tool's global cache (when the command fails, sweep removes the cache contents itself, through `internal/safety`) |
| `pnpm store prune` | safe | store packages no project references |
| `uv cache prune` | safe | unused entries in uv's cache |
| `docker builder prune -f --filter until=168h` | deep | Docker build cache unused for 7 days, under `/var/lib/docker` |

Sizes reported for `pnpm`, `uv`, `docker` and Mole are upper bounds; the
summary lists them separately ("plus up to …").

`--dry-run` performs zero mutations. The test suite runs full deep plans
against a filesystem and a command runner that fail on any write or exec.

## Files

| path | contents |
|---|---|
| `$XDG_CONFIG_HOME/sweep/config.toml` | configuration |
| `$XDG_STATE_HOME/sweep/history.jsonl` | one JSON object per run (time, command, level, actions, freed bytes, errors, Mole output); rotated at 5 MB |
| `$XDG_STATE_HOME/sweep/state.json` | last check, last level, notification cooldowns, cached estimate |
| `~/.config/systemd/user/sweep-*.{service,timer}` | written by `sweep guard install` |

## Credits

[Mole](https://github.com/tw93/Mole) by tw93 and contributors does the deep
cleaning. sweep's integration follows Mole's documented non-interactive
behavior, and several of sweep's safety ideas come from Mole's
`lib/core/delete.sh`: the protected-path denylist, removing only a root's
children, and the same-device checks. Thank you.

## License

Copyright (C) 2026 the sweep authors.

sweep is free software: you can redistribute it and/or modify it under the
terms of the GNU General Public License as published by the Free Software
Foundation, either version 3 of the License, or (at your option) any later
version (`SPDX-License-Identifier: GPL-3.0-or-later`). See [LICENSE](LICENSE).
