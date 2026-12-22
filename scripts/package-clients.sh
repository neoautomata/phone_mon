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
#   PHONEMON_VERSION           Override embedded build version (default: UTC timestamp + git short hash).
#   PHONEMON_WIN_HELPER_AMD64  Path to pre-built windows-amd64 phonemon-session-helper.exe.
#   PHONEMON_WIN_HELPER_ARM64  Path to pre-built windows-arm64 phonemon-session-helper.exe.

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="${1:-${PHONEMON_UPDATES_DIR:-$ROOT_DIR/dist/updates}}"

for cmd in go tar sha256sum python3; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "Error: Required command '$cmd' is not installed." >&2
    exit 1
  fi
done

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
WORK_DIR="$(mktemp -d)"
cleanup() {
  rm -rf -- "$WORK_DIR"
}
trap cleanup EXIT INT TERM HUP

file_sha256() {
  sha256sum "$1" | awk '{print $1}'
}

package_linux() {
  local arch="$1"
  local target="linux-${arch}"
  local target_dir="${OUT_DIR}/${target}"
  local stage_dir="${WORK_DIR}/${target}"
  local bundle_name="phonemon-${target}-${BUILD_VERSION}.tar.gz"

  mkdir -p -- "$target_dir" "$stage_dir"

  echo "Building ${target} (${BUILD_VERSION})..."
  (
    cd -- "$ROOT_DIR/desktop"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
      -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${BUILD_VERSION}" \
      -o "${target_dir}/phonemon-agentd" ./cmd/phonemon-agentd
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
      -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${BUILD_VERSION}" \
      -o "${target_dir}/phonemonctl" ./cmd/phonemonctl
  )
  chmod 0755 -- "${target_dir}/phonemon-agentd" "${target_dir}/phonemonctl"

  cp -- "${target_dir}/phonemon-agentd" "${target_dir}/phonemonctl" "${ROOT_DIR}/install-linux.sh" "$stage_dir/"
  chmod 0755 -- "${stage_dir}/install-linux.sh"
  tar -czf "${target_dir}/${bundle_name}" -C "$stage_dir" phonemon-agentd phonemonctl install-linux.sh

  local agent_sha ctl_sha bundle_sha
  agent_sha="$(file_sha256 "${target_dir}/phonemon-agentd")"
  ctl_sha="$(file_sha256 "${target_dir}/phonemonctl")"
  bundle_sha="$(file_sha256 "${target_dir}/${bundle_name}")"

  cat > "${target_dir}/latest.json" <<EOF
{
  "version": "${BUILD_VERSION}",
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
}

resolve_win_helper() {
  local arch="$1"
  local rust_target="$2"
  local prebuilt_env="$3"
  local out_path="$4"

  if [[ -n "$prebuilt_env" && -f "$prebuilt_env" ]]; then
    cp -- "$prebuilt_env" "$out_path"
    return 0
  fi
  if command -v cargo >/dev/null 2>&1 && command -v rustup >/dev/null 2>&1; then
    if rustup target list --installed 2>/dev/null | grep -qx "$rust_target"; then
      echo "Building phonemon-session-helper.exe (${BUILD_VERSION}, ${rust_target})..."
      (
        cd -- "$ROOT_DIR/windows/session-helper"
        PHONEMON_VERSION="$BUILD_VERSION" cargo build --release --target "$rust_target"
      )
      cp -- "$ROOT_DIR/windows/session-helper/target/${rust_target}/release/phonemon-session-helper.exe" "$out_path"
      return 0
    fi
  fi
  return 1
}

package_windows() {
  local arch="$1"
  local rust_target="$2"
  local prebuilt_env="$3"
  local target="windows-${arch}"
  local target_dir="${OUT_DIR}/${target}"
  local stage_dir="${WORK_DIR}/${target}"
  local bundle_name="phonemon-${target}-${BUILD_VERSION}.zip"

  mkdir -p -- "$target_dir" "$stage_dir"

  echo "Building ${target} (${BUILD_VERSION})..."
  (
    cd -- "$ROOT_DIR/desktop"
    CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -trimpath \
      -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=${BUILD_VERSION}" \
      -o "${target_dir}/phonemon-winservice.exe" ./cmd/phonemon-winservice
  )

  local has_helper=0
  if resolve_win_helper "$arch" "$rust_target" "$prebuilt_env" "${target_dir}/phonemon-session-helper.exe"; then
    has_helper=1
  else
    echo "Warning: Skipping phonemon-session-helper.exe for ${target} (no Rust target ${rust_target} or prebuilt helper)." >&2
  fi

  cp -- "${target_dir}/phonemon-winservice.exe" "${ROOT_DIR}/windows/install-windows.ps1" "$stage_dir/"
  if [[ "$has_helper" -eq 1 ]]; then
    cp -- "${target_dir}/phonemon-session-helper.exe" "$stage_dir/"
  fi

  python3 - "$stage_dir" "${target_dir}/${bundle_name}" <<'PY'
import os
import sys
import zipfile

stage_dir, zip_path = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(zip_path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
    for name in sorted(os.listdir(stage_dir)):
        zf.write(os.path.join(stage_dir, name), arcname=name)
PY

  local svc_sha bundle_sha
  svc_sha="$(file_sha256 "${target_dir}/phonemon-winservice.exe")"
  bundle_sha="$(file_sha256 "${target_dir}/${bundle_name}")"

  if [[ "$has_helper" -eq 1 ]]; then
    local helper_sha
    helper_sha="$(file_sha256 "${target_dir}/phonemon-session-helper.exe")"
    cat > "${target_dir}/latest.json" <<EOF
{
  "version": "${BUILD_VERSION}",
  "target": "${target}",
  "artifacts": [
    {
      "name": "phonemon-winservice.exe",
      "filename": "phonemon-winservice.exe",
      "sha256": "${svc_sha}"
    },
    {
      "name": "phonemon-session-helper.exe",
      "filename": "phonemon-session-helper.exe",
      "sha256": "${helper_sha}"
    }
  ],
  "bundle": {
    "filename": "${bundle_name}",
    "sha256": "${bundle_sha}"
  }
}
EOF
  else
    cat > "${target_dir}/latest.json" <<EOF
{
  "version": "${BUILD_VERSION}",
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
  fi
}

package_linux amd64
package_linux arm64
package_windows amd64 x86_64-pc-windows-gnu "${PHONEMON_WIN_HELPER_AMD64:-}"
package_windows arm64 aarch64-pc-windows-gnullvm "${PHONEMON_WIN_HELPER_ARM64:-}"

echo "Packaged client releases (${BUILD_VERSION}) in ${OUT_DIR}"
