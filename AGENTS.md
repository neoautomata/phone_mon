# PhoneMon Agent Rules

## Android `versionCode`

Increment `versionCode` in `android/app/build.gradle.kts` by 1 whenever you modify Android application code, resources, manifest, or build configuration under `android/app/src/main/` or `android/app/build.gradle.kts`.

Android package updates require a strictly higher integer `versionCode` than the installed APK.
Do not lower `versionCode`.
Omit a `versionCode` increment only when edits stay strictly inside unit tests under `android/app/src/test/`.

## Testing and Build Performance

- Pass `--skip-android` to `./tests.sh` when you have not modified files under `android/` since the last passing Android test run.
- Use selective flags (`--only-go`, `--only-wine`, `--only-web`, `--only-android`, `--only-smoke`, `--skip-wine`) instead of repeating unchanged test suites.
- Keep build outputs and caches off FUSE or `virtiofs` mounts by setting `PHONEMON_ANDROID_BUILD_DIR`, `GRADLE_USER_HOME`, `GOCACHE`, `GOMODCACHE`, `GOLANGCI_LINT_CACHE`, and `XDG_CACHE_HOME` under `/tmp` or `/home/agent`.
- Pass `PHONEMON_VERSION=0.0.0-test` during Android unit test runs so `BuildConfig.VERSION_NAME` does not invalidate Gradle caches every minute.
