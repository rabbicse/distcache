// Talks to DistCache's protobuf port with typed requests.
//
// Set with a time to live, Get, Ttl, Incr, MGet and Delete, then one command
// sent as args. Connects to 127.0.0.1:6390, or to DISTCACHE_PB_ADDR
// (host:port), and sends AUTH first when DISTCACHE_PASSWORD is set. The message classes are generated from proto/distcache.proto at
// build time (Grpc.Tools) into the namespace Distcache.V1.
using System.Net.Sockets;
using Google.Protobuf;
using Pb = Distcache.V1;

var addr = Environment.GetEnvironmentVariable("DISTCACHE_PB_ADDR") is { Length: > 0 } a ? a : "127.0.0.1:6390";
var colon = addr.LastIndexOf(':');
using var tcp = new TcpClient();
tcp.Connect(addr[..colon], int.Parse(addr[(colon + 1)..]));
using NetworkStream stream = tcp.GetStream();

static ByteString B(string s) => ByteString.CopyFromUtf8(s);

// Call sends one length-prefixed Request and reads its Reply. WriteDelimitedTo
// and MergeDelimitedFrom write and read the varint length the port expects;
// the read takes exactly one message and no more, so the stream can be reused.
Pb.Reply Call(string name, Pb.Request request)
{
    request.WriteDelimitedTo(stream);
    stream.Flush();
    var reply = new Pb.Reply();
    reply.MergeDelimitedFrom(stream);
    if (reply.ValueCase == Pb.Reply.ValueOneofCase.Error)
    {
        Console.Error.WriteLine($"{name}: {reply.Error.ToStringUtf8()}");
        Environment.Exit(1);
    }
    Console.WriteLine($"{name,-30} {Show(reply)}");
    return reply;
}

// Authenticate sends AUTH as a generic command and exits if the server refuses it.
void Authenticate(string password)
{
    new Pb.Request { Args = { B("AUTH"), B(password) } }.WriteDelimitedTo(stream);
    stream.Flush();
    var reply = new Pb.Reply();
    reply.MergeDelimitedFrom(stream);
    if (reply.ValueCase == Pb.Reply.ValueOneofCase.Error)
    {
        Console.Error.WriteLine($"AUTH failed: {reply.Error.ToStringUtf8()}");
        Environment.Exit(1);
    }
}

// Show renders a reply for printing.
static string Show(Pb.Reply r) => r.ValueCase switch
{
    Pb.Reply.ValueOneofCase.SimpleString => r.SimpleString.ToStringUtf8(),
    Pb.Reply.ValueOneofCase.BulkString => "\"" + r.BulkString.ToStringUtf8() + "\"",
    Pb.Reply.ValueOneofCase.Integer => r.Integer.ToString(),
    Pb.Reply.ValueOneofCase.Null => "(nil)",
    Pb.Reply.ValueOneofCase.Array => "[" + string.Join(", ", r.Array.Items.Select(Show)) + "]",
    _ => r.ToString(),
};

if (Environment.GetEnvironmentVariable("DISTCACHE_PASSWORD") is { Length: > 0 } password)
{
    Authenticate(password);
}

Call("Set greeting (60 s)", new Pb.Request
{
    Set = new Pb.Set { Key = B("greeting"), Value = B("hello"), TtlMs = 60_000 },
});
Call("Get greeting", new Pb.Request { Get = new Pb.Get { Key = B("greeting") } });
Call("Ttl greeting", new Pb.Request { Ttl = new Pb.Ttl { Key = B("greeting") } });
Call("Incr visits", new Pb.Request { Incr = new Pb.Incr { Key = B("visits") } });
Call("MGet greeting visits missing", new Pb.Request
{
    Mget = new Pb.MGet { Keys = { B("greeting"), B("visits"), B("missing") } },
});
// The delete operation is the field Delete (the message is Del).
Call("Delete greeting visits", new Pb.Request
{
    Delete = new Pb.Del { Keys = { B("greeting"), B("visits") } },
});
// Any other command goes in args.
Call("args: PING", new Pb.Request { Args = { B("PING") } });
