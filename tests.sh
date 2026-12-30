#!/usr/bin/env bash
set -euo pipefail
CDPATH=""

# Run Go tests with the race detector, web checks, Android unit tests, and server smoke tests.

ROOT_DIR="$(cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

RUN_GO=1
RUN_WINE=1
RUN_WEB=1
RUN_ANDROID=1
RUN_SMOKE=1
GRADLE_NO_DAEMON=0
ONLY_SET=0

if [[ "${CI:-}" == "true" || "${CI:-}" == "1" ]]; then
  GRADLE_NO_DAEMON=1
fi

usage() {
  cat <<'EOF'
Usage: ./tests.sh [options]

Options:
  --skip-go        Skip server and desktop Go tests and builds.
  --skip-wine      Skip Windows Go tests under Wine.
  --skip-web       Skip TypeScript typecheck and Node web tests.
  --skip-android   Skip Android Gradle unit tests.
  --skip-smoke     Skip live server smoke tests.
  --only-go        Run only Go tests and cross-OS builds.
  --only-wine      Run only Windows Go tests under Wine.
  --only-web       Run only TypeScript and Node web tests.
  --only-android   Run only Android Gradle unit tests.
  --only-smoke     Run only live server smoke tests.
  --no-daemon      Pass --no-daemon to Gradle (default when CI=true).
  -h, --help       Show this help text.
EOF
}

enable_only_mode() {
  if [[ "$ONLY_SET" -eq 0 ]]; then
    RUN_GO=0
    RUN_WINE=0
    RUN_WEB=0
    RUN_ANDROID=0
    RUN_SMOKE=0
    ONLY_SET=1
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --skip-go)
      RUN_GO=0
      ;;
    --skip-wine)
      RUN_WINE=0
      ;;
    --skip-web)
      RUN_WEB=0
      ;;
    --skip-android)
      RUN_ANDROID=0
      ;;
    --skip-smoke)
      RUN_SMOKE=0
      ;;
    --only-go)
      enable_only_mode
      RUN_GO=1
      ;;
    --only-wine)
      enable_only_mode
      RUN_WINE=1
      ;;
    --only-web)
      enable_only_mode
      RUN_WEB=1
      ;;
    --only-android)
      enable_only_mode
      RUN_ANDROID=1
      ;;
    --only-smoke)
      enable_only_mode
      RUN_SMOKE=1
      ;;
    --no-daemon)
      GRADLE_NO_DAEMON=1
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Error: Unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
  shift
done

# Route build caches off FUSE/virtiofs onto local storage to avoid slow metadata I/O.
ROOT_FS_TYPE="$(stat -f -c %T -- "$ROOT_DIR" 2>/dev/null || true)"
CACHE_BASE="${XDG_CACHE_HOME:-${HOME:-/tmp}/.cache}"
if [[ "$ROOT_FS_TYPE" == "virtiofs" || "$ROOT_FS_TYPE" == fuse* ]]; then
  LOCAL_TMP_CACHE="${TMPDIR:-/tmp}/phonemon-cache"
  mkdir -p "$CACHE_BASE/go-build" "$LOCAL_TMP_CACHE/android-build" "$LOCAL_TMP_CACHE/gradle-project"
  export GOCACHE="${GOCACHE:-$CACHE_BASE/go-build}"
  export GOMODCACHE="${GOMODCACHE:-${HOME:-/tmp}/go/pkg/mod}"
  export GRADLE_USER_HOME="${GRADLE_USER_HOME:-${HOME:-/tmp}/.gradle}"
  export PHONEMON_ANDROID_BUILD_DIR="${PHONEMON_ANDROID_BUILD_DIR:-$LOCAL_TMP_CACHE/android-build}"
  GRADLE_PROJECT_CACHE_DIR="${PHONEMON_GRADLE_PROJECT_CACHE_DIR:-$LOCAL_TMP_CACHE/gradle-project}"
else
  export GOCACHE="${GOCACHE:-$CACHE_BASE/go-build}"
  GRADLE_PROJECT_CACHE_DIR="${PHONEMON_GRADLE_PROJECT_CACHE_DIR:-}"
fi

if [[ "$RUN_GO" -eq 1 ]]; then
  echo "=== 1. Go unit and mTLS integration tests (-race) ==="
  (
    cd -- "$ROOT_DIR/server"
    go test -race -count=1 -v ./...
  )

  echo "=== 1a. Desktop Go unit tests (-race) and Linux/Windows build checks ==="
  if [[ -d "$ROOT_DIR/desktop" ]]; then
    (
      cd -- "$ROOT_DIR/desktop"
      go test -race -count=1 ./...
      CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /dev/null ./cmd/phonemon-agentd
      CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /dev/null ./cmd/phonemonctl
      CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /dev/null ./cmd/phonemon-agentd
      CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /dev/null ./cmd/phonemonctl
      CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/phonemon-winservice
      CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build -o /dev/null ./cmd/phonemon-winservice
    )
  fi
fi

if [[ "$RUN_WINE" -eq 1 ]]; then
  echo "=== 1w. Windows-native Go tests under Wine ==="
  if [[ -d "$ROOT_DIR/desktop" ]] && command -v wine >/dev/null 2>&1; then
    WINE_VER_MAJOR="$(wine --version 2>/dev/null | sed -n 's/^wine-\([0-9][0-9]*\).*/\1/p' || true)"
    if [[ -n "$WINE_VER_MAJOR" && "$WINE_VER_MAJOR" -ge 9 ]]; then
      WINE_TMP_DIR="$(mktemp -d)"
      WINE_PREFIX_DIR="$WINE_TMP_DIR/prefix"
      mkdir -p "$WINE_PREFIX_DIR"
      (
        trap 'WINEPREFIX="$WINE_PREFIX_DIR" wineserver -k >/dev/null 2>&1 || true; rm -rf -- "$WINE_TMP_DIR"' EXIT
        trap 'exit 130' INT
        trap 'exit 143' TERM
        trap 'exit 129' HUP
        cd -- "$ROOT_DIR/desktop"
        WIN_PKGS=(
          ./internal/win/classify
          ./internal/win/eventlog
          ./internal/win/ipc
          ./internal/win/mediahelper
          ./internal/win/netwatch
          ./internal/win/service
          ./internal/win/sysclock
          ./internal/win/tpm
          ./internal/win/uihelper
        )
        for pkg in "${WIN_PKGS[@]}"; do
          name="${pkg##*/}"
          exe="$WINE_TMP_DIR/${name}.test.exe"
          CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go test -c -o "$exe" "$pkg"
          echo "--- wine $pkg ---"
          WINEDEBUG=-all WINEPREFIX="$WINE_PREFIX_DIR" WINEARCH=win64 WINEDLLOVERRIDES="mscoree,mshtml=" \
            wine "$exe" -test.v -test.count=1
        done
      )
    elif [[ "$ONLY_SET" -eq 1 ]]; then
      echo "Error: Install Wine 9+ to run --only-wine (found: $(wine --version 2>/dev/null || echo unknown))." >&2
      exit 1
    else
      echo "Skipping Wine tests: Wine 9+ is required for Go 1.24+ bcryptprimitives.dll (found: $(wine --version 2>/dev/null || echo unknown))."
    fi
  elif [[ "$ONLY_SET" -eq 1 ]]; then
    echo "Error: Install wine to run --only-wine." >&2
    exit 1
  else
    echo "Skipping Wine tests: wine not found."
  fi
fi

if [[ "$RUN_WEB" -eq 1 ]]; then
  echo "=== 1b. TypeScript dashboard typecheck and generated JS freshness ==="
  if command -v tsc >/dev/null 2>&1; then
    tsc --noEmit -p "$ROOT_DIR/server/internal/web/tsconfig.json"
    WEB_TSC_OUT="$(mktemp -d)"
    (
      trap 'rm -rf -- "$WEB_TSC_OUT"' EXIT
      trap 'exit 130' INT
      trap 'exit 143' TERM
      trap 'exit 129' HUP
      tsc -p "$ROOT_DIR/server/internal/web/tsconfig.json" --outDir "$WEB_TSC_OUT"
      for js_file in app.js helpers.js qr.js; do
        diff -u "$ROOT_DIR/server/internal/web/static/${js_file}" "$WEB_TSC_OUT/${js_file}"
      done
    )
  elif [[ "$ONLY_SET" -eq 1 ]]; then
    echo "Error: Install tsc to run --only-web." >&2
    exit 1
  else
    echo "Skipping TypeScript check: tsc not found."
  fi

  echo "=== 1c. Web helper unit tests ==="
  if command -v node >/dev/null 2>&1; then
    node --test "$ROOT_DIR/server/internal/web/src/web.test.mjs"
  elif [[ "$ONLY_SET" -eq 1 ]]; then
    echo "Error: Install node to run --only-web." >&2
    exit 1
  else
    echo "Skipping web helper tests: node not found."
  fi
fi

if [[ "$RUN_ANDROID" -eq 1 ]]; then
  echo "=== 2. Android unit and mTLS tests ==="
  if [[ -x "$ROOT_DIR/android/gradlew" ]]; then
    (
      cd -- "$ROOT_DIR/android"
      GRADLE_ARGS=(testDebugUnitTest)
      if [[ "$GRADLE_NO_DAEMON" -eq 1 ]]; then
        GRADLE_ARGS+=(--no-daemon)
      fi
      if [[ -n "$GRADLE_PROJECT_CACHE_DIR" ]]; then
        GRADLE_ARGS+=(--project-cache-dir "$GRADLE_PROJECT_CACHE_DIR")
      fi
      # Use a stable default version during unit tests so BuildConfig does not bust Gradle cache every minute.
      PHONEMON_VERSION="${PHONEMON_VERSION:-0.0.0-test}" \
        ANDROID_HOME="${ANDROID_HOME:-/opt/android-sdk}" \
        ./gradlew "${GRADLE_ARGS[@]}"
    )
  elif [[ "$ONLY_SET" -eq 1 ]]; then
    echo "Error: Executable android/gradlew does not exist for --only-android." >&2
    exit 1
  else
    echo "Skipping Android tests: gradlew not found."
  fi
fi

if [[ "$RUN_SMOKE" -eq 0 ]]; then
  echo "ALL SELECTED TESTS PASSED."
  exit 0
fi

echo "=== 3. Live server smoke test ==="
TMP_DIR="$(mktemp -d)"
cleanup() {
  if [[ -n "${SERVER_PID:-}" ]]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  if [[ -n "${SIG_SERVER_PID:-}" ]]; then
    kill "$SIG_SERVER_PID" 2>/dev/null || true
    wait "$SIG_SERVER_PID" 2>/dev/null || true
  fi
  rm -rf -- "$TMP_DIR"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

(
  cd -- "$ROOT_DIR/server"
  CGO_ENABLED=0 go build -o "$TMP_DIR/phonemon-server" ./cmd/phonemon-server
)

VERSION_OUT="$("$TMP_DIR/phonemon-server" -version)"
if [[ ! "$VERSION_OUT" =~ ^[0-9]{4}\.[0-9]{2}\.[0-9]{2}_[0-9]{4}(-[0-9a-f]+)?$ ]]; then
  echo "Error: Unexpected -version output: $VERSION_OUT" >&2
  exit 1
fi

mkdir -p "$TMP_DIR/apks"
printf 'PK\x03\x04smoke-apk-bytes' > "$TMP_DIR/apks/phonemon-2026.12.21_0800-abc1234.apk"

"$TMP_DIR/phonemon-server" \
  -listen 127.0.0.1:18991 \
  -db "$TMP_DIR/test.db" \
  -ingest-prefix /ingest/v1 \
  -apk-dir "$TMP_DIR/apks" \
  -require-cert-header \
  -require-device-sig=false \
  >"$TMP_DIR/server.log" 2>&1 &
SERVER_PID=$!

READY=0
for _ in $(seq 1 30); do
  if curl -fsS http://127.0.0.1:18991/ >/dev/null 2>&1; then
    READY=1
    break
  fi
  sleep 0.2
done

if [[ "$READY" -ne 1 ]]; then
  echo "Error: Server did not become ready in time." >&2
  cat "$TMP_DIR/server.log" >&2 || true
  exit 1
fi

# Check that /api/v1/version returns the server build version.
VERSION_RESP="$(curl -fsS http://127.0.0.1:18991/api/v1/version)"
grep -q "\"version\":\"${VERSION_OUT}\"" <<<"$VERSION_RESP"

# Reject unauthenticated ingest ping (401).
CODE="$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18991/ingest/v1/ping)"
if [[ "$CODE" != "401" ]]; then
  echo "Error: Expected 401 without cert header, got $CODE." >&2
  exit 1
fi

# Check that app update metadata and APK download require cert header and return expected data.
APP_UNAUTH_CODE="$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18991/ingest/v1/app/latest)"
if [[ "$APP_UNAUTH_CODE" != "401" ]]; then
  echo "Error: Expected 401 for unauthenticated /app/latest, got $APP_UNAUTH_CODE." >&2
  exit 1
fi
APP_LATEST_RESP="$(curl -fsS -H 'X-Client-Cert-CN: smoke-phone' http://127.0.0.1:18991/ingest/v1/app/latest)"
grep -q '"version":"2026.12.21_0800-abc1234"' <<<"$APP_LATEST_RESP"
curl -fsS -H 'X-Client-Cert-CN: smoke-phone' -o "$TMP_DIR/downloaded.apk" http://127.0.0.1:18991/ingest/v1/app/download
cmp -s "$TMP_DIR/apks/phonemon-2026.12.21_0800-abc1234.apk" "$TMP_DIR/downloaded.apk"

NOW_MS=$(( $(date +%s) * 1000 ))
BASE_MS=$(( NOW_MS - 300000 ))
PIP_START_MS=$(( BASE_MS + 60000 ))
PIP_END_MS=$(( BASE_MS + 180000 ))
SPOOF_MS=$(( NOW_MS + 60000 ))

# Accept authenticated ingest report (200).
REPORT_PAYLOAD=$(cat <<EOF
{
  "batch_id":"smoke-1",
  "device_id":"smoke-dev",
  "device_label":"Smoke Phone",
  "sent_at_ms":${NOW_MS},
  "app_sessions":[{"id":"a1","package_name":"com.whatsapp","app_label":"WhatsApp","start_ms":${BASE_MS},"end_ms":${NOW_MS},"category":"foreground"}],
  "pip_sessions":[{"id":"p1","pip_package":"com.netflix.mediaclient","pip_app_label":"Netflix","under_package":"com.whatsapp","under_app_label":"WhatsApp","start_ms":${PIP_START_MS},"end_ms":${PIP_END_MS},"source":"accessibility"}],
  "media_sessions":[{"id":"m1","package_name":"com.spotify.music","app_label":"Spotify","start_ms":${BASE_MS},"end_ms":${NOW_MS},"screen_state":"locked","audio_output":"earphones_bt"}],
  "heartbeat":{"timestamp_ms":${NOW_MS},"usage_access_granted":true,"notification_access_granted":true,"accessibility_enabled":true,"battery_opt_ignored":true,"app_version":"2026.12.24_1400-smoke01","android_sdk":35,"device_model":"Pixel 9","report_interval_minutes":15,"source":"periodic","device_class":"mobile","platform":"android"}
}
EOF
)
REPORT_RESP="$(curl -fsS -X POST http://127.0.0.1:18991/ingest/v1/report \
  -H 'Content-Type: application/json' \
  -H 'X-Client-Cert-CN: smoke-phone' \
  -d "$REPORT_PAYLOAD")"
grep -q '"accepted"' <<<"$REPORT_RESP"

# Configure per-device report interval and check that devices endpoint exposes version and interval.
INTERVAL_RESP="$(curl -fsS -X POST http://127.0.0.1:18991/api/v1/devices/report-interval \
  -H 'Content-Type: application/json' \
  -d '{"device_id":"smoke-dev","report_interval_minutes":5}')"
grep -q '"report_interval_minutes":5' <<<"$INTERVAL_RESP"

DEVICES_RESP="$(curl -fsS http://127.0.0.1:18991/api/v1/devices)"
grep -q '"app_version":"2026.12.24_1400-smoke01"' <<<"$DEVICES_RESP"
grep -q '"report_interval_minutes":5' <<<"$DEVICES_RESP"

# Reject cross-device spoof from a different client certificate (403).
SPOOF_PAYLOAD=$(cat <<EOF
{
  "batch_id":"smoke-spoof-1",
  "device_id":"smoke-dev",
  "device_label":"Spoofed Phone",
  "sent_at_ms":${SPOOF_MS}
}
EOF
)
SPOOF_CODE="$(curl -s -o /dev/null -w '%{http_code}' -X POST http://127.0.0.1:18991/ingest/v1/report \
  -H 'Content-Type: application/json' \
  -H 'X-Client-Cert-CN: other-phone' \
  -d "$SPOOF_PAYLOAD")"
if [[ "$SPOOF_CODE" != "403" ]]; then
  echo "Error: Expected 403 for cross-device spoof, got $SPOOF_CODE." >&2
  exit 1
fi

# Check that dashboard timeline returns exact totals.
TIMELINE_RESP="$(curl -fsS "http://127.0.0.1:18991/api/v1/timeline?device_id=smoke-dev&start_ms=${BASE_MS}&end_ms=${NOW_MS}&bucket_minutes=5")"
grep -q '"total_pip_ms":120000' <<<"$TIMELINE_RESP"

# Create a profile, assign the device, and query the combined profile timeline.
PROFILE_RESP="$(curl -fsS -X POST http://127.0.0.1:18991/api/v1/profiles \
  -H 'Content-Type: application/json' \
  -d '{"profile_id":"alex","display_name":"Alex"}')"
grep -q '"saved"' <<<"$PROFILE_RESP"

ASSIGN_RESP="$(curl -fsS -X POST http://127.0.0.1:18991/api/v1/devices/profile \
  -H 'Content-Type: application/json' \
  -d '{"device_id":"smoke-dev","profile_id":"alex"}')"
grep -q '"assigned"' <<<"$ASSIGN_RESP"

PROFILE_TIMELINE_RESP="$(curl -fsS "http://127.0.0.1:18991/api/v1/timeline?profile_id=alex&start_ms=${BASE_MS}&end_ms=${NOW_MS}&bucket_minutes=5")"
grep -q '"total_pip_ms":120000' <<<"$PROFILE_TIMELINE_RESP"

# Check that default -require-device-sig=true rejects unsigned /ingest/v1/report with 401.
"$TMP_DIR/phonemon-server" \
  -listen 127.0.0.1:18992 \
  -db "$TMP_DIR/sig.db" \
  -ingest-prefix /ingest/v1 \
  -require-cert-header \
  >"$TMP_DIR/sig-server.log" 2>&1 &
SIG_SERVER_PID=$!

SIG_READY=0
for _ in $(seq 1 30); do
  if curl -fsS http://127.0.0.1:18992/ >/dev/null 2>&1; then
    SIG_READY=1
    break
  fi
  sleep 0.2
done

if [[ "$SIG_READY" -ne 1 ]]; then
  echo "Error: Signed-mode server did not become ready in time." >&2
  cat "$TMP_DIR/sig-server.log" >&2 || true
  exit 1
fi

UNSIGNED_CODE="$(curl -s -o /dev/null -w '%{http_code}' -X POST http://127.0.0.1:18992/ingest/v1/report \
  -H 'Content-Type: application/json' \
  -H 'X-Client-Cert-CN: smoke-phone' \
  -d "$REPORT_PAYLOAD")"
if [[ "$UNSIGNED_CODE" != "401" ]]; then
  echo "Error: Expected 401 for unsigned report under default require-device-sig, got $UNSIGNED_CODE." >&2
  exit 1
fi

echo "ALL TESTS PASSED."
