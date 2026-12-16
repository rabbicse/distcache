// Talks to DistCache's protobuf port with typed requests: Set with a time to
// live, Get, Incr, MGet and Delete. Connects to 127.0.0.1:6390, or to
// DISTCACHE_PB_ADDR (host:port), and sends AUTH first when DISTCACHE_PASSWORD is set.
package dev.distcache.example;

import com.google.protobuf.ByteString;
import distcache.v1.Distcache.Del;
import distcache.v1.Distcache.Get;
import distcache.v1.Distcache.Incr;
import distcache.v1.Distcache.MGet;
import distcache.v1.Distcache.Reply;
import distcache.v1.Distcache.Request;
import distcache.v1.Distcache.Ttl;
import java.io.BufferedInputStream;
import java.io.BufferedOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.Socket;
import java.util.stream.Collectors;

public final class Main {
  private final OutputStream out;
  private final InputStream in;

  private Main(Socket socket) throws IOException {
    out = new BufferedOutputStream(socket.getOutputStream());
    in = new BufferedInputStream(socket.getInputStream());
  }

  /** Sends AUTH with the password and fails if the server refuses it. */
  private void authenticate(String password) throws IOException {
    Request.newBuilder().addArgs(b("AUTH")).addArgs(b(password)).build().writeDelimitedTo(out);
    out.flush();
    Reply reply = Reply.parseDelimitedFrom(in);
    if (reply == null) {
      throw new IOException("connection closed");
    }
    if (reply.hasError()) {
      throw new IOException("AUTH failed: " + reply.getError().toStringUtf8());
    }
  }

  /** Sends one request and reads its reply. */
  private Reply call(String name, Request request) throws IOException {
    request.writeDelimitedTo(out);
    out.flush();
    Reply reply = Reply.parseDelimitedFrom(in);
    if (reply == null) {
      throw new IOException("connection closed");
    }
    if (reply.hasError()) {
      throw new IOException(name + ": " + reply.getError().toStringUtf8());
    }
    System.out.printf("%-30s %s%n", name, show(reply));
    return reply;
  }

  /** Renders a reply for printing. */
  private static String show(Reply r) {
    switch (r.getValueCase()) {
      case SIMPLE_STRING:
        return r.getSimpleString().toStringUtf8();
      case BULK_STRING:
        return "\"" + r.getBulkString().toStringUtf8() + "\"";
      case INTEGER:
        return Long.toString(r.getInteger());
      case NULL:
        return "(nil)";
      case ARRAY:
        return r.getArray().getItemsList().stream().map(Main::show)
            .collect(Collectors.joining(", ", "[", "]"));
      default:
        return r.toString();
    }
  }

  private static ByteString b(String s) {
    return ByteString.copyFromUtf8(s);
  }

  public static void main(String[] args) throws IOException {
    String addr = System.getenv().getOrDefault("DISTCACHE_PB_ADDR", "127.0.0.1:6390");
    int colon = addr.lastIndexOf(':');
    try (Socket socket = new Socket(addr.substring(0, colon), Integer.parseInt(addr.substring(colon + 1)))) {
      Main c = new Main(socket);
      String password = System.getenv("DISTCACHE_PASSWORD");
      if (password != null && !password.isEmpty()) {
        c.authenticate(password);
      }
      c.call("Set greeting (60 s)", Request.newBuilder()
          .setSet(distcache.v1.Distcache.Set.newBuilder()
              .setKey(b("greeting")).setValue(b("hello")).setTtlMs(60_000))
          .build());
      c.call("Get greeting", Request.newBuilder().setGet(Get.newBuilder().setKey(b("greeting"))).build());
      c.call("Ttl greeting", Request.newBuilder().setTtl(Ttl.newBuilder().setKey(b("greeting"))).build());
      c.call("Incr visits", Request.newBuilder().setIncr(Incr.newBuilder().setKey(b("visits"))).build());
      c.call("MGet greeting visits missing", Request.newBuilder()
          .setMget(MGet.newBuilder().addKeys(b("greeting")).addKeys(b("visits")).addKeys(b("missing")))
          .build());
      c.call("Delete greeting visits", Request.newBuilder()
          .setDelete(Del.newBuilder().addKeys(b("greeting")).addKeys(b("visits")))
          .build());
      // Any other command goes in args.
      c.call("args: PING", Request.newBuilder().addArgs(b("PING")).build());
    }
  }
}
