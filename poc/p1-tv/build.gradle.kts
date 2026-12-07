import java.util.Base64

plugins {
    id("com.android.application") version "9.5.3"
}

// The P1.1 server's address and root CA are built into the app. Production gets them from a
// deployment file outside the repository (SPEC §14.5).
//   gradlew assembleDebug -PserverUrl=https://192.168.1.10:8443
val serverUrl = (findProperty("serverUrl") as String?) ?: "https://10.0.2.2:8443" // 10.0.2.2 = host PC, seen from the emulator
val rootPem = file((findProperty("rootPem") as String?) ?: "../p1-mtls/pki/root.pem")
if (!rootPem.exists()) {
    throw GradleException("$rootPem not found: start the P1.1 server once (poc/p1-mtls) to create its CA")
}

android {
    namespace = "onlinemenu.poc.p1"
    compileSdk = 37

    defaultConfig {
        applicationId = "onlinemenu.poc.p1"
        minSdk = 30
        targetSdk = 37
        // Minutes since 2026-01-01 UTC: every build is newer than the last, so it can update the app.
        val buildTime = System.currentTimeMillis()
        versionCode = ((buildTime - 1_767_225_600_000L) / 60_000).toInt()
        versionName = "p2"
        buildConfigField("String", "SERVER_URL", "\"$serverUrl\"")
        buildConfigField("String", "ROOT_PEM_B64", "\"${Base64.getEncoder().encodeToString(rootPem.readBytes())}\"")
        // The initial "last known server time" (SPEC §9.4).
        buildConfigField("long", "BUILD_TIME", "${buildTime}L")
    }

    buildFeatures {
        buildConfig = true
    }

    packaging {
        resources {
            // Bouncy Castle's jars each carry this file.
            excludes += "META-INF/versions/9/OSGI-INF/MANIFEST.MF"
        }
    }
}

dependencies {
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("com.squareup.okhttp3:okhttp-sse:4.12.0")
    implementation("org.bouncycastle:bcpkix-jdk18on:1.80.2")
}
