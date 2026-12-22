#!/usr/bin/env bash
set -euo pipefail
CDPATH=""

# Install the root PhoneMon Linux daemon, CLI, systemd service, and GNOME/KDE bridges.
# Target: Debian testing and other modern systemd Linux distributions.

ROOT_DIR="$(cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_BIN_DIR="${PHONEMON_LINUX_BIN_DIR:-/usr/local/bin}"

if [[ "$(id -u)" -ne 0 ]]; then
  echo "Error: Run install-linux.sh as root (for example: sudo ./install-linux.sh)." >&2
  exit 1
fi

for cmd in go systemctl; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "Error: Required command '$cmd' is not installed." >&2
    exit 1
  fi
done

install -d -m 0755 -- "$INSTALL_BIN_DIR"

for bin in phonemon-agentd phonemonctl; do
  target="$INSTALL_BIN_DIR/$bin"
  if [[ -L "$target" || -d "$target" ]]; then
    echo "Error: Target path '$target' is a symlink or directory." >&2
    exit 1
  fi
done

STAGE_DIR="$(mktemp -d "$INSTALL_BIN_DIR/.phonemon-stage.XXXXXX")"
cleanup() {
  rm -rf -- "$STAGE_DIR"
}
trap cleanup EXIT INT TERM HUP

echo "Running desktop Go tests (-race)..."
(
  cd -- "$ROOT_DIR/desktop"
  go test -race -count=1 ./...
)

compute_build_version() {
  local ts commit
  ts="$(date -u +%Y.%m.%d_%H%M)"
  if command -v git >/dev/null 2>&1; then
    commit="$(git -C "$ROOT_DIR" rev-parse --short=7 HEAD 2>/dev/null || true)"
    if [[ "$commit" =~ ^[0-9a-fA-F]+$ ]]; then
      echo "${ts}-${commit,,}"
      return
    fi
  fi
  echo "${ts}"
}

BUILD_VERSION="${PHONEMON_VERSION:-$(compute_build_version)}"

echo "Building phonemon-agentd and phonemonctl (${BUILD_VERSION})..."
(
  cd -- "$ROOT_DIR/desktop"
  CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${BUILD_VERSION}" -o "$STAGE_DIR/phonemon-agentd" ./cmd/phonemon-agentd
  CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${BUILD_VERSION}" -o "$STAGE_DIR/phonemonctl" ./cmd/phonemonctl
)
chmod 0755 -- "$STAGE_DIR/phonemon-agentd" "$STAGE_DIR/phonemonctl"

mv -fT -- "$STAGE_DIR/phonemon-agentd" "$INSTALL_BIN_DIR/phonemon-agentd"
mv -fT -- "$STAGE_DIR/phonemonctl" "$INSTALL_BIN_DIR/phonemonctl"

install -d -m 0700 -o root -g root /etc/phonemon /var/lib/phonemon

echo "Installing GNOME Shell extension, dconf locks, KDE Plasma 6 KWin script, and systemd unit..."
"$INSTALL_BIN_DIR/phonemonctl" install-bridges -root /

systemctl daemon-reload

echo ""
echo "PhoneMon Linux binaries and desktop bridges are installed."
echo "Next steps:"
echo "  1. Pair each monitored child account as root (never add parent/admin accounts):"
echo "     sudo phonemonctl pair -user <child> -device-id <host-child> -label '<Device Name>' -url 'https://<host>/ingest/v1' -token '<manual-token>' -cert-pem /etc/phonemon/client.crt -key-pem /etc/phonemon/client.key"
echo "  2. Enable and start the daemon:"
echo "     sudo systemctl enable --now phonemon-agentd.service"
