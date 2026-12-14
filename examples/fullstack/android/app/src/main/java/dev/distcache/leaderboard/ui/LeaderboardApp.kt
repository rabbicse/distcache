// LeaderboardApp.kt: the root composable. It picks the screen for the session
// (checking, login, or the main screen) and frames it with the top bar and the
// "served from DistCache" footer.
package dev.distcache.leaderboard.ui

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.withStyle
import androidx.lifecycle.compose.collectAsStateWithLifecycle

@Composable
fun LeaderboardApp(viewModel: LeaderboardViewModel) {
    val state by viewModel.state.collectAsStateWithLifecycle()
    val snackbar = remember { SnackbarHostState() }
    LaunchedEffect(state.notice) {
        state.notice?.let {
            snackbar.showSnackbar(it)
            viewModel.noticeShown()
        }
    }
    LeaderboardScaffold(
        state = state,
        snackbar = snackbar,
        onLogout = viewModel::logout,
    ) { modifier ->
        when (state.session) {
            Session.Checking -> Box(modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                CircularProgressIndicator()
            }
            Session.LoggedOut -> LoginScreen(
                state = state,
                onNameChange = viewModel::onNameChange,
                onLogin = viewModel::login,
                modifier = modifier,
            )
            is Session.LoggedIn -> MainScreen(
                state = state,
                onScoreChange = viewModel::onScoreChange,
                onSubmitScore = viewModel::submitScore,
                onChatChange = viewModel::onChatChange,
                onSendChat = viewModel::sendChat,
                modifier = modifier,
            )
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun LeaderboardScaffold(
    state: UiState,
    snackbar: SnackbarHostState,
    onLogout: () -> Unit,
    content: @Composable (Modifier) -> Unit,
) {
    Scaffold(
        topBar = {
            TopAppBar(
                title = { BrandTitle() },
                actions = {
                    if (state.session is Session.LoggedIn) TextButton(onClick = onLogout) { Text("Log out") }
                },
                colors = TopAppBarDefaults.topAppBarColors(containerColor = MaterialTheme.colorScheme.background),
            )
        },
        bottomBar = { StatusFooter(status = state.status, error = state.statusError, live = state.live) },
        snackbarHost = { SnackbarHost(snackbar) },
    ) { padding ->
        content(Modifier.padding(padding))
    }
}

/** "DistCache live leaderboard", the brand word in the cyan to violet gradient. */
@Composable
private fun BrandTitle() {
    Text(
        buildAnnotatedString {
            withStyle(SpanStyle(brush = Brush.horizontalGradient(listOf(Palette.Cyan, Palette.Violet)), fontWeight = FontWeight.Bold)) {
                append("DistCache")
            }
            append(" live leaderboard")
        },
        style = MaterialTheme.typography.titleLarge,
    )
}
