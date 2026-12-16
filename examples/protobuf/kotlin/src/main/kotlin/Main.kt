// Talks to DistCache's protobuf port with typed requests: Set with a time to
// live, Get, Ttl, Incr, MGet, Delete, and one command sent as args. Connects to
// 127.0.0.1:6390, or to DISTCACHE_PB_ADDR (host:port), and sends AUTH first when
// DISTCACHE_PASSWORD is set.
import com.google.protobuf.ByteString
import distcache.v1.Distcache.Del
import distcache.v1.Distcache.Get
import distcache.v1.Distcache.Incr
import distcache.v1.Distcache.MGet
import distcache.v1.Distcache.Reply
import distcache.v1.Distcache.Request
import distcache.v1.Distcache.Ttl
import java.io.BufferedInputStream
import java.io.BufferedOutputStream
import java.io.IOException
import java.net.Socket
import kotlin.system.exitProcess
// Set would clash with kotlin.collections.Set.
import distcache.v1.Distcache.Set as PbSet

/** Sends one length-prefixed Request at a time and reads its Reply. */
class Client(socket: Socket) {
    private val out = BufferedOutputStream(socket.getOutputStream())
    private val input = BufferedInputStream(socket.getInputStream())

    /** Sends AUTH with the password and fails if the server refuses it. */
    fun authenticate(password: String) {
        Request.newBuilder().addArgs(b("AUTH")).addArgs(b(password)).build().writeDelimitedTo(out)
        out.flush()
        val reply = Reply.parseDelimitedFrom(input) ?: throw IOException("connection closed")
        if (reply.hasError()) {
            throw IOException("AUTH failed: ${reply.error.toStringUtf8()}")
        }
    }

    fun call(name: String, request: Request): Reply {
        request.writeDelimitedTo(out)
        out.flush()
        val reply = Reply.parseDelimitedFrom(input) ?: throw IOException("connection closed")
        if (reply.hasError()) {
            throw IOException("$name: ${reply.error.toStringUtf8()}")
        }
        println("%-30s %s".format(name, show(reply)))
        return reply
    }
}

/** Renders a reply for printing. */
fun show(r: Reply): String = when (r.valueCase) {
    Reply.ValueCase.SIMPLE_STRING -> r.simpleString.toStringUtf8()
    Reply.ValueCase.BULK_STRING -> "\"" + r.bulkString.toStringUtf8() + "\""
    Reply.ValueCase.INTEGER -> r.integer.toString()
    Reply.ValueCase.NULL -> "(nil)"
    Reply.ValueCase.ARRAY -> r.array.itemsList.joinToString(", ", "[", "]") { show(it) }
    else -> r.toString()
}

fun b(s: String): ByteString = ByteString.copyFromUtf8(s)

fun main() {
    val addr = System.getenv("DISTCACHE_PB_ADDR") ?: "127.0.0.1:6390"
    val colon = addr.lastIndexOf(':')
    try {
        Socket(addr.substring(0, colon), addr.substring(colon + 1).toInt()).use { socket ->
            val c = Client(socket)
            System.getenv("DISTCACHE_PASSWORD")?.takeIf { it.isNotEmpty() }?.let { c.authenticate(it) }
            c.call("Set greeting (60 s)", Request.newBuilder()
                .setSet(PbSet.newBuilder().setKey(b("greeting")).setValue(b("hello")).setTtlMs(60_000))
                .build())
            c.call("Get greeting", Request.newBuilder().setGet(Get.newBuilder().setKey(b("greeting"))).build())
            c.call("Ttl greeting", Request.newBuilder().setTtl(Ttl.newBuilder().setKey(b("greeting"))).build())
            c.call("Incr visits", Request.newBuilder().setIncr(Incr.newBuilder().setKey(b("visits"))).build())
            c.call("MGet greeting visits missing", Request.newBuilder()
                .setMget(MGet.newBuilder().addKeys(b("greeting")).addKeys(b("visits")).addKeys(b("missing")))
                .build())
            // The delete operation is the field "delete" (setDelete); the message is Del.
            c.call("Delete greeting visits", Request.newBuilder()
                .setDelete(Del.newBuilder().addKeys(b("greeting")).addKeys(b("visits")))
                .build())
            // Any other command goes in args.
            c.call("args: PING", Request.newBuilder().addArgs(b("PING")).build())
        }
    } catch (e: IOException) {
        System.err.println(e.message)
        exitProcess(1)
    }
}
