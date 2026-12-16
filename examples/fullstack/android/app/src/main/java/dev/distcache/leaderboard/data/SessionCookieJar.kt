// SessionCookieJar.kt: keeps backend-go's sid cookie like a browser would, so
// the session survives app restarts until it expires or the player logs out.
package dev.distcache.leaderboard.data

import okhttp3.Cookie
import okhttp3.CookieJar
import okhttp3.HttpUrl

/** Where [SessionCookieJar] keeps persistent cookies between runs, as Set-Cookie strings. */
interface CookieStorage {
    fun load(): Set<String>
    fun save(cookies: Set<String>)
}

/**
 * A CookieJar that honours expiry and deletion (a Max-Age=-1 cookie, as
 * /api/logout sends, removes the stored one) and writes persistent cookies
 * through to [storage]. [baseUrl] is used to read stored cookies back.
 */
class SessionCookieJar(
    private val baseUrl: HttpUrl,
    private val storage: CookieStorage? = null,
    private val now: () -> Long = System::currentTimeMillis,
) : CookieJar {
    private val cookies = mutableListOf<Cookie>()

    init {
        storage?.load()?.mapNotNullTo(cookies) { Cookie.parse(baseUrl, it) }
    }

    @Synchronized
    override fun saveFromResponse(url: HttpUrl, cookies: List<Cookie>) {
        for (c in cookies) {
            this.cookies.removeAll { it.name == c.name && it.domain == c.domain && it.path == c.path }
            if (c.expiresAt > now()) this.cookies += c
        }
        persist()
    }

    @Synchronized
    override fun loadForRequest(url: HttpUrl): List<Cookie> {
        val t = now()
        if (cookies.removeAll { it.expiresAt <= t }) persist()
        return cookies.filter { it.matches(url) }
    }

    private fun persist() {
        storage?.save(cookies.filter { it.persistent }.map { it.toString() }.toSet())
    }
}
