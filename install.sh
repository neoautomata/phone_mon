#!/usr/bin/env bash
set -euo pipefail
CDPATH=""

# Idempotent installer for the PhoneMon Go server binary.
# Safe to re-run for upgrades: runs Go tests and replaces the binary atomically.

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_DIR="${PHONEMON_INSTALL_DIR-$HOME/.local/bin}"

if [[ -z "$INSTALL_DIR" ]]; then
  echo "Error: Set a non-empty PHONEMON_INSTALL_DIR." >&2
  exit 2
fi

while [[ "$INSTALL_DIR" != "/" && "$INSTALL_DIR" == */ ]]; do
  INSTALL_DIR="${INSTALL_DIR%/}"
done

BIN_PATH="${INSTALL_DIR%/}/phonemon-server"

if ! command -v go >/dev/null 2>&1; then
  echo "Error: Install Go 1.26 or newer before running this script." >&2
  exit 1
fi

GO_VER_RAW="$(go env GOVERSION 2>/dev/null || go version | awk '{print $3}')"
if [[ "$GO_VER_RAW" =~ ^go([0-9]+)\.([0-9]+) ]]; then
  GO_MAJOR="${BASH_REMATCH[1]}"
  GO_MINOR="${BASH_REMATCH[2]}"
  if (( GO_MAJOR < 1 || (GO_MAJOR == 1 && GO_MINOR < 26) )); then
    echo "Error: Install Go 1.26 or newer (found $GO_VER_RAW)." >&2
    exit 1
  fi
else
  echo "Error: Cannot parse Go version from '$GO_VER_RAW'." >&2
  exit 1
fi

check_bin_path() {
  if [[ -L "$1" ]]; then
    echo "Error: Target path must not be a symlink: $1." >&2
    exit 1
  fi
  if [[ -d "$1" ]]; then
    echo "Error: Target path must not be a directory: $1." >&2
    exit 1
  fi
}

check_dir_ancestors() {
  local cur="$1"
  local parent=""
  while true; do
    if [[ -L "$cur" ]]; then
      echo "Error: Install path component must not be a symlink: $cur." >&2
      exit 1
    fi
    if [[ -e "$cur" && ! -d "$cur" ]]; then
      echo "Error: Install path component is not a directory: $cur." >&2
      exit 1
    fi
    parent="$(dirname -- "$cur")"
    if [[ "$parent" == "$cur" ]]; then
      break
    fi
    cur="$parent"
  done
}

check_dir_ancestors "$INSTALL_DIR"
check_bin_path "$BIN_PATH"

echo "Running Go tests..."
(
  cd -- "$ROOT_DIR/server"
  go test ./...
)

mkdir -p -- "$INSTALL_DIR"
INSTALL_DIR="$(cd -- "$INSTALL_DIR" && pwd -P)"
BIN_PATH="${INSTALL_DIR%/}/phonemon-server"
check_bin_path "$BIN_PATH"

TMP_BIN=""
cleanup() {
  rm -f -- "${TMP_BIN:-}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

TMP_BIN="$(mktemp "${INSTALL_DIR%/}/.phonemon-server.XXXXXX")"

compute_build_version() {
  local ts commit line
  if command -v git >/dev/null 2>&1; then
    line="$(TZ=UTC0 git -C "$ROOT_DIR" log -1 --format='%cd %h' --date='format-local:%Y.%m.%d_%H%M' -- server 2>/dev/null || true)"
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

echo "Building PhoneMon server binary (${BUILD_VERSION})..."
(
  cd -- "$ROOT_DIR/server"
  CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X phone_mon/server/internal/version.Version=${BUILD_VERSION}" -o "$TMP_BIN" ./cmd/phonemon-server
)

chmod 755 "$TMP_BIN"
mv -fT -- "$TMP_BIN" "$BIN_PATH"
TMP_BIN=""

echo "Installed: $BIN_PATH"
echo "Run with (requires X-Client-Cert-CN header by default):"
echo "  $BIN_PATH -listen 127.0.0.1:8080 -db /var/lib/phonemon/phonemon.db -ingest-prefix /ingest/v1"
