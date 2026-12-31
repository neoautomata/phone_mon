import java.time.Instant
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

fun computeBuildVersion(): String {
    val override = providers.environmentVariable("PHONEMON_VERSION").orNull?.trim()
        ?: (project.findProperty("phonemonVersion") as? String)?.trim()
    if (!override.isNullOrEmpty()) {
        return override
    }
    val formatter = DateTimeFormatter.ofPattern("yyyy.MM.dd_HHmm").withZone(ZoneOffset.UTC)
    val gitVersion = try {
        val process = ProcessBuilder("git", "log", "-1", "--format=%ct %h", "--", "android")
            .directory(rootProject.projectDir.parentFile)
            .redirectErrorStream(true)
            .start()
        val output = process.inputStream.bufferedReader().use { it.readText() }.trim()
        val match = Regex("^(\\d+)\\s+([0-9a-fA-F]+)$").matchEntire(output)
        if (process.waitFor() == 0 && match != null) {
            val epoch = match.groupValues[1].toLong()
            val hash = match.groupValues[2].take(7).lowercase()
            "${formatter.format(Instant.ofEpochSecond(epoch))}-$hash"
        } else {
            ""
        }
    } catch (_: Exception) {
        // Fall back to the current UTC timestamp when git is unavailable or the checkout has no history.
        ""
    }
    if (gitVersion.isNotEmpty()) {
        return gitVersion
    }
    return formatter.format(Instant.now())
}

android {
    namespace = "com.phonemon.app"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.neoautomata.phonemon.app"
        minSdk = 26
        targetSdk = 35
        versionCode = 12
        versionName = computeBuildVersion()

        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }

    buildFeatures {
        buildConfig = true
    }

    val keystorePath = providers.environmentVariable("PHONEMON_KEYSTORE_FILE").orNull?.trim()
    val keystorePassword = providers.environmentVariable("PHONEMON_KEYSTORE_PASSWORD").orNull
    val keyAlias = providers.environmentVariable("PHONEMON_KEY_ALIAS").orNull?.trim()
    val keyPassword = providers.environmentVariable("PHONEMON_KEY_PASSWORD").orNull

    signingConfigs {
        if (!keystorePath.isNullOrEmpty() && !keystorePassword.isNullOrEmpty() && !keyAlias.isNullOrEmpty() && !keyPassword.isNullOrEmpty()) {
            create("release") {
                storeFile = file(keystorePath)
                storePassword = keystorePassword
                this.keyAlias = keyAlias
                this.keyPassword = keyPassword
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = false
            signingConfigs.findByName("release")?.let { signingConfig = it }
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro"
            )
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = "17"
    }

    testOptions {
        unitTests.isReturnDefaultValues = true
    }
}

dependencies {
    implementation("androidx.core:core-ktx:1.15.0")
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("com.google.android.material:material:1.12.0")
    implementation("androidx.work:work-runtime-ktx:2.10.0")
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    val cameraXVersion = "1.4.2"
    implementation("androidx.camera:camera-core:$cameraXVersion")
    implementation("androidx.camera:camera-camera2:$cameraXVersion")
    implementation("androidx.camera:camera-lifecycle:$cameraXVersion")
    implementation("androidx.camera:camera-view:$cameraXVersion")
    implementation("com.google.zxing:core:3.5.4")

    testImplementation("junit:junit:4.13.2")
    testImplementation("com.squareup.okhttp3:mockwebserver:4.12.0")
    testImplementation("com.squareup.okhttp3:okhttp-tls:4.12.0")
    testImplementation("org.json:json:20260814")
}
