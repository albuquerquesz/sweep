#!/bin/sh
# Install the latest sweep release into ~/.local/bin (no sudo).
#   curl -fsSL https://raw.githubusercontent.com/albuquerquesz/sweep/main/install.sh | sh
# Environment: SWEEP_VERSION=v0.1.0 (or 0.1.0) pins a version; SWEEP_BINDIR
# changes the target.
#
# Everything runs from main() on the last line, so a truncated download
# cannot execute half of the script.
set -eu

REPO="albuquerquesz/sweep"
BINDIR="${SWEEP_BINDIR:-$HOME/.local/bin}"

die() { echo "install.sh: $*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "missing required tool: $1"; }

main() {
  [ "$(id -u)" -ne 0 ] || die "run as your user, not root (sweep is a per-user tool)"
  [ "$(uname -s)" = "Linux" ] || die "sweep supports Linux only"
  need curl
  need tar
  need sha256sum
  need install
  need mktemp

  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac

  if [ -n "${SWEEP_VERSION:-}" ]; then
    TAG="$SWEEP_VERSION"
    case "$TAG" in v*) ;; *) TAG="v$TAG" ;; esac
  else
    # Follow the /releases/latest redirect instead of the rate-limited API.
    URL=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest") \
      || die "could not reach github.com"
    TAG="${URL##*/}"
    case "$TAG" in v*) ;; *) die "could not determine the latest release (got $URL)" ;; esac
  fi
  VER="${TAG#v}"
  ASSET="sweep_${VER}_linux_${ARCH}.tar.gz"
  BASE="https://github.com/$REPO/releases/download/$TAG"

  TMP=$(mktemp -d)
  trap 'rm -rf "$TMP"' EXIT INT TERM

  echo "Downloading sweep $TAG ($ARCH)..."
  curl -fsSL -o "$TMP/$ASSET" "$BASE/$ASSET" || die "download failed: $BASE/$ASSET (does release $TAG exist?)"
  curl -fsSL -o "$TMP/checksums.txt" "$BASE/checksums.txt" || die "download failed: $BASE/checksums.txt"

  # checksums.txt comes from the same release: it catches corruption, not a
  # tampered release.
  echo "Verifying SHA-256 checksum..."
  grep "  $ASSET\$" "$TMP/checksums.txt" > "$TMP/want.txt" || die "$ASSET is not listed in checksums.txt"
  ( cd "$TMP" && sha256sum -c want.txt >/dev/null ) || die "checksum mismatch for $ASSET; aborting"

  tar -xzf "$TMP/$ASSET" -C "$TMP" sweep
  mkdir -p "$BINDIR"
  install -m 755 "$TMP/sweep" "$BINDIR/sweep"
  echo "Installed $BINDIR/sweep ($("$BINDIR/sweep" version))"

  case ":$PATH:" in
    *":$BINDIR:"*) ;;
    *) echo "Note: $BINDIR is not in your PATH." ;;
  esac
  echo "Next steps:"
  echo "  sweep doctor"
  echo "  sweep guard install --dry-run   # review, then run without --dry-run"
}

main "$@"
