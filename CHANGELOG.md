# Changelog

All notable changes to sweep are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
uses [Semantic Versioning](https://semver.org/).

## [0.1.0] - 2026-12-04

### Added
- `sweep status` shows free space per watched mount (a shared btrfs pool is
  counted once), the ok/warn/critical level, thresholds, the last check and
  clean, Mole detection and a cached reclaimable estimate. Output can be text,
  `--json` or `--waybar`.
- `sweep check`: threshold policy with absolute (`40G`) or percentage (`10%`)
  limits.
  - On warn it sends a desktop notification with a **Clean now** button, over
    D-Bus with a notify-send fallback; the wait is bounded.
  - On critical it runs an automatic clean at `auto_level_on_act`.
  - A cooldown applies per level.
  - `--dry-run` changes nothing.
- `sweep clean --level safe|deep`.
  - Mole integration: `mo clean` runs non-interactive, in a new session, with
    a timeout. `mo purge --yes` runs at deep level only with
    `mole_purge = true`, and Mole is skipped while `protect` is set, because
    Mole's deletions are outside sweep's safety checks.
  - Dev-cache rules for bun, the pnpm store (including the empty-index fix),
    npm, yarn v1 and berry, uv, Playwright, Puppeteer, Electron, Gradle,
    Flatpak app caches, yay/paru build caches and old trash.
  - `.turbo` directories above a size limit.
  - `node_modules` in stale agent worktrees.
  - Docker builder prune.
  - On a terminal it asks for confirmation. Freed space is measured after
    btrfs settles.
- `sweep scan` lists everything sweep could reclaim, measured concurrently.
- `sweep guard install|uninstall|status`.
  - User level: systemd user timers (hourly check, weekly clean) and yay/paru
    clean-after.
  - System level: the pacman paccache hook, paccache.timer and the journald
    cap are printed, and applied only with `--system` on a TTY.
  - Legacy disk-guard timers are detected, and `--replace-disk-guard` disables
    them.
- `sweep config`, `sweep history` (JSONL), `sweep doctor`, `sweep waybar` and
  `sweep completion bash|zsh|fish`.
- Safety model: a single checked delete function with allowlisted roots and
  symlink resolution. It refuses `$HOME`, `/`, XDG bases, project roots,
  protected paths and rule roots that pass through a symlink, checks
  ownership and same-device, refuses trees containing mount points (bind
  mounts included), and deletes through open directory handles without ever
  following symlinks.

[0.1.0]: https://github.com/albuquerquesz/sweep/releases/tag/v0.1.0
