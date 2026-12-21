# PhoneMon Agent Rules

## Android `versionCode`

Increment `versionCode` in `android/app/build.gradle.kts` by 1 whenever you modify Android application code, resources, manifest, or build configuration under `android/app/src/main/` or `android/app/build.gradle.kts`.

Android package updates require a strictly higher integer `versionCode` than the installed APK.
Do not change `versionCode` back to a lower number.
Omit a `versionCode` bump only when changes are strictly limited to unit tests under `android/app/src/test/`.
