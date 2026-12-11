// Android example for distcache-gateway: OkHttp for the API, with Cronet
// underneath for HTTP/3. See README.md.
pluginManagement {
    repositories {
        google()
        mavenCentral()
        gradlePluginPortal()
    }
}
dependencyResolutionManagement {
    repositories {
        google()
        mavenCentral()
    }
}
rootProject.name = "gateway-demo"
include(":app")
