#!/usr/bin/env bash
set -euo pipefail
CDPATH=""

# Idempotent root installer for the PhoneMon Linux daemon, CLI, systemd service, and desktop bridges.
# Re-run safely on paired hosts. The script keeps /etc/phonemon and /var/lib/phonemon.
# It replaces binaries atomically and restarts phonemon-agentd.service.
# Target: Debian testing and other modern systemd Linux distributions.

ROOT_DIR="$(cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_BIN_DIR="${PHONEMON_LINUX_BIN_DIR:-/usr/local/bin}"
if [[ "$INSTALL_BIN_DIR" != /* ]]; then
  echo "Error: PHONEMON_LINUX_BIN_DIR must be an absolute path." >&2
  exit 2
fi
while [[ "$INSTALL_BIN_DIR" != "/" && "$INSTALL_BIN_DIR" == */ ]]; do
  INSTALL_BIN_DIR="${INSTALL_BIN_DIR%/}"
done

check_symlink_ancestors() {
  local p="$1"
  local parent=""
  while [[ -n "$p" && "$p" != "/" ]]; do
    if [[ -L "$p" ]]; then
      echo "Error: Install path '$p' must not be a symlink." >&2
      exit 1
    fi
    parent="$(dirname -- "$p")"
    if [[ "$parent" == "$p" ]]; then
      break
    fi
    p="$parent"
  done
}

check_symlink_ancestors "$INSTALL_BIN_DIR"

if [[ "$(id -u)" -ne 0 ]]; then
  echo "Error: Run install-linux.sh as root (for example: sudo ./install-linux.sh)." >&2
  exit 1
fi

if ! command -v systemctl >/dev/null 2>&1; then
  echo "Error: Install 'systemctl' before running this script." >&2
  exit 1
fi

PREBUILT_AGENT="$ROOT_DIR/phonemon-agentd"
PREBUILT_CTL="$ROOT_DIR/phonemonctl"
USE_PREBUILT=0
if [[ -f "$PREBUILT_AGENT" && -f "$PREBUILT_CTL" ]]; then
  if [[ -L "$PREBUILT_AGENT" || -L "$PREBUILT_CTL" ]]; then
    echo "Error: Pre-compiled binaries in '$ROOT_DIR' must not be symlinks." >&2
    exit 1
  fi
  USE_PREBUILT=1
else
  if ! command -v go >/dev/null 2>&1; then
    echo "Error: Install 'go' or place pre-compiled binaries in '$ROOT_DIR'." >&2
    exit 1
  fi
fi

install -d -m 0755 -- "$INSTALL_BIN_DIR"

for bin in phonemon-agentd phonemonctl; do
  target="$INSTALL_BIN_DIR/$bin"
  if [[ -L "$target" || -d "$target" ]]; then
    echo "Error: Target path '$target' is a symlink or directory." >&2
    exit 1
  fi
done

STAGE_DIR="$(mktemp -d "$INSTALL_BIN_DIR/.phonemon-stage.XXXXXX")"
GO_CACHE_TMP=""
cleanup() {
  rm -rf -- "$STAGE_DIR"
  if [[ -n "$GO_CACHE_TMP" ]]; then
    chmod -R u+w -- "$GO_CACHE_TMP" 2>/dev/null || true
    rm -rf -- "$GO_CACHE_TMP"
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

if [[ "$USE_PREBUILT" -eq 1 ]]; then
  echo "Using pre-compiled phonemon-agentd and phonemonctl from $ROOT_DIR..."
  cp -- "$PREBUILT_AGENT" "$STAGE_DIR/phonemon-agentd"
  cp -- "$PREBUILT_CTL" "$STAGE_DIR/phonemonctl"
else
  # Isolate Go caches when running as root with a non-root HOME so sudo leaves no root-owned cache files.
  if [[ -n "${HOME:-}" && -e "$HOME" && "$(stat -c '%u' "$HOME")" -ne 0 ]]; then
    GO_CACHE_TMP="$(mktemp -d /tmp/phonemon-gocache.XXXXXX)"
    if [[ -z "${GOCACHE:-}" || "$GOCACHE" == "$HOME"* ]]; then
      export GOCACHE="$GO_CACHE_TMP/go-build"
    fi
    if [[ -z "${GOMODCACHE:-}" || "$GOMODCACHE" == "$HOME"* ]]; then
      export GOMODCACHE="$GO_CACHE_TMP/pkg-mod"
    fi
  fi

  echo "Running desktop Go tests (-race)..."
  (
    cd -- "$ROOT_DIR/desktop"
    go test -race -count=1 ./...
  )

  compute_build_version() {
    local ts commit line
    if command -v git >/dev/null 2>&1; then
      line="$(TZ=UTC0 git -C "$ROOT_DIR" log -1 --format='%cd %h' --date='format-local:%Y.%m.%d_%H%M' -- \
        desktop/go.mod desktop/go.sum desktop/cmd/phonemon-agentd desktop/cmd/phonemonctl \
        desktop/internal/clock desktop/internal/config desktop/internal/crypto desktop/internal/linux \
        desktop/internal/localui desktop/internal/runner desktop/internal/store desktop/internal/syncclient \
        desktop/internal/tracker desktop/internal/updater desktop/internal/version desktop/internal/wire \
        install-linux.sh 2>/dev/null || true)"
      if [[ "$line" =~ ^([0-9]{4}\.[0-9]{2}\.[0-9]{2}_[0-9]{4})[[:space:]]+([0-9a-fA-F]+)$ ]]; then
        ts="${BASH_REMATCH[1]}"
        commit="${BASH_REMATCH[2]:0:7}"
        commit="$(printf '%s' "$commit" | tr '[:upper:]' '[:lower:]')"
        echo "${ts}-${commit}"
        return
      fi
    fi
    date -u +%Y.%m.%d_%H%M
  }

  BUILD_VERSION="${PHONEMON_VERSION:-$(compute_build_version)}"

  if [[ ! "$BUILD_VERSION" =~ ^[0-9A-Za-z._-]+$ ]]; then
    echo "Error: BUILD_VERSION must match ^[0-9A-Za-z._-]+$." >&2
    exit 2
  fi

  echo "Building phonemon-agentd and phonemonctl (${BUILD_VERSION})..."
  (
    cd -- "$ROOT_DIR/desktop"
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${BUILD_VERSION}" -o "$STAGE_DIR/phonemon-agentd" ./cmd/phonemon-agentd
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${BUILD_VERSION}" -o "$STAGE_DIR/phonemonctl" ./cmd/phonemonctl
  )
fi
chown root:root -- "$STAGE_DIR/phonemon-agentd" "$STAGE_DIR/phonemonctl"
chmod 0755 -- "$STAGE_DIR/phonemon-agentd" "$STAGE_DIR/phonemonctl"

check_symlink_ancestors "$INSTALL_BIN_DIR"
for bin in phonemon-agentd phonemonctl; do
  target="$INSTALL_BIN_DIR/$bin"
  if [[ -L "$target" || -d "$target" ]]; then
    echo "Error: Target path '$target' is a symlink or directory." >&2
    exit 1
  fi
done

mv -fT -- "$STAGE_DIR/phonemon-agentd" "$INSTALL_BIN_DIR/phonemon-agentd"
mv -fT -- "$STAGE_DIR/phonemonctl" "$INSTALL_BIN_DIR/phonemonctl"

install -d -m 0700 -o root -g root /etc/phonemon /var/lib/phonemon

echo "Installing GNOME Shell extension, dconf locks, KDE Plasma 6 KWin script, and systemd unit..."
"$INSTALL_BIN_DIR/phonemonctl" install-bridges -root /

systemctl daemon-reload

if systemctl is-active --quiet phonemon-agentd.service; then
  echo "Restarting running phonemon-agentd.service..."
  systemctl restart phonemon-agentd.service
elif [[ -f /etc/phonemon/config.json ]]; then
  echo "Found /etc/phonemon/config.json. Enabling and starting phonemon-agentd.service..."
  systemctl enable --now phonemon-agentd.service
fi

echo ""
echo "Installed PhoneMon Linux binaries and desktop bridges."
if [[ -f /etc/phonemon/config.json ]]; then
  echo "Existing pairing configuration preserved (/etc/phonemon/config.json)."
  echo "Check status with: sudo systemctl status phonemon-agentd.service"
else
  echo "Next steps:"
  echo "  1. Pair each monitored child account as root (never add parent/admin accounts):"
  echo "     sudo phonemonctl pair -user <child> -device-id <host-child> -label '<Device Name>' -url 'https://<host>/ingest/v1' -token '<manual-token>' -cert-pem /etc/phonemon/client.crt -key-pem /etc/phonemon/client.key"
  echo "  2. Enable and start the daemon:"
  echo "     sudo systemctl enable --now phonemon-agentd.service"
fi
