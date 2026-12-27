plugins {
    id("com.android.application") version "8.7.3" apply false
    id("org.jetbrains.kotlin.android") version "2.0.21" apply false
}

// Redirect Gradle build outputs onto local storage when PHONEMON_ANDROID_BUILD_DIR is set.
val buildDirRoot = providers.environmentVariable("PHONEMON_ANDROID_BUILD_DIR").orNull?.trim()
    ?: (findProperty("phonemonBuildDir") as? String)?.trim()
if (!buildDirRoot.isNullOrEmpty()) {
    allprojects {
        layout.buildDirectory.set(file("$buildDirRoot/${project.name}"))
    }
}
