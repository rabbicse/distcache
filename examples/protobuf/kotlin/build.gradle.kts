import com.google.protobuf.gradle.id

plugins {
    kotlin("jvm") version "2.5.0"
    id("com.google.protobuf") version "0.9.4"
    application
}

repositories {
    mavenCentral()
}

val protobufVersion = "3.25.5"

dependencies {
    implementation("com.google.protobuf:protobuf-java:$protobufVersion")
}

// The classes are generated at build time from the repository's schema; nothing
// generated is checked in.
sourceSets {
    main {
        proto {
            srcDir("../../../proto")
        }
    }
}

protobuf {
    protoc {
        artifact = "com.google.protobuf:protoc:$protobufVersion"
    }
}

kotlin {
    jvmToolchain(21)
}

application {
    mainClass.set("MainKt")
}
