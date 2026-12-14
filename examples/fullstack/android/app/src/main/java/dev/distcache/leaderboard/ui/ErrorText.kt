// ErrorText.kt: turns API and network failures into short sentences a player
// can act on.
package dev.distcache.leaderboard.ui

import dev.distcache.leaderboard.data.ApiException
import java.io.IOException

/** Friendly text for [error]; [serverAddress] is named when the server cannot be reached. */
fun errorText(error: Throwable, serverAddress: String): String = when (error) {
    is ApiException -> when {
        error.status == 429 -> error.retryAfterSeconds
            ?.let { "Slow down: you can try again in $it s." }
            ?: (error.message ?: "Slow down and try again in a few seconds.")
        error.status == 401 -> "Your session has ended. Pick a name to play again."
        error.status >= 500 -> "The server had a problem (HTTP ${error.status}). Try again in a moment."
        else -> error.message ?: "The server refused that (HTTP ${error.status})."
    }
    is IOException -> "Can't reach the server at $serverAddress. Is backend-go running?"
    else -> "The server sent an answer this app does not understand."
}
