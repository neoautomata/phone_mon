#!/usr/bin/env bash
set -euo pipefail
CDPATH=""

# Idempotent root installer for the PhoneMon Linux daemon, CLI, systemd service, and desktop bridges.
# Re-run safely on paired hosts. The script keeps /etc/phonemon and /var/lib/phonemon.
# It replaces binaries atomically and restarts phonemon-agentd.service.
# Target: Debian testing and other modern systemd Linux distributions.

ROOT_DIR="$(cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NO_PROMPT=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --no-prompt)
      NO_PROMPT=1
      ;;
    -h|--help)
      echo "Usage: sudo ./install-linux.sh [--no-prompt]"
      exit 0
      ;;
    *)
      echo "Error: Unknown option '$1'." >&2
      echo "Usage: sudo ./install-linux.sh [--no-prompt]" >&2
      exit 2
      ;;
  esac
  shift
done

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

trim_ws() {
  local s="$1"
  s="${s#"${s%%[![:space:]]*}"}"
  s="${s%"${s##*[![:space:]]}"}"
  printf '%s' "$s"
}

read_existing_config_field() {
  local field="$1"
  local cfg_path="/etc/phonemon/config.json"
  if [[ ! -f "$cfg_path" ]] || ! command -v python3 >/dev/null 2>&1; then
    return 0
  fi
  python3 - "$cfg_path" "$field" 2>/dev/null <<'PY' || true
import json
import sys

try:
    with open(sys.argv[1], "r", encoding="utf-8") as fh:
        data = json.load(fh)
    val = data.get(sys.argv[2], "")
    if isinstance(val, str):
        sys.stdout.write(val)
except Exception:
    pass
PY
}

prompt_pair_or_exit() {
  local paired_count="$1"
  local prompt_msg reply lower
  if [[ "$paired_count" -eq 0 ]]; then
    prompt_msg="Pair a child account now? [p] Pair / [e] Exit [e]: "
  else
    prompt_msg="Pair another child account? [p] Pair another / [e] Exit [e]: "
  fi

  while true; do
    if ! IFS= read -r -p "$prompt_msg" reply; then
      echo ""
      return 1
    fi
    reply="$(trim_ws "$reply")"
    lower="$(printf '%s' "$reply" | tr '[:upper:]' '[:lower:]')"
    case "$lower" in
      p|pair|y|yes)
        return 0
        ;;
      ""|e|exit|n|no)
        return 1
        ;;
      *)
        echo "Enter 'p' to pair or 'e' to exit."
        ;;
    esac
  done
}

prompt_value() {
  local prompt_text="$1"
  local default_val="$2"
  local reply
  if [[ -n "$default_val" ]]; then
    if ! IFS= read -r -p "${prompt_text} [${default_val}]: " reply; then
      echo "" >&2
      return 1
    fi
  else
    if ! IFS= read -r -p "${prompt_text}: " reply; then
      echo "" >&2
      return 1
    fi
  fi
  reply="$(trim_ws "$reply")"
  if [[ -z "$reply" ]]; then
    reply="$default_val"
  fi
  printf '%s' "$reply"
}

run_interactive_pairing() {
  local short_host last_url last_cert last_key last_ca
  local pair_user default_device_id pair_device_id default_label pair_label
  local pair_url pair_token pair_cert pair_key pair_ca ca_prompt
  local -a pair_args

  short_host="$(hostname -s 2>/dev/null || hostname 2>/dev/null || echo linux)"
  short_host="${short_host%%.*}"
  if [[ -z "$short_host" ]]; then
    short_host="linux"
  fi

  last_url="$(read_existing_config_field ingest_url)"
  last_cert="$(read_existing_config_field client_cert_pem)"
  last_key="$(read_existing_config_field client_key_pem)"
  last_ca="$(read_existing_config_field custom_ca_pem)"

  if [[ -z "$last_cert" ]]; then
    last_cert="/etc/phonemon/client.crt"
  fi
  if [[ -z "$last_key" ]]; then
    last_key="/etc/phonemon/client.key"
  fi
  if [[ -z "$last_ca" && -f /etc/phonemon/ca.crt ]]; then
    last_ca="/etc/phonemon/ca.crt"
  fi

  while prompt_pair_or_exit "$PAIRED_COUNT"; do
    echo ""
    echo "Pair a child account (never add root or admin accounts):"

    if ! pair_user="$(prompt_value "Child Linux username" "")"; then
      break
    fi
    if [[ -z "$pair_user" ]]; then
      echo "Canceled: Child Linux username must not be empty."
      continue
    fi

    default_device_id="$(printf '%s-linux-%s' "$short_host" "$pair_user" | tr -c 'a-zA-Z0-9._-' '-' | cut -c1-64)"
    if ! pair_device_id="$(prompt_value "Device ID" "$default_device_id")"; then
      break
    fi
    if [[ -z "$pair_device_id" ]]; then
      echo "Canceled: Device ID must not be empty."
      continue
    fi

    default_label="${pair_user} Linux PC"
    if ! pair_label="$(prompt_value "Device label" "$default_label")"; then
      break
    fi

    if [[ -n "$last_url" ]]; then
      if ! pair_url="$(prompt_value "Ingest URL" "$last_url")"; then
        break
      fi
    else
      if ! pair_url="$(prompt_value "Ingest URL (for example https://pm.example.com/ingest/v1)" "")"; then
        break
      fi
    fi
    if [[ -z "$pair_url" ]]; then
      echo "Canceled: Ingest URL must not be empty."
      continue
    fi

    if ! pair_token="$(prompt_value "One-time pairing token" "")"; then
      break
    fi
    if [[ -z "$pair_token" ]]; then
      echo "Canceled: One-time pairing token must not be empty."
      continue
    fi

    if ! pair_cert="$(prompt_value "Client certificate PEM path" "$last_cert")"; then
      break
    fi
    if [[ -z "$pair_cert" ]]; then
      echo "Canceled: Client certificate PEM path must not be empty."
      continue
    fi

    if ! pair_key="$(prompt_value "Client private key PEM path" "$last_key")"; then
      break
    fi
    if [[ -z "$pair_key" ]]; then
      echo "Canceled: Client private key PEM path must not be empty."
      continue
    fi

    if [[ -n "$last_ca" ]]; then
      ca_prompt="Custom server CA PEM path (enter '-' to clear)"
    else
      ca_prompt="Custom server CA PEM path (optional, press Enter to skip)"
    fi
    if ! pair_ca="$(prompt_value "$ca_prompt" "$last_ca")"; then
      break
    fi
    if [[ "$pair_ca" == "-" ]]; then
      pair_ca=""
    fi

    pair_args=(
      pair
      -user "$pair_user"
      -device-id "$pair_device_id"
      -label "$pair_label"
      -url "$pair_url"
      -token "$pair_token"
      -cert-pem "$pair_cert"
      -key-pem "$pair_key"
    )
    if [[ -n "$pair_ca" ]]; then
      pair_args+=(-ca-pem "$pair_ca")
    fi

    if "$INSTALL_BIN_DIR/phonemonctl" "${pair_args[@]}"; then
      PAIRED_COUNT=$((PAIRED_COUNT + 1))
      last_url="$pair_url"
      last_cert="$pair_cert"
      last_key="$pair_key"
      last_ca="$pair_ca"
      echo ""
    else
      echo "Pairing failed. Check the values above and try again." >&2
      echo ""
    fi
  done
}

echo ""
echo "Installed PhoneMon Linux binaries and desktop bridges."
if [[ -f /etc/phonemon/config.json ]]; then
  echo "Existing pairing configuration preserved (/etc/phonemon/config.json)."
fi

PAIRED_COUNT=0
if [[ "$NO_PROMPT" -eq 0 ]] && { [[ -t 0 ]] || [[ "${PHONEMON_FORCE_PROMPT:-0}" == "1" ]]; }; then
  echo ""
  run_interactive_pairing
fi

if [[ "$PAIRED_COUNT" -gt 0 ]]; then
  if systemctl is-active --quiet phonemon-agentd.service; then
    echo "Restarting phonemon-agentd.service to load the updated pairing configuration..."
    systemctl restart phonemon-agentd.service
  else
    echo "Enabling and starting phonemon-agentd.service..."
    systemctl enable --now phonemon-agentd.service
  fi
  echo "Paired ${PAIRED_COUNT} child account(s). Check status with: sudo systemctl status phonemon-agentd.service"
elif [[ -f /etc/phonemon/config.json ]]; then
  echo "Check status with: sudo systemctl status phonemon-agentd.service"
else
  echo "Next steps:"
  echo "  1. Pair each monitored child account as root (never add parent/admin accounts):"
  echo "     sudo phonemonctl pair -user <child> -device-id <host-child> -label '<Device Name>' -url 'https://<host>/ingest/v1' -token '<manual-token>' -cert-pem /etc/phonemon/client.crt -key-pem /etc/phonemon/client.key"
  echo "  2. Enable and start the daemon:"
  echo "     sudo systemctl enable --now phonemon-agentd.service"
fi
