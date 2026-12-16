"""Talk to DistCache's protobuf port with typed requests.

Set with a time to live, Get, Incr, MGet and Delete. Connects to
127.0.0.1:6390, or to DISTCACHE_PB_ADDR (host:port), and sends AUTH first when
DISTCACHE_PASSWORD is set. On first run it generates
distcache_pb2.py from proto/distcache.proto with grpcio-tools' bundled protoc.
"""

import os
import socket
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
PROTO_DIR = os.path.join(HERE, "..", "..", "..", "proto")


def generate():
    """Generate distcache_pb2.py beside this file if it is missing or stale."""
    proto = os.path.join(PROTO_DIR, "distcache.proto")
    out = os.path.join(HERE, "distcache_pb2.py")
    if os.path.exists(out) and os.path.getmtime(out) >= os.path.getmtime(proto):
        return
    from grpc_tools import protoc

    if protoc.main(["protoc", "-I" + PROTO_DIR, "--python_out=" + HERE, proto]) != 0:
        sys.exit("protoc failed")


generate()
import distcache_pb2 as pb  # noqa: E402  (generated above)


def write_varint(value):
    """Encode value as a protobuf varint."""
    out = bytearray()
    while value >= 0x80:
        out.append(value & 0x7F | 0x80)
        value >>= 7
    out.append(value)
    return bytes(out)


def read_exact(f, n):
    data = f.read(n)
    if len(data) != n:
        raise ConnectionError("connection closed")
    return data


def read_varint(f):
    shift = value = 0
    while True:
        b = read_exact(f, 1)[0]
        value |= (b & 0x7F) << shift
        if b < 0x80:
            return value
        shift += 7


def frame(message):
    """Serialize message with its length in front, as the port expects."""
    data = message.SerializeToString()
    return write_varint(len(data)) + data


def read_reply(f):
    """Read one length-prefixed Reply from the file f."""
    return pb.Reply.FromString(read_exact(f, read_varint(f)))


class Client:
    """Sends one length-prefixed Request at a time and reads its Reply."""

    def __init__(self, addr):
        host, port = addr.rsplit(":", 1)
        self.sock = socket.create_connection((host, int(port)))
        self.f = self.sock.makefile("rb")

    def authenticate(self, password):
        """Send AUTH with password and exit if the server refuses it."""
        self.sock.sendall(frame(pb.Request(args=[b"AUTH", password.encode()])))
        reply = read_reply(self.f)
        if reply.WhichOneof("value") == "error":
            sys.exit(f"AUTH failed: {reply.error.decode()}")

    def call(self, name, request):
        self.sock.sendall(frame(request))
        reply = read_reply(self.f)
        if reply.WhichOneof("value") == "error":
            sys.exit(f"{name}: {reply.error.decode()}")
        print(f"{name:30} {show(reply)}")
        return reply


def show(r):
    """Render a reply for printing."""
    kind = r.WhichOneof("value")
    if kind == "simple_string":
        return r.simple_string.decode()
    if kind == "bulk_string":
        return repr(r.bulk_string.decode())
    if kind == "integer":
        return str(r.integer)
    if kind == "null":
        return "(nil)"
    if kind == "array":
        return "[" + ", ".join(show(i) for i in r.array.items) + "]"
    return str(r)


def main():
    c = Client(os.environ.get("DISTCACHE_PB_ADDR", "127.0.0.1:6390"))
    password = os.environ.get("DISTCACHE_PASSWORD")
    if password:
        c.authenticate(password)
    c.call("Set greeting (60 s)",
           pb.Request(set=pb.Set(key=b"greeting", value=b"hello", ttl_ms=60_000)))
    c.call("Get greeting", pb.Request(get=pb.Get(key=b"greeting")))
    c.call("Ttl greeting", pb.Request(ttl=pb.Ttl(key=b"greeting")))
    c.call("Incr visits", pb.Request(incr=pb.Incr(key=b"visits")))
    c.call("MGet greeting visits missing",
           pb.Request(mget=pb.MGet(keys=[b"greeting", b"visits", b"missing"])))
    c.call("Delete greeting visits", pb.Request(delete=pb.Del(keys=[b"greeting", b"visits"])))
    # Any other command goes in args.
    c.call("args: PING", pb.Request(args=[b"PING"]))


if __name__ == "__main__":
    main()
