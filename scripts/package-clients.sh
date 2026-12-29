#!/usr/bin/env bash
set -euo pipefail
CDPATH=""

# Build and package per-architecture Linux (.tar.gz) and Windows (.zip) client bundles
# and -updates-dir manifests (latest.json) with SHA-256 checksums.
#
# Usage:
#   ./scripts/package-clients.sh [OUTPUT_DIR]
#
# Optional environment variables:
#   PHONEMON_VERSION  Override embedded build version (default: UTC timestamp + git short hash).

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="${1:-${PHONEMON_UPDATES_DIR:-$ROOT_DIR/dist/updates}}"

for cmd in go tar sha256sum python3; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "Error: Required command '$cmd' is not installed." >&2
    exit 1
  fi
done

compute_subtree_version() {
  local ts commit line
  if command -v git >/dev/null 2>&1; then
    line="$(TZ=UTC0 git -C "$ROOT_DIR" log -1 --format='%cd %h' --date='format-local:%Y.%m.%d_%H%M' -- "$@" 2>/dev/null || true)"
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

LINUX_VERSION="${PHONEMON_VERSION:-$(compute_subtree_version \
  desktop/go.mod desktop/go.sum desktop/cmd/phonemon-agentd desktop/cmd/phonemonctl \
  desktop/internal/clock desktop/internal/config desktop/internal/crypto desktop/internal/linux \
  desktop/internal/localui desktop/internal/runner desktop/internal/store desktop/internal/syncclient \
  desktop/internal/tracker desktop/internal/updater desktop/internal/version desktop/internal/wire \
  install-linux.sh)}"
WINDOWS_VERSION="${PHONEMON_VERSION:-$(compute_subtree_version \
  desktop/go.mod desktop/go.sum desktop/cmd/phonemon-winservice \
  desktop/internal/clock desktop/internal/config desktop/internal/crypto desktop/internal/win \
  desktop/internal/localui desktop/internal/runner desktop/internal/store desktop/internal/syncclient \
  desktop/internal/tracker desktop/internal/updater desktop/internal/version desktop/internal/wire \
  windows/install-windows.ps1)}"

for ver in "$LINUX_VERSION" "$WINDOWS_VERSION"; do
  if [[ ! "$ver" =~ ^[a-zA-Z0-9._-]+$ ]]; then
    echo "Error: Build version '${ver}' must match ^[a-zA-Z0-9._-]+$." >&2
    exit 1
  fi
done
WORK_DIR="$(mktemp -d)"
TMP_DIRS=()
cleanup() {
  rm -rf -- "$WORK_DIR"
  for d in "${TMP_DIRS[@]+"${TMP_DIRS[@]}"}"; do
    rm -rf -- "$d"
  done
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

file_sha256() {
  sha256sum "$1" | awk '{print $1}'
}

package_linux() {
  local arch="$1"
  local target="linux-${arch}"
  local target_dir="${OUT_DIR}/${target}"
  local stage_dir="${WORK_DIR}/${target}"
  local bundle_name="phonemon-${target}-${LINUX_VERSION}.tar.gz"
  local tmp_dir

  mkdir -p -- "$target_dir" "$stage_dir"
  tmp_dir="$(mktemp -d "${target_dir}/.tmp-package-XXXXXX")"
  TMP_DIRS+=("$tmp_dir")

  echo "Building ${target} (${LINUX_VERSION})..."
  (
    cd -- "$ROOT_DIR/desktop"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
      -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${LINUX_VERSION}" \
      -o "${tmp_dir}/phonemon-agentd" ./cmd/phonemon-agentd
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
      -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${LINUX_VERSION}" \
      -o "${tmp_dir}/phonemonctl" ./cmd/phonemonctl
  )
  chmod 0755 -- "${tmp_dir}/phonemon-agentd" "${tmp_dir}/phonemonctl"

  cp -- "${tmp_dir}/phonemon-agentd" "${tmp_dir}/phonemonctl" "${ROOT_DIR}/install-linux.sh" "$stage_dir/"
  chmod 0755 -- "${stage_dir}/install-linux.sh"
  tar -czf "${tmp_dir}/${bundle_name}" -C "$stage_dir" phonemon-agentd phonemonctl install-linux.sh
  chmod 0644 -- "${tmp_dir}/${bundle_name}"

  local agent_sha ctl_sha bundle_sha
  agent_sha="$(file_sha256 "${tmp_dir}/phonemon-agentd")"
  ctl_sha="$(file_sha256 "${tmp_dir}/phonemonctl")"
  bundle_sha="$(file_sha256 "${tmp_dir}/${bundle_name}")"

  cat > "${tmp_dir}/latest.json" <<EOF
{
  "version": "${LINUX_VERSION}",
  "target": "${target}",
  "artifacts": [
    {
      "name": "phonemon-agentd",
      "filename": "phonemon-agentd",
      "sha256": "${agent_sha}"
    },
    {
      "name": "phonemonctl",
      "filename": "phonemonctl",
      "sha256": "${ctl_sha}"
    }
  ],
  "bundle": {
    "filename": "${bundle_name}",
    "sha256": "${bundle_sha}"
  }
}
EOF
  chmod 0644 -- "${tmp_dir}/latest.json"

  # Publish binaries and bundle first, then swap latest.json last for atomic updates.
  mv -fT -- "${tmp_dir}/phonemon-agentd" "${target_dir}/phonemon-agentd"
  mv -fT -- "${tmp_dir}/phonemonctl" "${target_dir}/phonemonctl"
  mv -fT -- "${tmp_dir}/${bundle_name}" "${target_dir}/${bundle_name}"
  mv -fT -- "${tmp_dir}/latest.json" "${target_dir}/latest.json"
  rmdir -- "$tmp_dir"
}

package_windows() {
  local arch="$1"
  local target="windows-${arch}"
  local target_dir="${OUT_DIR}/${target}"
  local stage_dir="${WORK_DIR}/${target}"
  local bundle_name="phonemon-${target}-${WINDOWS_VERSION}.zip"
  local tmp_dir

  mkdir -p -- "$target_dir" "$stage_dir"
  tmp_dir="$(mktemp -d "${target_dir}/.tmp-package-XXXXXX")"
  TMP_DIRS+=("$tmp_dir")

  echo "Building ${target} (${WINDOWS_VERSION})..."
  (
    cd -- "$ROOT_DIR/desktop"
    CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -trimpath \
      -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${WINDOWS_VERSION}" \
      -o "${tmp_dir}/phonemon-winservice.exe" ./cmd/phonemon-winservice
  )
  chmod 0644 -- "${tmp_dir}/phonemon-winservice.exe"

  cp -- "${tmp_dir}/phonemon-winservice.exe" "${ROOT_DIR}/windows/install-windows.ps1" "$stage_dir/"

  python3 - "$stage_dir" "${tmp_dir}/${bundle_name}" <<'PY'
import os
import sys
import zipfile

stage_dir, zip_path = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(zip_path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
    for name in sorted(os.listdir(stage_dir)):
        zf.write(os.path.join(stage_dir, name), arcname=name)
PY
  chmod 0644 -- "${tmp_dir}/${bundle_name}"

  local svc_sha bundle_sha
  svc_sha="$(file_sha256 "${tmp_dir}/phonemon-winservice.exe")"
  bundle_sha="$(file_sha256 "${tmp_dir}/${bundle_name}")"

  cat > "${tmp_dir}/latest.json" <<EOF
{
  "version": "${WINDOWS_VERSION}",
  "target": "${target}",
  "artifacts": [
    {
      "name": "phonemon-winservice.exe",
      "filename": "phonemon-winservice.exe",
      "sha256": "${svc_sha}"
    }
  ],
  "bundle": {
    "filename": "${bundle_name}",
    "sha256": "${bundle_sha}"
  }
}
EOF
  chmod 0644 -- "${tmp_dir}/latest.json"

  # Publish binary and bundle first, then swap latest.json last for atomic updates.
  mv -fT -- "${tmp_dir}/phonemon-winservice.exe" "${target_dir}/phonemon-winservice.exe"
  mv -fT -- "${tmp_dir}/${bundle_name}" "${target_dir}/${bundle_name}"
  mv -fT -- "${tmp_dir}/latest.json" "${target_dir}/latest.json"
  rmdir -- "$tmp_dir"
}

package_linux amd64
package_linux arm64
package_windows amd64
package_windows arm64

echo "Packaged client releases (linux=${LINUX_VERSION}, windows=${WINDOWS_VERSION}) in ${OUT_DIR}"
