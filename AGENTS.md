# PhoneMon Agent Rules

## Android `versionCode`

Increment `versionCode` in `android/app/build.gradle.kts` by 1 whenever you modify Android application code, resources, manifest, or build configuration under `android/app/src/main/` or `android/app/build.gradle.kts`.

Android package updates require a strictly higher integer `versionCode` than the installed APK.
Do not lower `versionCode`.
Omit a `versionCode` increment only when edits stay strictly inside unit tests under `android/app/src/test/`.
