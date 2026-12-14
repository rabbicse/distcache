// LeaderboardViewModelTest.kt: the ViewModel's state transitions against a
// fake API and a hand-fed event stream: start-up, login, score and chat
// results, 401 and 429 handling, live events and reconnects.
package dev.distcache.leaderboard.ui

import dev.distcache.leaderboard.data.ApiException
import dev.distcache.leaderboard.data.ChatMessage
import dev.distcache.leaderboard.data.Entry
import dev.distcache.leaderboard.data.Leaderboard
import dev.distcache.leaderboard.data.LeaderboardApi
import dev.distcache.leaderboard.data.LiveEvent
import dev.distcache.leaderboard.data.LiveEvents
import dev.distcache.leaderboard.data.ScoreResult
import dev.distcache.leaderboard.data.ServerStatus
import dev.distcache.leaderboard.data.StreamSignal
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.IOException

@OptIn(ExperimentalCoroutinesApi::class)
class LeaderboardViewModelTest {
    private val dispatcher = UnconfinedTestDispatcher()
    private val api = FakeApi()
    private val stream = MutableSharedFlow<StreamSignal>()
    private val events = LiveEvents { stream }

    @Before
    fun setUp() = Dispatchers.setMain(dispatcher)

    @After
    fun tearDown() = Dispatchers.resetMain()

    private fun viewModel() = LeaderboardViewModel(api, events, "http://10.0.2.2:8081", statusPollMillis = 5_000)

    /** Runs liveUpdates() for the duration of [block], like a started activity. */
    private suspend fun TestScope.live(vm: LeaderboardViewModel, block: suspend () -> Unit) {
        val job = launch { vm.liveUpdates() }
        runCurrent()
        try {
            block()
        } finally {
            job.cancel()
            runCurrent()
        }
    }

    @Test
    fun startsLoggedOutAndLoadsBoardAndChat() = runTest(dispatcher) {
        api.board = Leaderboard(listOf(Entry(1, "bob", 80)), null)
        api.history = listOf(ChatMessage("1-0", "bob", "hi", 1))
        val s = viewModel().state.value
        assertEquals(Session.LoggedOut, s.session)
        assertNull(s.loginError) // a plain 401 is not an error
        assertEquals("bob", s.board.top.single().name)
        assertEquals("hi", s.messages.single().text)
    }

    @Test
    fun existingSessionGoesStraightToTheMainScreen() = runTest(dispatcher) {
        api.player = "ada"
        assertEquals(Session.LoggedIn("ada"), viewModel().state.value.session)
    }

    @Test
    fun loginSucceeds() = runTest(dispatcher) {
        val vm = viewModel()
        vm.onNameChange("  ada ")
        vm.login()
        val s = vm.state.value
        assertEquals("ada", api.loggedInAs) // trimmed, like the React form
        assertEquals(Session.LoggedIn("ada"), s.session)
        assertEquals("", s.nameInput)
        assertFalse(s.loggingIn)
        assertEquals(2, api.boardCalls) // start-up, then after login for our own rank
    }

    @Test
    fun loginRejectedShowsTheServerMessage() = runTest(dispatcher) {
        api.loginError = ApiException(400, "name: 1-20 letters, digits, _ or -")
        val vm = viewModel()
        vm.onNameChange("bad name!")
        vm.login()
        assertEquals(Session.LoggedOut, vm.state.value.session)
        assertEquals("name: 1-20 letters, digits, _ or -", vm.state.value.loginError)
    }

    @Test
    fun loginRateLimitedSaysWhenToRetry() = runTest(dispatcher) {
        api.loginError = ApiException(429, "slow down: try again in 42s", retryAfterSeconds = 42)
        val vm = viewModel()
        vm.onNameChange("ada")
        vm.login()
        assertEquals("Slow down: you can try again in 42 s.", vm.state.value.loginError)
    }

    @Test
    fun scoreSubmitSavesAndClearsTheInput() = runTest(dispatcher) {
        api.player = "ada"
        val vm = viewModel()
        vm.onScoreChange("1a2b0") // digits only
        assertEquals("120", vm.state.value.scoreInput)
        vm.submitScore()
        assertEquals(120L, api.submitted.single())
        assertEquals(ScoreNote.Saved(best = 120, rank = 1), vm.state.value.scoreNote)
        assertEquals("", vm.state.value.scoreInput)
    }

    @Test
    fun scoreOutOfRangeIsNotSent() = runTest(dispatcher) {
        api.player = "ada"
        val vm = viewModel()
        vm.onScoreChange("2000000")
        vm.submitScore()
        assertTrue(api.submitted.isEmpty())
        assertTrue(vm.state.value.scoreNote is ScoreNote.Failed)
    }

    @Test
    fun rateLimitedScoreShowsAFriendlyMessage() = runTest(dispatcher) {
        api.player = "ada"
        api.scoreError = ApiException(429, "slow down: try again in 7s", retryAfterSeconds = 7)
        val vm = viewModel()
        vm.onScoreChange("5")
        vm.submitScore()
        assertEquals(ScoreNote.Failed("Slow down: you can try again in 7 s."), vm.state.value.scoreNote)
        assertEquals("5", vm.state.value.scoreInput) // kept, to try again
    }

    @Test
    fun expiredSessionReturnsToLogin() = runTest(dispatcher) {
        api.player = "ada"
        api.chatError = ApiException(401, "log in first")
        val vm = viewModel()
        vm.onChatChange("hello")
        vm.sendChat()
        assertEquals(Session.LoggedOut, vm.state.value.session)
        assertEquals("Your session has ended. Pick a name to play again.", vm.state.value.loginError)
    }

    @Test
    fun sentChatShowsOnceEvenWhenTheEventEchoesIt() = runTest(dispatcher) {
        api.player = "ada"
        val vm = viewModel()
        live(vm) {
            vm.onChatChange("hello")
            vm.sendChat()
            assertEquals("", vm.state.value.chatInput)
            stream.emit(StreamSignal.Update(LiveEvent.Chat(api.lastSent!!)))
            assertEquals(listOf("hello"), vm.state.value.messages.map { it.text })
        }
    }

    @Test
    fun networkErrorIsFriendly() = runTest(dispatcher) {
        api.player = "ada"
        api.chatError = IOException("connection refused")
        val vm = viewModel()
        vm.onChatChange("hello")
        vm.sendChat()
        assertEquals("Can't reach the server at http://10.0.2.2:8081. Is backend-go running?", vm.state.value.chatError)
        assertEquals("hello", vm.state.value.chatInput)
    }

    @Test
    fun liveEventsUpdateBoardAndChat() = runTest(dispatcher) {
        val vm = viewModel()
        live(vm) {
            stream.emit(StreamSignal.Connected)
            assertTrue(vm.state.value.live)
            val before = api.boardCalls
            stream.emit(StreamSignal.Update(LiveEvent.Score("bob", 90)))
            assertEquals(before + 1, api.boardCalls)
            repeat(60) { stream.emit(StreamSignal.Update(LiveEvent.Chat(ChatMessage("$it-0", "bob", "m$it", it.toLong())))) }
            val msgs = vm.state.value.messages
            assertEquals(UiState.MAX_MESSAGES, msgs.size)
            assertEquals("m59", msgs.first().text) // newest first
            stream.emit(StreamSignal.Disconnected(3_000))
            assertFalse(vm.state.value.live)
        }
        assertFalse(vm.state.value.live)
    }

    @Test
    fun reconnectCatchesUpOnMissedEvents() = runTest(dispatcher) {
        val vm = viewModel()
        live(vm) {
            stream.emit(StreamSignal.Connected)
            val board = api.boardCalls
            val chat = api.chatCalls
            stream.emit(StreamSignal.Disconnected(3_000))
            stream.emit(StreamSignal.Connected)
            assertEquals(board + 1, api.boardCalls)
            assertEquals(chat + 1, api.chatCalls)
        }
    }

    @Test
    fun unknownSessionIsCheckedAgainOnceTheServerIsBack() = runTest(dispatcher) {
        api.meError = IOException("connection refused")
        val vm = viewModel()
        assertEquals(Session.LoggedOut, vm.state.value.session)
        assertTrue(vm.state.value.loginError!!.startsWith("Can't reach the server"))
        api.meError = null
        api.player = "ada"
        live(vm) { stream.emit(StreamSignal.Connected) }
        assertEquals(Session.LoggedIn("ada"), vm.state.value.session)
    }

    @Test
    fun statusIsPolledAndFailuresShowInTheFooter() = runTest(dispatcher) {
        val vm = viewModel()
        val job = launch { vm.liveUpdates() }
        runCurrent()
        assertEquals("DistCache", vm.state.value.status?.server)
        api.statusError = IOException("down")
        advanceTimeBy(5_001)
        assertNull(vm.state.value.status)
        assertTrue(vm.state.value.statusError!!.contains("10.0.2.2:8081"))
        assertEquals(2, api.statusCalls)
        job.cancel()
    }

    @Test
    fun logoutReturnsToLogin() = runTest(dispatcher) {
        api.player = "ada"
        val vm = viewModel()
        vm.logout()
        assertEquals(Session.LoggedOut, vm.state.value.session)
        assertTrue(api.loggedOut)
    }
}

/** A LeaderboardApi in memory; set the *Error fields to make a call fail. */
private class FakeApi : LeaderboardApi {
    var player: String? = null
    var board = Leaderboard()
    var history = emptyList<ChatMessage>()
    var meError: Exception? = null
    var loginError: Exception? = null
    var scoreError: Exception? = null
    var chatError: Exception? = null
    var statusError: Exception? = null

    var loggedInAs: String? = null
    var loggedOut = false
    val submitted = mutableListOf<Long>()
    var lastSent: ChatMessage? = null
    var boardCalls = 0
    var chatCalls = 0
    var statusCalls = 0
    private var nextId = 100

    override suspend fun me(): String {
        meError?.let { throw it }
        return player ?: throw ApiException(401, "log in first")
    }

    override suspend fun login(name: String): String {
        loginError?.let { throw it }
        loggedInAs = name
        player = name
        return name
    }

    override suspend fun logout() {
        loggedOut = true
        player = null
    }

    override suspend fun leaderboard(): Leaderboard {
        boardCalls++
        return board
    }

    override suspend fun submitScore(score: Long): ScoreResult {
        scoreError?.let { throw it }
        submitted += score
        return ScoreResult(score, 1)
    }

    override suspend fun chat(): List<ChatMessage> {
        chatCalls++
        return history
    }

    override suspend fun sendChat(text: String): ChatMessage {
        chatError?.let { throw it }
        return ChatMessage("${nextId++}-0", player ?: "?", text, 0).also { lastSent = it }
    }

    override suspend fun status(): ServerStatus {
        statusCalls++
        statusError?.let { throw it }
        return ServerStatus("DistCache", "8.4.0", "2.1.0", 0.12)
    }
}
