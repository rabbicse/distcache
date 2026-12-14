// AppContainer.kt: builds the app's long-lived objects once: one OkHttp
// connection pool and cookie jar shared by the API and the event stream.
package dev.distcache.leaderboard

import android.content.Context
import androidx.core.content.edit
import dev.distcache.leaderboard.data.CookieStorage
import dev.distcache.leaderboard.data.HttpLeaderboardApi
import dev.distcache.leaderboard.data.LeaderboardApi
import dev.distcache.leaderboard.data.LiveEvents
import dev.distcache.leaderboard.data.SessionCookieJar
import dev.distcache.leaderboard.data.SseLiveEvents
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import java.util.concurrent.TimeUnit

class AppContainer(context: Context, baseUrl: String = BuildConfig.LEADERBOARD_URL) {
    /** The backend-go address as the player should see it in messages. */
    val serverAddress: String = baseUrl.trimEnd('/')

    private val base = "$serverAddress/".toHttpUrl()

    private val client = OkHttpClient.Builder()
        .cookieJar(SessionCookieJar(base, PreferencesCookieStorage(context)))
        .connectTimeout(5, TimeUnit.SECONDS)
        .readTimeout(10, TimeUnit.SECONDS)
        .build()

    val api: LeaderboardApi = HttpLeaderboardApi(client, base)

    // The stream gets a ping comment every 15 s; three missed ones mean the
    // connection is dead and SseLiveEvents opens a new one.
    val events: LiveEvents = SseLiveEvents(client.newBuilder().readTimeout(45, TimeUnit.SECONDS).build(), base)
}

/** Keeps the session cookie in private SharedPreferences, as a browser keeps its cookies. */
private class PreferencesCookieStorage(context: Context) : CookieStorage {
    private val prefs = context.getSharedPreferences("cookies", Context.MODE_PRIVATE)

    override fun load(): Set<String> = prefs.getStringSet(KEY, emptySet()).orEmpty()

    override fun save(cookies: Set<String>) = prefs.edit { putStringSet(KEY, cookies) }

    private companion object {
        const val KEY = "cookies"
    }
}
