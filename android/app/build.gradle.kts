import java.util.Properties

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

val appVersion: String = (System.getenv("APP_VERSION") ?: "1.0.0").trim().removePrefix("v")
val numericParts = appVersion.substringBefore("-").split(".").map { it.toIntOrNull() ?: 0 }
val major = numericParts.getOrElse(0) { 0 }
val minor = numericParts.getOrElse(1) { 0 }
val patch = numericParts.getOrElse(2) { 0 }
val computedVersionCode = major * 10000 + minor * 100 + patch

android {
    namespace = "com.sajjadhossan.mtbackup"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.sajjadhossan.mtbackup"
        minSdk = 26
        // targetSdk 34 avoids the Android 15 six-hour dataSync foreground service limit
        // while still compiling against the Android 15 (API 35) SDK.
        targetSdk = 34
        versionCode = maxOf(computedVersionCode, 1)
        versionName = appVersion
    }

    signingConfigs {
        create("release") {
            val storePath = System.getenv("KEYSTORE_FILE") ?: "../keystore/mtbackup-release.keystore"
            storeFile = rootProject.file(storePath)
            storePassword = System.getenv("KEYSTORE_PASSWORD") ?: "mtbackup2026"
            keyAlias = System.getenv("KEY_ALIAS") ?: "mtbackup"
            keyPassword = System.getenv("KEY_PASSWORD") ?: "mtbackup2026"
        }
    }

    buildTypes {
        release {
            // R8 shrinks the Kotlin/AndroidX code and unused resources, keeping the APK lean.
            isMinifyEnabled = true
            isShrinkResources = true
            signingConfig = signingConfigs.getByName("release")
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
        }
        debug {
            isMinifyEnabled = false
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = "17"
    }

    packaging {
        jniLibs {
            useLegacyPackaging = true
            keepDebugSymbols += "**/libmtbackup.so"
        }
    }

    lint {
        abortOnError = false
        checkReleaseBuilds = false
    }
}

dependencies {
    implementation("androidx.core:core-ktx:1.13.1")
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("com.google.android.material:material:1.12.0")
    implementation("androidx.webkit:webkit:1.12.1")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.8.1")
}
