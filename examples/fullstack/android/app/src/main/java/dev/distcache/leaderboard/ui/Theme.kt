// Theme.kt: the dark cyan and violet palette of the React app, as a Material 3 theme.
package dev.distcache.leaderboard.ui

import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color

object Palette {
    val Background = Color(0xFF0A0A0C)
    val Card = Color(0xFF141418)
    val CardAlt = Color(0xFF18181D)
    val Line = Color(0xFF26262D)
    val Text = Color(0xFFE7E7EA)
    val Muted = Color(0xFF8B8B95)
    val Cyan = Color(0xFF22D3EE)
    val Violet = Color(0xFFA78BFA)
    val Error = Color(0xFFF87171)
    val Offline = Color(0xFF52525B)
    val Footer = Color(0xFF0E0E11)
}

private val colors = darkColorScheme(
    primary = Palette.Cyan,
    onPrimary = Palette.Background,
    secondary = Palette.Violet,
    onSecondary = Palette.Background,
    background = Palette.Background,
    onBackground = Palette.Text,
    surface = Palette.Background,
    onSurface = Palette.Text,
    surfaceContainer = Palette.Card,
    surfaceVariant = Palette.Card,
    onSurfaceVariant = Palette.Muted,
    outline = Palette.Line,
    outlineVariant = Palette.Line,
    error = Palette.Error,
)

@Composable
fun LeaderboardTheme(content: @Composable () -> Unit) {
    MaterialTheme(colorScheme = colors, content = content)
}
