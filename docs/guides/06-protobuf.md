# Guide 6 — The protobuf port

DistCache can open a second port whose clients send and receive
[protobuf](https://protobuf.dev) messages instead of RESP, the Redis
protocol. The commands, the data and the replies are the same; only the
encoding on the wire differs. Redis clients keep using the ordinary port.

It is for programs that already speak protobuf and would rather not carry a
Redis client. **It is not a way to make the server faster** (section 6).

## 1. Enable it

It is off by default.

```sh
distcache-server --protobuf-port 6390
```

or in the config file:

```
protobuf-port 6390
```

It can only be set at startup. The server refuses to start if the port is
taken, or is the same as `port` or `web-port`.

## 2. The wire format

The schema is [proto/distcache.proto](../../proto/distcache.proto). In both
directions every message is preceded by its length as a varint (the framing of
Go's `protodelim` and Java's `writeDelimitedTo`).

```protobuf
message Request { repeated bytes args = 1; }   // "SET", "key", "value"

message Reply {
  oneof value {
    bytes simple_string = 1;       // "OK"
    bytes error = 2;               // "ERR ..."
    sint64 integer = 3;
    bytes bulk_string = 4;
    NullKind null = 5;
    Aggregate array = 6;           // Aggregate { repeated Reply items = 1; }
    Aggregate map_pairs = 7;       // 7 to 13 only after HELLO 3
    Aggregate set = 8;
    double double_value = 9;
    bool boolean = 10;
    Verbatim verbatim_string = 11;
    Aggregate push = 12;
    bytes big_number = 13;
  }
}
```

Requests may be pipelined; replies come back in order. As over RESP, some
commands send more than one reply (`SUBSCRIBE` to several channels), and
subscriptions, `MONITOR` and client-side caching send replies that answer no
request. `HELLO 3` switches the connection to the RESP3 reply types.

## 3. A minimal Go client

This one needs only the standard library. With generated code, use
`protodelim.MarshalTo` and `protodelim.UnmarshalFrom` from
`google.golang.org/protobuf/encoding/protodelim` instead, and raise
`UnmarshalOptions.MaxSize` (4 MiB by default) if your replies can be larger.

```go
package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
)

// request encodes one length-prefixed Request message.
func request(args ...string) []byte {
	var msg []byte
	for _, a := range args {
		msg = append(msg, 0x0A) // field 1 (args), length-delimited
		msg = binary.AppendUvarint(msg, uint64(len(a)))
		msg = append(msg, a...)
	}
	return append(binary.AppendUvarint(nil, uint64(len(msg))), msg...)
}

// reply reads one length-prefixed Reply message and returns the number of the
// field that is set and, for the string fields, its bytes.
func reply(r *bufio.Reader) (field int, value []byte, err error) {
	size, err := binary.ReadUvarint(r)
	if err != nil {
		return 0, nil, err
	}
	msg := make([]byte, size)
	if _, err := io.ReadFull(r, msg); err != nil {
		return 0, nil, err
	}
	if len(msg) < 2 {
		return 0, nil, fmt.Errorf("short reply")
	}
	field, value = int(msg[0]>>3), msg[1:]
	if msg[0]&7 == 2 { // length-delimited: skip the length
		_, n := binary.Uvarint(value)
		value = value[n:]
	}
	return field, value, nil
}

func main() {
	conn, err := net.Dial("tcp", "127.0.0.1:6390")
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	for _, cmd := range [][]string{{"SET", "greeting", "hello"}, {"GET", "greeting"}} {
		if _, err := conn.Write(request(cmd...)); err != nil {
			log.Fatal(err)
		}
		field, value, err := reply(r)
		if err != nil {
			log.Fatal(err)
		}
		// 1 simple string, 2 error, 4 bulk string; see distcache.proto.
		fmt.Printf("%s: field %d, %q\n", cmd[0], field, value)
	}
}
```

It prints:

```
SET: field 1, "OK"
GET: field 4, "hello"
```

With a password, send `AUTH` first, as any Redis client does.

## 4. Security

A protobuf connection is an ordinary client of the server. It goes through the
same accept loop and the same command path, so all of these apply exactly as on
the RESP port, and count the two ports together:

- `bind`, `protected-mode`, the password, ACL users and permissions, and the
  pacing of repeated `AUTH` failures;
- `maxclients`, `timeout`, `client-output-buffer-limit`,
  `proto-max-bulk-len`, and the small limits on clients that have not
  authenticated;
- `CLIENT PAUSE`, `CLIENT LIST` and `CLIENT KILL`, `MONITOR`, the slow log.

`client-query-buffer-limit` bounds one request message.

**There is no TLS**, as on the RESP port. Keep the port on a private network or
put a TLS proxy in front of it. No Unix socket is opened for protobuf.

**If you expose this port, set an output buffer limit for normal clients.** An
array, map or set reply is held whole in memory before it is sent (section 6),
and by default normal clients have no limit, so a few large `LRANGE`, `SMEMBERS`
or `KEYS` replies can use a great deal of memory. A client over the limit is
disconnected:

```
client-output-buffer-limit normal 256mb 128mb 60
```

Pick numbers above the largest reply your clients need. The setting covers both
ports.

## 5. What is refused

- `SYNC` and `PSYNC` reply with an error: what follows them is the replication
  stream, not replies. Replicas connect to the RESP port.
- A request with any field other than `args` is a protocol error. Unknown
  fields are not skipped, so that bytes of another protocol (an HTTP request a
  web page made a browser send, for instance) cannot pass for a command.
- Malformed or oversized input gets an `ERR Protocol error` reply and the
  connection is closed.

## 6. Performance

The server translates at the connection: each request is decoded from protobuf
into RESP and parsed as usual, and each RESP reply is parsed and re-encoded as
protobuf. This keeps one command path, with no cost to the RESP port, but it is
work added to the RESP path rather than work replacing it.

Server CPU time per request, measured on an Apple M1 (50 connections, 10,000
keys, median of 5 runs, client on the same machine):

| Test | Pipeline | Value | RESP | protobuf | Difference |
|---|---|---|---|---|---|
| GET | 1 | 3 B | 24.5 µs | 25.3 µs | +4% |
| GET | 1 | 1 KB | 25.8 µs | 26.7 µs | +4% |
| SET | 1 | 3 B | 25.4 µs | 26.0 µs | +5% |
| SET | 1 | 1 KB | 27.3 µs | 28.0 µs | +3% |
| GET | 16 | 3 B | 3.15 µs | 3.52 µs | +9% |
| GET | 16 | 1 KB | 4.16 µs | 4.48 µs | +8% |
| SET | 16 | 3 B | 3.35 µs | 3.78 µs | +12% |
| SET | 16 | 1 KB | 5.40 µs | 6.35 µs | +19% |

The benchmark client used about the same CPU for both formats (within 4%).
So **protobuf does not give better throughput**: it costs the server more per
request, most visibly with deep pipelines, where the system calls that dominate
a single request are shared by sixteen. The machine was busy with other work,
so the throughput figures of the same runs varied too much (up to 4x between
repetitions) to show a difference of this size; the CPU times above were stable
to within a few percent.

Measure it on your hardware:

```sh
distcache-bench -p 6379 -t set,get -P 16 -d 1024
distcache-bench --protobuf -p 6390 -t set,get -P 16 -d 1024
```

`--protobuf` runs the `ping`, `set`, `get` and `incr` tests.

One memory difference: an array, map or set reply has to be complete before it
can be sent, because a protobuf message starts with its length. Over RESP a
long `LRANGE` is sent in pieces as it is produced; over protobuf the server
holds it whole. It counts against `client-output-buffer-limit` while it is
held.
