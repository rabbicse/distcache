// StatusFooter.kt: the "served from DistCache" footer: a dot that is lit while
// the event stream is live, the server and its version, and the PING time
// backend-go measured (GET /api/status, polled every 5 s).
package dev.distcache.leaderboard.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.dp
import dev.distcache.leaderboard.data.ServerStatus
import java.util.Locale

@Composable
fun StatusFooter(status: ServerStatus?, error: String?, live: Boolean) {
    Column(Modifier.fillMaxWidth().background(Palette.Footer).navigationBarsPadding()) {
        HorizontalDivider(color = Palette.Line)
        Row(
            Modifier.padding(horizontal = 16.dp, vertical = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Box(
                Modifier
                    .size(8.dp)
                    .then(if (live) Modifier.shadow(6.dp, CircleShape, ambientColor = Palette.Cyan, spotColor = Palette.Cyan) else Modifier)
                    .background(if (live) Palette.Cyan else Palette.Offline, CircleShape)
                    .semantics { contentDescription = if (live) "Live" else "Reconnecting" },
            )
            Text(
                statusLine(status, error),
                color = Palette.Muted,
                style = MaterialTheme.typography.bodySmall,
            )
        }
    }
}

/** "Served from DistCache 2.1.0 (Redis 8.4.0) · PING 0.12 ms", or why there is no status yet. */
fun statusLine(status: ServerStatus?, error: String?): AnnotatedString = buildAnnotatedString {
    if (status == null) {
        append(error ?: "Connecting…")
        return@buildAnnotatedString
    }
    append("Served from ")
    withStyle(SpanStyle(color = Palette.Text, fontWeight = FontWeight.Bold)) { append(status.server) }
    status.distcacheVersion?.takeIf { it.isNotEmpty() }?.let { append(" $it") }
    append(" (Redis ${status.redisVersion}) · PING ${String.format(Locale.ROOT, "%.2f", status.pingMs)} ms")
}
