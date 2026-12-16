// Runs a short tour of common Redis features against a DistCache server using
// Lettuce with Kotlin coroutines. Prints "OK <step>" per check and exits 1 on the
// first failure.
import io.lettuce.core.RedisClient
import io.lettuce.core.RedisURI
import io.lettuce.core.ScriptOutputType
import io.lettuce.core.SetArgs
import io.lettuce.core.api.coroutines
import io.lettuce.core.api.coroutines.RedisCoroutinesCommands
import io.lettuce.core.ExperimentalLettuceCoroutinesApi
import kotlinx.coroutines.future.await
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.reactive.asFlow
import kotlinx.coroutines.reactive.awaitFirstOrNull
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlin.system.exitProcess

private val KEYS = arrayOf("ex:kt:str", "ex:kt:hash", "ex:kt:list", "ex:kt:set", "ex:kt:zset", "ex:kt:counter")

private fun <T> expect(got: T, want: T) {
    if (got != want) error("got $got, want $want")
}

@OptIn(ExperimentalLettuceCoroutinesApi::class)
fun main() = runBlocking {
    val addr = System.getenv("DISTCACHE_ADDR")?.takeIf { it.isNotEmpty() } ?: "localhost:7390"
    val password = System.getenv("DISTCACHE_PASSWORD")?.takeIf { it.isNotEmpty() }
    val uri = RedisURI.builder(RedisURI.create("redis://$addr"))
        .apply { if (password != null) withPassword(password.toCharArray()) }
        .build()
    val client = RedisClient.create(uri)
    val conn = client.connect()
    val redis: RedisCoroutinesCommands<String, String> = conn.coroutines()

    // Runs one check, printing OK or exiting with FAIL.
    suspend fun step(name: String, body: suspend () -> Unit) {
        try {
            body()
            println("OK $name")
        } catch (e: Throwable) {
            System.err.println("FAIL $name: ${e.message ?: e}")
            runCatching { redis.del(*KEYS) }
            conn.close()
            client.shutdown()
            exitProcess(1)
        }
    }

    step("ping") {
        expect(redis.ping(), "PONG")
        val version = redis.info("server")?.lineSequence()
            ?.firstOrNull { it.startsWith("redis_version:") }?.substringAfter(':')
        System.err.println("  redis_version $version")
    }

    redis.del(*KEYS)

    step("string+ttl") {
        redis.set("ex:kt:str", "hello", SetArgs.Builder.ex(10))
        expect(redis.get("ex:kt:str"), "hello")
        if ((redis.ttl("ex:kt:str") ?: -1) <= 0) error("missing TTL")
    }

    step("data types") {
        redis.hset("ex:kt:hash", mapOf("name" to "ann", "age" to "30"))
        redis.rpush("ex:kt:list", "a", "b", "c")
        redis.sadd("ex:kt:set", "x", "y", "x")
        redis.zadd("ex:kt:zset", 2.0, "bob")
        redis.zadd("ex:kt:zset", 1.0, "amy")
        expect(redis.hget("ex:kt:hash", "name"), "ann")
        expect(redis.lrange("ex:kt:list", 0, -1).toList(), listOf("a", "b", "c"))
        expect(redis.scard("ex:kt:set"), 2L)
        expect(redis.zrange("ex:kt:zset", 0, -1).toList(), listOf("amy", "bob"))
    }

    step("pipeline") {
        // Pipelining in Lettuce means turning auto-flush off, queueing commands on the
        // async API, and flushing once. The futures then complete from one round trip.
        val async = conn.async()
        conn.setAutoFlushCommands(false)
        val futures = try {
            List(100) { async.incr("ex:kt:counter") }.also { conn.flushCommands() }
        } finally {
            conn.setAutoFlushCommands(true)
        }
        futures.forEach { it.await() }
        expect(redis.get("ex:kt:counter"), "100")
    }

    step("multi/exec") {
        // Inside MULTI the command futures complete only at EXEC, so queue them
        // without awaiting and read the replies from the transaction result.
        val async = conn.async()
        async.multi().await()
        async.incr("ex:kt:counter")
        async.incr("ex:kt:counter")
        val result = async.exec().await()
        if (result.wasDiscarded()) error("transaction discarded")
        expect(result.get<Long>(1), 102L)
    }

    step("lua") {
        val v = redis.eval<Long>("return redis.call('INCRBY', KEYS[1], ARGV[1])", ScriptOutputType.INTEGER, arrayOf("ex:kt:counter"), "8")
        expect(v, 110L)
    }

    step("pubsub") {
        // A subscribed connection is dedicated to pub/sub, so it is a separate connection.
        val subConn = client.connectPubSub()
        try {
            val reactive = subConn.reactive()
            reactive.subscribe("ex:kt:news").awaitFirstOrNull()
            // The message stream is hot: start collecting before publishing, or the
            // message can arrive with nobody listening.
            val msg = withTimeout(5_000) {
                val received = async(start = CoroutineStart.UNDISPATCHED) {
                    reactive.observeChannels().asFlow().first()
                }
                redis.publish("ex:kt:news", "hi")
                received.await()
            }
            expect(msg.message, "hi")
        } finally {
            subConn.close()
        }
    }

    redis.del(*KEYS)
    conn.close()
    client.shutdown()
}
