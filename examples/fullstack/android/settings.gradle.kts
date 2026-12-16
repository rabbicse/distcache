// Android client of the fullstack demo: the live leaderboard and chat of
// backend-go, in Kotlin and Jetpack Compose. See README.md.
pluginManagement {
    repositories {
        google()
        mavenCentral()
        gradlePluginPortal()
    }
}
dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories {
        google()
        mavenCentral()
    }
}
rootProject.name = "fullstack-android"
include(":app")
