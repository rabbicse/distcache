// Talk to DistCache's protobuf port with typed requests.
// Set with a time to live, Get, Ttl, Incr, MGet and Delete, then one command
// sent as args. Connects to 127.0.0.1:6390, or to DISTCACHE_PB_ADDR
// (host:port), and sends AUTH first when DISTCACHE_PASSWORD is set. protobufjs reads proto/distcache.proto when the program starts,
// so there is no generated code and no build step.
import net from "node:net";
import path from "node:path";
import { fileURLToPath } from "node:url";
import protobuf from "protobufjs";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const root = await protobuf.load(path.join(HERE, "..", "..", "..", "proto", "distcache.proto"));
const Request = root.lookupType("distcache.v1.Request");
const Reply = root.lookupType("distcache.v1.Reply");

// A decoded Reply: `value` names the field that is set (oneofs: true).
interface ReplyObject {
  value: string;
  simpleString?: Buffer;
  error?: Buffer;
  integer?: number;
  bulkString?: Buffer;
  array?: { items?: ReplyObject[] };
}

const bytes = (...s: string[]): Buffer[] => s.map((x) => Buffer.from(x));

/** Reads exact byte counts from a socket. */
class Reader {
  private buf = Buffer.alloc(0);
  private waiter: (() => void) | null = null;
  private closed = false;

  constructor(sock: net.Socket) {
    sock.on("data", (d) => {
      this.buf = Buffer.concat([this.buf, d]);
      this.wake();
    });
    const close = () => {
      this.closed = true;
      this.wake();
    };
    sock.on("end", close);
    sock.on("close", close);
    sock.on("error", close);
  }

  private wake(): void {
    const w = this.waiter;
    this.waiter = null;
    w?.();
  }

  async exact(n: number): Promise<Buffer> {
    while (this.buf.length < n) {
      if (this.closed) throw new Error("connection closed");
      await new Promise<void>((resolve) => (this.waiter = resolve));
    }
    const out = this.buf.subarray(0, n);
    this.buf = this.buf.subarray(n);
    return out;
  }

  async varint(): Promise<number> {
    let shift = 0;
    let value = 0;
    for (;;) {
      const b = (await this.exact(1))[0];
      value += (b & 0x7f) * 2 ** shift;
      if (b < 0x80) return value;
      shift += 7;
    }
  }
}

/** Sends one length-prefixed Request at a time and reads its Reply. */
class Client {
  private constructor(private sock: net.Socket, private reader: Reader) {}

  static async connect(addr: string): Promise<Client> {
    const i = addr.lastIndexOf(":");
    const sock = net.connect({ host: addr.slice(0, i), port: Number(addr.slice(i + 1)) });
    sock.setNoDelay(true);
    await new Promise<void>((resolve, reject) => {
      sock.once("connect", resolve);
      sock.once("error", reject);
    });
    return new Client(sock, new Reader(sock));
  }

  /** Sends one request and returns its decoded reply. */
  private async roundTrip(request: object): Promise<ReplyObject> {
    // encodeDelimited writes the varint length in front, as the port expects.
    this.sock.write(Request.encodeDelimited(Request.fromObject(request)).finish());
    const size = await this.reader.varint();
    return Reply.toObject(Reply.decode(await this.reader.exact(size)), {
      oneofs: true,
      longs: Number,
      bytes: Buffer,
    }) as ReplyObject;
  }

  /** Sends AUTH with the password and exits if the server refuses it. */
  async authenticate(password: string): Promise<void> {
    const reply = await this.roundTrip({ args: bytes("AUTH", password) });
    if (reply.value === "error") {
      console.error(`AUTH failed: ${reply.error}`);
      process.exit(1);
    }
  }

  async call(name: string, request: object): Promise<void> {
    const reply = await this.roundTrip(request);
    if (reply.value === "error") {
      console.error(`${name}: ${reply.error}`);
      process.exit(1);
    }
    console.log(`${name.padEnd(30)} ${show(reply)}`);
  }

  close(): void {
    this.sock.end();
  }
}

/** Renders a reply for printing. */
function show(r: ReplyObject): string {
  switch (r.value) {
    case "simpleString":
      return String(r.simpleString);
    case "bulkString":
      return JSON.stringify(String(r.bulkString));
    case "integer":
      return String(r.integer);
    case "null":
      return "(nil)";
    case "array":
      return "[" + (r.array?.items ?? []).map(show).join(", ") + "]";
    default:
      return JSON.stringify(r);
  }
}

const c = await Client.connect(process.env.DISTCACHE_PB_ADDR ?? "127.0.0.1:6390");
if (process.env.DISTCACHE_PASSWORD) await c.authenticate(process.env.DISTCACHE_PASSWORD);
await c.call("Set greeting (60 s)", { set: { key: Buffer.from("greeting"), value: Buffer.from("hello"), ttlMs: 60_000 } });
await c.call("Get greeting", { get: { key: Buffer.from("greeting") } });
await c.call("Ttl greeting", { ttl: { key: Buffer.from("greeting") } });
await c.call("Incr visits", { incr: { key: Buffer.from("visits") } });
await c.call("MGet greeting visits missing", { mget: { keys: bytes("greeting", "visits", "missing") } });
await c.call("Delete greeting visits", { delete: { keys: bytes("greeting", "visits") } });
// Any other command goes in args.
await c.call("args: PING", { args: bytes("PING") });
c.close();
