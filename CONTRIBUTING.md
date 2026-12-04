# Contributing to sweep

Thanks for helping. sweep deletes files on people's workstations, so the bar
for anything that touches deletion is high.

## Setup

```sh
make test     # go test ./...
make vet      # go vet ./...
make lint     # vet + gofmt check
make build    # static binary (CGO_ENABLED=0)
```

Go 1.24+ is required. Keep dependencies minimal: the standard library,
`github.com/BurntSushi/toml` and `github.com/godbus/dbus/v5`.

## Layout

| package | role |
|---|---|
| `internal/safety` | **the only code that deletes**; every refusal rule lives here |
| `internal/rules` | discovers reclaimable items; never deletes |
| `internal/actions` | builds plans and executes them (dry-run aware) |
| `internal/mole` | Mole detection and command construction |
| `internal/run` | command runner: stdin=/dev/null, new session, timeouts |
| `internal/disk` | statfs, levels, tree sizes, btrfs settle polling |
| `internal/state`, `internal/history` | cooldown state and the JSONL log |
| `internal/notify` | D-Bus notifications with a notify-send fallback |
| `internal/guard` | systemd units, yay/paru, pacman/journald advice |
| `internal/cli` | commands and output |

## Rules for changes

- **Never test against your real `$HOME`.** Use `testutil.NewHome(t)`. Its
  fakes (`testutil.FailFS`, `testutil.FailRunner`) make any mutation fail.
- A new cleanup rule must:
  - return `rules.Item`s whose `safety.Allow` roots are as narrow as possible
    (the cache directory, not its parent) and strictly inside `$HOME`;
  - prefer the tool's own command, with a timeout and a path fallback;
  - skip when the owning tool is running;
  - come with a table-driven test that uses a fake home, plus a case in the
    dry-run zero-mutation test.
- A new refusal belongs in `safety.Remover.Check` and needs a row in
  `TestCheckRefusals`.
- If you change a systemd unit template, run `make golden` and review the
  diff in `internal/guard/testdata`.
- Never add code that runs `sudo` without an interactive terminal and an
  explicit flag.
- Before you open a PR, `gofmt`, `go vet` and `go test ./...` must pass.

## Commits and releases

Use short, imperative commit subjects (`rules: add cargo registry cache`).
Releases are tagged `vX.Y.Z`, and the release workflow builds them with
goreleaser. Add an entry to `CHANGELOG.md` with every change users will notice.

By contributing you agree that your contributions are licensed under
GPL-3.0-or-later.
