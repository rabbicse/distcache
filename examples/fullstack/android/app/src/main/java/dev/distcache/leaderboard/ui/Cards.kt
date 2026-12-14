// Cards.kt: the small building blocks the screens share: the bordered card,
// its uppercase heading, and the muted, error and success lines.
package dev.distcache.leaderboard.ui

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

@Composable
fun SectionCard(title: String, modifier: Modifier = Modifier, content: @Composable ColumnScope.() -> Unit) {
    Surface(
        modifier = modifier.fillMaxWidth(),
        color = Palette.Card,
        shape = RoundedCornerShape(12.dp),
        border = BorderStroke(1.dp, Palette.Line),
    ) {
        Column(Modifier.padding(16.dp)) {
            Text(
                title.uppercase(),
                modifier = Modifier.padding(bottom = 12.dp).semantics { heading() },
                color = Palette.Muted,
                style = MaterialTheme.typography.labelLarge,
                fontWeight = FontWeight.SemiBold,
                letterSpacing = 1.sp,
            )
            content()
        }
    }
}

@Composable
fun MutedText(text: String, modifier: Modifier = Modifier) {
    Text(text, modifier.padding(top = 8.dp), color = Palette.Muted, style = MaterialTheme.typography.bodySmall)
}

/** An error line; screen readers announce it when it appears. */
@Composable
fun ErrorText(text: String) {
    Text(
        text,
        Modifier.padding(top = 8.dp).semantics { liveRegion = LiveRegionMode.Polite },
        color = Palette.Error,
        style = MaterialTheme.typography.bodyMedium,
    )
}

@Composable
fun SuccessText(text: String) {
    Text(
        text,
        Modifier.padding(top = 8.dp).semantics { liveRegion = LiveRegionMode.Polite },
        color = Palette.Cyan,
        style = MaterialTheme.typography.bodyMedium,
    )
}
