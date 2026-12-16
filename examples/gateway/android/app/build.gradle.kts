// The demo app. GATEWAY_URL and GATEWAY_TOKEN come from gradle properties
// (~/.gradle/gradle.properties or -P), for a local try only: a real app gets
// a per-user token from its backend after sign-in.
plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

android {
    namespace = "dev.distcache.gatewaydemo"
    compileSdk = 35
    // The build tools that go with compileSdk 35; this plugin version would pick 34.0.0.
    buildToolsVersion = "35.0.0"
    defaultConfig {
        applicationId = "dev.distcache.gatewaydemo"
        minSdk = 26
        targetSdk = 35
        versionCode = 1
        versionName = "1.0"
        buildConfigField("String", "GATEWAY_URL", "\"${project.findProperty("GATEWAY_URL") ?: "https://10.0.2.2:8443"}\"")
        buildConfigField("String", "GATEWAY_TOKEN", "\"${project.findProperty("GATEWAY_TOKEN") ?: ""}\"")
    }
    buildFeatures { buildConfig = true }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions { jvmTarget = "17" }
}

dependencies {
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("com.squareup.okhttp3:okhttp-sse:4.12.0")
    // Cronet (Chromium's network stack) gives HTTP/3 over QUIC; OkHttp has
    // no HTTP/3 of its own. The interceptor routes OkHttp calls through it.
    implementation("com.google.android.gms:play-services-cronet:18.1.0")
    implementation("com.google.net.cronet:cronet-okhttp:0.1.0")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.9.0")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-play-services:1.9.0")
    testImplementation("junit:junit:4.13.2")
    testImplementation("org.json:json:20240303") // android.jar's org.json is stubbed in unit tests
}
