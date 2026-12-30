#!/usr/bin/env bash
set -euo pipefail
CDPATH=""

# Check that changes to the Android app increment versionCode in android/app/build.gradle.kts.
# Copy this script into .git/hooks/ (never symlink it into the repository) so repository edits
# cannot change host Git hooks.
# Supports both Jujutsu (jj) and Git (pre-commit / pre-push).
# Set PHONEMON_SKIP_VERSION_CODE_CHECK=1 to bypass this check in exceptional cases.

if [[ "${PHONEMON_SKIP_VERSION_CODE_CHECK:-0}" == "1" ]]; then
  exit 0
fi

GRADLE_FILE="android/app/build.gradle.kts"
MODE="${1:-auto}"

detect_changed_files() {
  if [[ "$MODE" == "jj" ]] || ([[ "$MODE" == "auto" ]] && command -v jj >/dev/null 2>&1 && [[ -d .jj ]]); then
    jj diff --name-only
    return
  fi
  if [[ "$MODE" == "pre-push" ]]; then
    local base
    base="$(git merge-base HEAD "@{u}" 2>/dev/null || git rev-parse HEAD~1 2>/dev/null || true)"
    if [[ -n "$base" ]]; then
      git diff --name-only "$base"..HEAD
      return
    fi
  fi
  git diff --cached --name-only
}

read_gradle_diff() {
  if [[ "$MODE" == "jj" ]] || ([[ "$MODE" == "auto" ]] && command -v jj >/dev/null 2>&1 && [[ -d .jj ]]); then
    jj diff --git -- "$GRADLE_FILE"
    return
  fi
  if [[ "$MODE" == "pre-push" ]]; then
    local base
    base="$(git merge-base HEAD "@{u}" 2>/dev/null || git rev-parse HEAD~1 2>/dev/null || true)"
    if [[ -n "$base" ]]; then
      git diff "$base"..HEAD -- "$GRADLE_FILE"
      return
    fi
  fi
  git diff --cached -- "$GRADLE_FILE"
}

CHANGED="$(detect_changed_files)"
if ! grep -Eq '^(android/app/src/main/|android/app/build\.gradle\.kts$)' <<<"$CHANGED"; then
  exit 0
fi

DIFF="$(read_gradle_diff)"
OLD_CODE="$(sed -nE 's/^-[[:space:]]*versionCode[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' <<<"$DIFF" | head -n1)"
NEW_CODE="$(sed -nE 's/^\+[[:space:]]*versionCode[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' <<<"$DIFF" | head -n1)"

if ! [[ "$OLD_CODE" =~ ^[0-9]+$ && "$NEW_CODE" =~ ^[0-9]+$ ]]; then
  echo "Error: Android app files changed without incrementing versionCode in $GRADLE_FILE." >&2
  echo "Increment versionCode, or bypass with PHONEMON_SKIP_VERSION_CODE_CHECK=1." >&2
  exit 1
fi

if (( NEW_CODE <= OLD_CODE )); then
  echo "Error: versionCode in $GRADLE_FILE must increase (old=$OLD_CODE, new=$NEW_CODE)." >&2
  echo "Increment versionCode, or bypass with PHONEMON_SKIP_VERSION_CODE_CHECK=1." >&2
  exit 1
fi
