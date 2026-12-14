// MainScreen.kt: the logged-in screen: who is playing, the score form, the
// top 10 with the player's own rank, and the chat.
package dev.distcache.leaderboard.ui

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.dp
import dev.distcache.leaderboard.data.ChatMessage
import dev.distcache.leaderboard.data.Leaderboard
import java.text.NumberFormat
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle

@Composable
fun MainScreen(
    state: UiState,
    onScoreChange: (String) -> Unit,
    onSubmitScore: () -> Unit,
    onChatChange: (String) -> Unit,
    onSendChat: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val player = (state.session as? Session.LoggedIn)?.name
    LazyColumn(
        modifier.imePadding(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(16.dp),
    ) {
        if (player != null) {
            item(key = "player") {
                Text(
                    buildAnnotatedString {
                        append("Playing as ")
                        withStyle(SpanStyle(fontWeight = FontWeight.Bold)) { append(player) }
                    },
                    color = Palette.Muted,
                )
            }
        }
        item(key = "score") { ScoreCard(state, onScoreChange, onSubmitScore) }
        item(key = "board") { LeaderboardCard(state.board, player) }
        item(key = "chat") { ChatCard(state, onChatChange, onSendChat) }
    }
}

@Composable
private fun ScoreCard(state: UiState, onScoreChange: (String) -> Unit, onSubmit: () -> Unit) {
    val numbers = rememberNumberFormat()
    val canSubmit = state.scoreInput.isNotEmpty() && !state.submittingScore
    SectionCard("Submit a score") {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            OutlinedTextField(
                value = state.scoreInput,
                onValueChange = onScoreChange,
                modifier = Modifier.weight(1f),
                label = { Text("Score") },
                placeholder = { Text("0 to 1,000,000") },
                singleLine = true,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number, imeAction = ImeAction.Send),
                keyboardActions = KeyboardActions(onSend = { if (canSubmit) onSubmit() }),
            )
            Button(onClick = onSubmit, enabled = canSubmit) {
                if (state.submittingScore) CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp)
                else Text("Submit")
            }
        }
        MutedText("Only your best score counts (ZADD GT). 5 submits per 10 seconds.")
        when (val note = state.scoreNote) {
            is ScoreNote.Saved -> SuccessText("Your best is ${numbers.format(note.best)}, rank #${note.rank}.")
            is ScoreNote.Failed -> ErrorText(note.text)
            null -> {}
        }
    }
}

/** The top 10 (ZREVRANGE WITHSCORES) plus the viewer's own rank (ZREVRANK). */
@Composable
private fun LeaderboardCard(board: Leaderboard, player: String?) {
    val numbers = rememberNumberFormat()
    SectionCard("Top 10") {
        if (board.top.isEmpty()) {
            MutedText("No scores yet. Be the first.", Modifier.padding(top = 0.dp))
        }
        board.top.forEachIndexed { i, e ->
            val isMe = e.name == player
            val shape = RoundedCornerShape(6.dp)
            Row(
                Modifier
                    .fillMaxWidth()
                    .background(if (i % 2 == 0) Palette.CardAlt else Palette.Card, shape)
                    .then(if (isMe) Modifier.border(BorderStroke(1.dp, Palette.Violet), shape) else Modifier)
                    .padding(horizontal = 8.dp, vertical = 6.dp)
                    .semantics(mergeDescendants = true) {
                        contentDescription = "Rank ${e.rank}, ${e.name}, ${numbers.format(e.score)}" + if (isMe) ", you" else ""
                    },
            ) {
                Text(e.rank.toString(), Modifier.width(32.dp), color = Palette.Muted)
                Text(e.name, Modifier.weight(1f), fontWeight = if (isMe) FontWeight.Bold else null)
                Text(numbers.format(e.score), color = Palette.Cyan, style = MaterialTheme.typography.bodyMedium.copy(fontFeatureSettings = "tnum"))
            }
        }
        board.me?.let { me ->
            Text(
                "You are #${me.rank} with ${numbers.format(me.score)}",
                Modifier.padding(top = 12.dp),
                color = Palette.Violet,
            )
        }
    }
}

/** Chat history comes from XREVRANGE; new lines arrive over the event stream. Newest first. */
@Composable
private fun ChatCard(state: UiState, onChatChange: (String) -> Unit, onSend: () -> Unit) {
    val canSend = state.chatInput.isNotBlank() && !state.sendingChat
    SectionCard("Chat") {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            OutlinedTextField(
                value = state.chatInput,
                onValueChange = onChatChange,
                modifier = Modifier.weight(1f),
                label = { Text("Message") },
                placeholder = { Text("Say something") },
                singleLine = true,
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                keyboardActions = KeyboardActions(onSend = { if (canSend) onSend() }),
            )
            Button(onClick = onSend, enabled = canSend) {
                if (state.sendingChat) CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp)
                else Text("Send")
            }
        }
        state.chatError?.let { ErrorText(it) }
        if (state.messages.isEmpty()) MutedText("No messages yet.")
        state.messages.forEachIndexed { i, m ->
            if (i == 0) HorizontalDivider(Modifier.padding(top = 12.dp), color = Palette.Line)
            ChatLine(m)
            HorizontalDivider(color = Palette.Line)
        }
    }
}

@Composable
private fun ChatLine(m: ChatMessage) {
    val time = remember(m.ts) { timeFormat.format(Instant.ofEpochMilli(m.ts).atZone(ZoneId.systemDefault())) }
    Text(
        buildAnnotatedString {
            withStyle(SpanStyle(color = Palette.Muted, fontSize = MaterialTheme.typography.bodySmall.fontSize)) { append(time) }
            append("  ")
            withStyle(SpanStyle(fontWeight = FontWeight.Bold)) { append(m.name) }
            append(" ")
            append(m.text)
        },
        Modifier.padding(vertical = 6.dp),
    )
}

private val timeFormat: DateTimeFormatter = DateTimeFormatter.ofLocalizedTime(FormatStyle.SHORT)

@Composable
private fun rememberNumberFormat(): NumberFormat = remember { NumberFormat.getIntegerInstance() }
