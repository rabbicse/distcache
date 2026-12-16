// MainActivity: runs each gateway call once and shows a log. No layout file:
// the screen is one scrolling TextView.
package dev.distcache.gatewaydemo

import android.app.Activity
import android.os.Bundle
import android.widget.ScrollView
import android.widget.TextView
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.async
import kotlinx.coroutines.launch

class MainActivity : Activity() {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
    private lateinit var out: TextView

    private fun log(line: String) {
        out.append(line + "\n")
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        out = TextView(this).apply { setPadding(32, 32, 32, 32); setTextIsSelectable(true) }
        setContentView(ScrollView(this).apply { addView(out) })
        if (BuildConfig.GATEWAY_TOKEN.isEmpty()) {
            log("Set GATEWAY_TOKEN (and GATEWAY_URL) in gradle.properties; see README.md")
            return
        }
        scope.launch {
            try {
                val client = GatewayClient.create(applicationContext, BuildConfig.GATEWAY_URL, BuildConfig.GATEWAY_TOKEN)
                client.put("greeting", "hello from Android".toByteArray(), ttlSeconds = 300)
                log("OK put")
                log("OK get: ${client.get("greeting")}")
                log("OK incr: ${client.incr("visits")}")
                log("OK mget: ${client.mget(listOf("greeting", "visits", "missing"))}")
                val batch = client.batch(
                    listOf(BatchOp.Incr("visits", by = 2), BatchOp.MGet(listOf("greeting", "missing")), BatchOp.Delete("nothing")),
                    GatewayFormat.PROTOBUF,
                )
                log("OK batch (protobuf): ${batch.map { it.outcome }}")
                val first = async { client.subscribe("room").first() }
                delay(500) // let the stream open before publishing
                log("OK publish, receivers: ${client.publish("room", "hi from Android".toByteArray())}")
                val m = first.await()
                log("OK message on ${m.channel}: ${m.data}")
                log("OK delete: ${client.delete("greeting")}")
            } catch (e: Exception) {
                log("FAILED: $e")
            }
        }
    }

    override fun onDestroy() {
        scope.cancel()
        super.onDestroy()
    }
}
