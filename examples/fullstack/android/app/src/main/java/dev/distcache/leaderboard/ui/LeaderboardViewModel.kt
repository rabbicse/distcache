// LeaderboardViewModel.kt: the app's state and actions. It follows
// frontend-react/src/App.tsx: GET /api/me, the board and the chat history at
// start, status polled every 5 s, the board refetched on every "score" event
// and chat lines added from "chat" events.
package dev.distcache.leaderboard.ui

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import dev.distcache.leaderboard.data.ApiException
import dev.distcache.leaderboard.data.ChatMessage
import dev.distcache.leaderboard.data.LeaderboardApi
import dev.distcache.leaderboard.data.LiveEvent
import dev.distcache.leaderboard.data.LiveEvents
import dev.distcache.leaderboard.data.StreamSignal
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import java.io.IOException

class LeaderboardViewModel(
    private val api: LeaderboardApi,
    private val events: LiveEvents,
    /** Named in the "can't reach the server" message. */
    private val serverAddress: String,
    private val statusPollMillis: Long = 5_000,
) : ViewModel() {
    private val _state = MutableStateFlow(UiState())
    val state: StateFlow<UiState> = _state.asStateFlow()

    /** GET /api/me failed on the network, so whether we have a session is still unknown. */
    private var sessionUnknown = false

    /** The stream has said "ready" before: a later "ready" is a reconnect. */
    private var connectedBefore = false

    init {
        viewModelScope.launch { checkSession() }
        viewModelScope.launch { refreshBoard() }
        viewModelScope.launch { refreshChat() }
    }

    /**
     * Follows the event stream and polls the status until cancelled. The
     * activity runs it while it is started, so a backgrounded app holds no
     * connection open.
     */
    suspend fun liveUpdates(): Unit = coroutineScope {
        launch {
            while (true) {
                refreshStatus()
                delay(statusPollMillis)
            }
        }
        try {
            events.stream().collect(::onSignal)
        } finally {
            _state.update { it.copy(live = false) }
        }
    }

    private fun onSignal(signal: StreamSignal) {
        when (signal) {
            StreamSignal.Connected -> {
                _state.update { it.copy(live = true) }
                // Events sent while we were away are gone: catch up.
                if (connectedBefore) {
                    viewModelScope.launch { refreshBoard() }
                    viewModelScope.launch { refreshChat() }
                }
                if (sessionUnknown) viewModelScope.launch { checkSession() }
                connectedBefore = true
            }
            is StreamSignal.Disconnected -> _state.update { it.copy(live = false) }
            is StreamSignal.Update -> when (val e = signal.event) {
                // The event says who changed; the order (and our own rank) comes from the server.
                is LiveEvent.Score -> viewModelScope.launch { refreshBoard() }
                is LiveEvent.Chat -> addMessage(e.message)
            }
        }
    }

    fun onNameChange(name: String) = _state.update { it.copy(nameInput = name.take(20), loginError = null) }

    fun onScoreChange(score: String) =
        _state.update { it.copy(scoreInput = score.filter(Char::isDigit).take(7)) }

    fun onChatChange(text: String) = _state.update { it.copy(chatInput = text.take(280)) }

    fun noticeShown() = _state.update { it.copy(notice = null) }

    fun login() {
        val name = _state.value.nameInput.trim()
        if (name.isEmpty() || _state.value.loggingIn) return
        _state.update { it.copy(loggingIn = true, loginError = null) }
        viewModelScope.launch {
            try {
                val confirmed = api.login(name)
                sessionUnknown = false
                _state.update { it.copy(session = Session.LoggedIn(confirmed), nameInput = "", scoreNote = null, chatError = null) }
                refreshBoard()
            } catch (e: Exception) {
                rethrowCancellation(e)
                _state.update { it.copy(loginError = errorText(e, serverAddress)) }
            } finally {
                _state.update { it.copy(loggingIn = false) }
            }
        }
    }

    fun logout() {
        viewModelScope.launch {
            try {
                api.logout()
                _state.update { it.copy(session = Session.LoggedOut, scoreNote = null, chatError = null) }
                refreshBoard()
            } catch (e: Exception) {
                rethrowCancellation(e)
                _state.update { it.copy(notice = "Could not log out. ${errorText(e, serverAddress)}") }
            }
        }
    }

    fun submitScore() {
        val s = _state.value
        if (s.submittingScore) return
        val score = s.scoreInput.toLongOrNull()
        if (score == null || score > MAX_SCORE) {
            _state.update { it.copy(scoreNote = ScoreNote.Failed("Enter a whole number from 0 to 1,000,000.")) }
            return
        }
        _state.update { it.copy(submittingScore = true) }
        viewModelScope.launch {
            try {
                val r = api.submitScore(score)
                _state.update { it.copy(scoreInput = "", scoreNote = ScoreNote.Saved(r.best, r.rank)) }
                // Live, the "score" event refetches the board; without the stream, do it here.
                if (!_state.value.live) refreshBoard()
            } catch (e: Exception) {
                rethrowCancellation(e)
                if (!sessionEnded(e)) _state.update { it.copy(scoreNote = ScoreNote.Failed(errorText(e, serverAddress))) }
            } finally {
                _state.update { it.copy(submittingScore = false) }
            }
        }
    }

    fun sendChat() {
        val s = _state.value
        if (s.chatInput.isBlank() || s.sendingChat) return
        _state.update { it.copy(sendingChat = true) }
        viewModelScope.launch {
            try {
                val m = api.sendChat(s.chatInput)
                _state.update { it.copy(chatInput = "", chatError = null) }
                // The "chat" event brings it too; the id keeps it from showing twice.
                addMessage(m)
            } catch (e: Exception) {
                rethrowCancellation(e)
                if (!sessionEnded(e)) _state.update { it.copy(chatError = errorText(e, serverAddress)) }
            } finally {
                _state.update { it.copy(sendingChat = false) }
            }
        }
    }

    private fun addMessage(m: ChatMessage) = _state.update { s ->
        if (s.messages.any { it.id == m.id }) s
        else s.copy(messages = (listOf(m) + s.messages).take(UiState.MAX_MESSAGES))
    }

    /** On a 401 the session is gone (expired or deleted): back to the login screen. */
    private suspend fun sessionEnded(e: Exception): Boolean {
        if (e !is ApiException || e.status != 401) return false
        _state.update { it.copy(session = Session.LoggedOut, loginError = errorText(e, serverAddress)) }
        refreshBoard()
        return true
    }

    private suspend fun checkSession() {
        try {
            val name = api.me()
            sessionUnknown = false
            _state.update { it.copy(session = Session.LoggedIn(name)) }
        } catch (e: Exception) {
            rethrowCancellation(e)
            // 401 means no session. A network error leaves it unknown: ask again once the stream connects.
            sessionUnknown = e is IOException
            _state.update {
                if (it.session is Session.LoggedIn) it
                else it.copy(session = Session.LoggedOut, loginError = if (sessionUnknown) errorText(e, serverAddress) else null)
            }
        }
    }

    // Like the React app, a failed board or history load keeps what is shown;
    // the footer already says when the server cannot be reached.
    private suspend fun refreshBoard() {
        try {
            val board = api.leaderboard()
            _state.update { it.copy(board = board) }
        } catch (e: Exception) {
            rethrowCancellation(e)
        }
    }

    private suspend fun refreshChat() {
        try {
            val history = api.chat().take(UiState.MAX_MESSAGES)
            _state.update { it.copy(messages = history) }
        } catch (e: Exception) {
            rethrowCancellation(e)
        }
    }

    private suspend fun refreshStatus() {
        try {
            val st = api.status()
            _state.update { it.copy(status = st, statusError = null) }
        } catch (e: Exception) {
            rethrowCancellation(e)
            _state.update { it.copy(status = null, statusError = errorText(e, serverAddress)) }
        }
    }

    private fun rethrowCancellation(e: Exception) {
        if (e is CancellationException) throw e
    }

    companion object {
        /** backend-go accepts scores from 0 to 1,000,000. */
        const val MAX_SCORE = 1_000_000L
    }
}
