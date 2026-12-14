// UiState.kt: everything the screens draw, as one immutable value the
// ViewModel publishes through a StateFlow.
package dev.distcache.leaderboard.ui

import dev.distcache.leaderboard.data.ChatMessage
import dev.distcache.leaderboard.data.Leaderboard
import dev.distcache.leaderboard.data.ServerStatus

/** Who is playing. [Checking] while GET /api/me is in flight at start. */
sealed interface Session {
    data object Checking : Session
    data object LoggedOut : Session
    data class LoggedIn(val name: String) : Session
}

/** The line under the score form: the result of the last submit. */
sealed interface ScoreNote {
    data class Saved(val best: Long, val rank: Long) : ScoreNote
    data class Failed(val text: String) : ScoreNote
}

data class UiState(
    val session: Session = Session.Checking,
    val board: Leaderboard = Leaderboard(),
    /** Newest first, at most [MAX_MESSAGES]. */
    val messages: List<ChatMessage> = emptyList(),
    /** The footer: null until the first GET /api/status answers, or while it fails. */
    val status: ServerStatus? = null,
    /** Why the last status poll failed, shown in the footer. */
    val statusError: String? = null,
    /** True while the event stream is connected. */
    val live: Boolean = false,

    val nameInput: String = "",
    val loggingIn: Boolean = false,
    val loginError: String? = null,

    val scoreInput: String = "",
    val submittingScore: Boolean = false,
    val scoreNote: ScoreNote? = null,

    val chatInput: String = "",
    val sendingChat: Boolean = false,
    val chatError: String? = null,

    /** A one-off message for a snackbar (for example a failed logout); cleared once shown. */
    val notice: String? = null,
) {
    companion object {
        /** The React app keeps the same number of chat lines. */
        const val MAX_MESSAGES = 50
    }
}
