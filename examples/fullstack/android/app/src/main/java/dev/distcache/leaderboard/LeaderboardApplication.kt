// LeaderboardApplication.kt: holds the AppContainer for the life of the process.
package dev.distcache.leaderboard

import android.app.Application

class LeaderboardApplication : Application() {
    val container: AppContainer by lazy { AppContainer(this) }
}
