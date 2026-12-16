// MainActivity.kt: the single activity. It hosts the Compose UI and keeps the
// live updates (event stream and status polling) running while it is started.
package dev.distcache.leaderboard

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import androidx.lifecycle.viewmodel.initializer
import androidx.lifecycle.viewmodel.viewModelFactory
import dev.distcache.leaderboard.ui.LeaderboardApp
import dev.distcache.leaderboard.ui.LeaderboardTheme
import dev.distcache.leaderboard.ui.LeaderboardViewModel
import kotlinx.coroutines.launch

class MainActivity : ComponentActivity() {
    private val viewModel: LeaderboardViewModel by viewModels {
        val container = (application as LeaderboardApplication).container
        viewModelFactory {
            initializer { LeaderboardViewModel(container.api, container.events, container.serverAddress) }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        lifecycleScope.launch {
            repeatOnLifecycle(Lifecycle.State.STARTED) { viewModel.liveUpdates() }
        }
        setContent {
            LeaderboardTheme {
                LeaderboardApp(viewModel)
            }
        }
    }
}
