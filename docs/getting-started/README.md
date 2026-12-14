# Getting started with DistCache

DistCache is an in-memory server that stores data in RAM and answers
Redis commands, so any Redis client library can talk to it. It is written in
Go and is multi-threaded: each connection gets its own goroutine, the data is
split into 256 shards with a lock each, and Go's scheduler spreads the work
across all CPU cores. Redis runs commands on one thread. DistCache also has
vector sets, so it can store embeddings and find the nearest ones for AI
features such as semantic search.

You do not need to know Redis. This page takes you from nothing to a running
server, a few commands, the web console and a first client. Every step has the
exact command and what you should see. Times and numbers in the output will
differ on your machine.

**Contents**

1. [Install](#1-install)
2. [Start the server](#2-start-the-server)
3. [Try the first commands](#3-try-the-first-commands)
4. [Open the web console](#4-open-the-web-console)
5. [Passwords](#5-passwords)
6. [Where to go next](#6-where-to-go-next)
7. [Common problems](#7-common-problems)

## What you will use

| Name | What it is |
|---|---|
| `distcache-server` | The server. It listens on port **7390** for clients and on port **7380** for the web console. |
| `distcache-cli` | A command-line client. It works like `redis-cli`. |
| A client library | Code inside your program that talks to the server. Pick your language in [section 6](#6-where-to-go-next). |

The default port is 7390, not Redis's 6379, so DistCache and Redis can run
on the same machine.

## 1. Install

Pick one of the three ways. You need the server and `distcache-cli`.

### Option A: a release archive

1. Open <https://github.com/rabbicse/distcache/releases> and download the
   archive for your system. The names look like
   `distcache-<version>-<os>-<arch>.tar.gz` (`.zip` for Windows). The systems
   are `linux`, `darwin` (macOS) and `windows`, on `amd64` or `arm64`.
2. Unpack it and enter the folder. This example is for Linux on `amd64`;
   change the version and the system to match your download.

   ```sh
   tar -xzf distcache-2.1.0-linux-amd64.tar.gz
   cd distcache-2.1.0-linux-amd64
   ls
   ```

   You should see:

   ```text
   LICENSE  NOTICE  README.md  distcache-bench  distcache-cli  distcache-server  distcache.conf  distcache.service
   ```

   (`distcache.service` is in the Linux archives only.)
3. Check the server runs:

   ```sh
   ./distcache-server --version
   ```

   You should see a line like:

   ```text
   DistCache server v=2.1.0 redis-compat=8.4.0 go=go1.27.3
   ```

The rest of this page writes `./bin/distcache-server`. With an archive, use
`./distcache-server` instead.

### Option B: build from source

You need Go 1.27 or newer and `make`.

1. Get the code and build:

   ```sh
   git clone https://github.com/rabbicse/distcache
   cd distcache
   make build
   ```

   This writes three programs to `bin/`: `distcache-server`, `distcache-cli`
   and `distcache-bench`.
2. Check:

   ```sh
   ./bin/distcache-server --version
   ```

   ```text
   DistCache server v=2.1.0 redis-compat=8.4.0 go=go1.27.3
   ```

Without `make`, `go install` puts the two programs in `$(go env GOPATH)/bin`
(add that folder to your `PATH`):

```sh
go install github.com/rabbicse/distcache/src/cmd/distcache-server@latest
go install github.com/rabbicse/distcache/src/cmd/distcache-cli@latest
```

### Option C: Docker

1. Start the server in a container. The image keeps its data in `/data`, which
   the `-v` option stores in a Docker volume:

   ```sh
   docker run -d --name distcache \
     -p 127.0.0.1:7390:7390 \
     -v distcache-data:/data \
     ghcr.io/rabbicse/distcache:latest
   ```

   `127.0.0.1:` in `-p` makes the port reachable from your own machine only.
2. A container cannot tell your machine from a stranger, so the image runs
   with protected mode off and **makes its own password** on the first start.
   Read it from the log:

   ```sh
   docker logs distcache
   ```

   Look for the framed block and copy the 64-character password. It is
   shown once. [Section 5](#5-passwords) explains it.
3. Run the command-line client inside the container, and send the password:

   ```sh
   docker exec -it distcache /distcache-cli
   ```

   ```text
   127.0.0.1:7390> AUTH <the password you copied>
   OK
   ```

   The image has no shell, so the client is run directly.

To build the image yourself instead of pulling it, run `make docker` and use
`distcache:dev` as the image name.

## 2. Start the server

1. Run it. The data files go to the folder you run it from, so make an empty
   folder first:

   ```sh
   mkdir -p /tmp/distcache-data
   ./bin/distcache-server --dir /tmp/distcache-data
   ```

2. You should see lines like these (the times and the version will differ):

   ```text
   time=2026-12-11T10:15:02.123+01:00 level=WARN msg="no password is set, so clients from other hosts are refused (protected mode). Set requirepass-file or DISTCACHE_PASSWORD_FILE to serve them."
   time=2026-12-11T10:15:02.124+01:00 level=INFO msg="DistCache ready to accept connections" version=2.1.0 addr=0.0.0.0:7390 shards=256 databases=16
   time=2026-12-11T10:15:02.125+01:00 level=INFO msg="web console at http://127.0.0.1:7380"
   ```

   The first line is not an error. It says that, with no password, only
   programs on the same machine can connect. That is the safe default.
   `ready to accept connections` means the server works.
3. Leave this terminal open. The server runs until you press `Ctrl-C`. Open a
   second terminal for the next steps.

Useful options (all are `--name value`):

| Option | Default | Meaning |
|---|---|---|
| `--port` | 7390 | The port for clients. |
| `--web-port` | 7380 | The port of the web console. `0` turns it off. |
| `--dir` | the current folder | Where the snapshot file `dump.dcs` and other files are kept. |
| `--appendonly yes` | no | Also log every write to a file, so a crash loses less. |

By default the server saves a snapshot to `dump.dcs` in `--dir` when it
stops cleanly and every so often while it runs, and loads it at the next start.

If you run two servers on one machine, give the second one its own
`--port` and `--web-port` (or `--web-port 0`).

## 3. Try the first commands

Use `distcache-cli`. It connects to `127.0.0.1:7390` by default.

1. Start it with no arguments for the interactive mode:

   ```sh
   ./bin/distcache-cli
   ```

   You get a prompt:

   ```text
   127.0.0.1:7390>
   ```

2. **Check the connection.** Type `PING`:

   ```text
   127.0.0.1:7390> PING
   PONG
   ```

3. **Store and read a value.** `SET` stores a string under a key. `GET` reads it:

   ```text
   127.0.0.1:7390> SET greeting "hello"
   OK
   127.0.0.1:7390> GET greeting
   "hello"
   ```

4. **Make it expire.** `EXPIRE` gives a key a time to live, in seconds. `TTL`
   shows how many seconds are left (the number counts down):

   ```text
   127.0.0.1:7390> EXPIRE greeting 60
   (integer) 1
   127.0.0.1:7390> TTL greeting
   (integer) 60
   ```

   After 60 seconds the key is gone and `GET greeting` prints `(nil)`. A TTL
   of `-1` means the key never expires. `-2` means the key does not exist.

5. **Count.** `INCR` adds 1 to a number and creates it if needed:

   ```text
   127.0.0.1:7390> INCR visits
   (integer) 1
   127.0.0.1:7390> INCR visits
   (integer) 2
   ```

6. **Use a list.** A list keeps items in order. `RPUSH` adds to the end,
   `LPOP` takes from the front, so the list works as a queue:

   ```text
   127.0.0.1:7390> RPUSH tasks "write docs" "ship it"
   (integer) 2
   127.0.0.1:7390> LRANGE tasks 0 -1
   1) "write docs"
   2) "ship it"
   127.0.0.1:7390> LPOP tasks
   "write docs"
   ```

   `RPUSH` printed the new length of the list. `0 -1` means "from the first
   item to the last".

7. **Use a hash.** A hash is a set of named fields under one key, like a small
   record:

   ```text
   127.0.0.1:7390> HSET user:1 name ann age 30
   (integer) 2
   127.0.0.1:7390> HGET user:1 name
   "ann"
   127.0.0.1:7390> HGETALL user:1
   1) "name"
   2) "ann"
   3) "age"
   4) "30"
   ```

8. **Try vector search.** A vector set finds the stored items that are
   closest to a query. Each item here has three numbers; real embeddings have
   hundreds. `VADD` adds an item, `VSIM` finds the nearest ones:

   ```text
   127.0.0.1:7390> VADD docs VALUES 3 0.9 0.1 0.0 reset-password
   (integer) 1
   127.0.0.1:7390> VADD docs VALUES 3 0.1 0.9 0.2 shipping-times
   (integer) 1
   127.0.0.1:7390> VADD docs VALUES 3 0.8 0.3 0.1 forgot-login
   (integer) 1
   127.0.0.1:7390> VSIM docs VALUES 3 0.85 0.2 0.0 COUNT 2
   1) "reset-password"
   2) "forgot-login"
   ```

9. **Look at your keys, then clean up.**

   ```text
   127.0.0.1:7390> KEYS *
   ```

   prints every key (do not do this on a big server; use `SCAN`). To remove
   everything you made:

   ```text
   127.0.0.1:7390> DEL greeting visits tasks user:1 docs
   (integer) 5
   ```

   `DEL` prints how many keys it removed. If `greeting` has already
   expired, the reply is 4 instead of 5. Use `FLUSHDB` to empty the whole
   database.

10. Leave the client with `exit` or `Ctrl-D`.

You can also run one command and return to the shell. This is how scripts use it:

```sh
./bin/distcache-cli PING
```

```text
PONG
```

Type `help` in the interactive mode to search the command list. The
[distcache-cli guide](../guides/04-cli.md) lists every option. The full
command list is in [docs/commands.md](../commands.md).

## 4. Open the web console

The server also serves a web console, so you can look at the data in a browser.

1. With the server running, open <http://127.0.0.1:7380> in a browser on the
   same machine.
2. You see the **Dashboard**. With no password set, there is no login for a
   browser on the same machine. A browser on another machine is refused until
   you set a password.
3. Click these first:
   - **Dashboard**: live numbers. Run a few commands in the other terminal and
     watch operations per second move.
   - **Keys**: the keys you made. Click `user:1` to see the hash fields. Click
     `tasks` to see the list.
   - **Console**: type `GET greeting` in the box and run it. It is `distcache-cli`
     inside the browser.
   - **Explore**: pick a command and see what it does to a small sample key,
     before and after it runs. Nothing of yours changes.
   - **Connect**: copy-paste code for your language or framework, already
     filled in with this server's address and port. It never shows the
     password; the code reads it from `DISTCACHE_PASSWORD`.
4. If the page does not load, see [common problems](#7-common-problems).

Changes made in the key pages show the exact commands first and run only after
you confirm. More in the [web console guide](../guides/02-web-console.md).

## 5. Passwords

A password decides who may use the server. These are the rules, in plain terms.

**Default start: no password, same machine only.** With no password the
server runs in *protected mode*. Programs on your own machine connect. Programs
on other machines are refused with a `DENIED` message. This is what you saw in
the first log line. For development on one machine you need nothing more.

**To let other machines connect, set a password.** The safest way is a file
that only you can read:

```sh
openssl rand -hex 32 > distcache.pass
chmod 600 distcache.pass
./bin/distcache-server --dir /tmp/distcache-data --requirepass-file ./distcache.pass
```

Now every client must send the password first. The log shows a line saying
where the password came from, and never the password itself. The file must be
mode 0600 or 0400, or the server refuses to start and tells you to run
`chmod 600`.

You can also set `DISTCACHE_PASSWORD_FILE=/path/to/file` in the environment, or
`requirepass-file /path/to/file` in a config file. Avoid `--requirepass
<password>` on the command line: other users on the machine can see it in the
process list, and the server logs a warning.

**If you do not set one, the server may make one for you.** The server makes
a password itself when all of these are true:

- no password is set,
- it listens on an address other than loopback (the default `0.0.0.0` counts),
- protected mode is off (`--protected-mode no`, which the Docker image uses), and
- you did not say `--allow-no-auth yes`.

It refuses to run open by accident. It then:

1. Makes a random 64-character password.
2. Saves it in `<dir>/distcache.password` (mode 0600), where `<dir>` is the
   `--dir` folder.
3. Prints it once, to the terminal (standard error), in a framed block:

   ```text
   ------------------------------------------------------------------------
   DistCache generated a password for the default user, because the
   server is reachable from other hosts and no password was configured:

     3f9c...64 hex characters...a1

   It is stored in /tmp/distcache-data/distcache.password (mode 0600) and is not shown
   again. Clients: AUTH <password>, or redis-cli -a / REDISCLI_AUTH.
   Set requirepass-file or DISTCACHE_PASSWORD_FILE to choose your own.
   ------------------------------------------------------------------------
   ```

   In Docker, `docker logs <container>` shows it.
4. Uses the same password at the next start, and prints nothing.

If you lose it, read the file `<dir>/distcache.password`. To start over, delete
the file and restart. To choose your own password, use `requirepass-file` as
above; the generated file is then ignored and you can delete it.

**Send the password from a client.**

```sh
# Best: from an environment variable.
DISTCACHECLI_AUTH="$(cat distcache.pass)" ./bin/distcache-cli PING
# Or type it, with the input hidden.
./bin/distcache-cli --askpass
# Or after connecting.
127.0.0.1:7390> AUTH <password>
```

`distcache-cli -a <password>` also works, but it shows the password in the
process list and in your shell history, so the client prints a warning. In your
own code, read the password from an environment variable, as the
[language pages](#6-where-to-go-next) do.

**The web console** shows a login page when a password is set. Enter the
password. A password is the only way to reach the console from another machine.

More: [the security guide](../guides/05-security.md) (users and permissions,
the exact startup rules) and [the threat model](../threat-model.md).

## 6. Where to go next

For a quick start, open **Connect** in the web console
(<http://127.0.0.1:7380/connect>): it has a short program for every language
and framework below (13 in all), filled in with your server's address. For the
full walk-through, pick the page for your language. Each page installs the
client library, connects with a password, and walks through strings, a
counter, a hash, a queue, a leaderboard, pub/sub and vector search. Each ends
with the matching project in [examples/](../../examples/README.md). Each page
is checked step by step against a real server.

| Language | Client library | Page |
|---|---|---|
| Go | go-redis v9 | [go.md](go.md) |
| Python | redis-py 5 | [python.md](python.md) |
| Node.js (TypeScript) | ioredis 5 | [node.md](node.md) |
| Java | Jedis 5 | [java.md](java.md) |
| Kotlin | Lettuce 7 (coroutines) | [kotlin.md](kotlin.md) |
| C# (.NET 10) | StackExchange.Redis | [csharp.md](csharp.md) |
| PHP | Predis 3 | [php.md](php.md) |
| Ruby | redis-rb 6 | [ruby.md](ruby.md) |
| Rust | redis-rs (tokio) | [rust.md](rust.md) |

Frameworks, where DistCache is the cache, session store, queue and so on:

| Framework | Page |
|---|---|
| Spring Boot | [spring-boot.md](spring-boot.md) |
| ASP.NET Core | [aspnet-core.md](aspnet-core.md) |
| Laravel | [laravel.md](laravel.md) |
| Rails | [rails.md](rails.md) |
| Fullstack demo (React or htmx, with Go) | [fullstack.md](fullstack.md) |

Other guides:

- [Trying DistCache by hand](../guides/01-manual-testing.md): transactions, Lua, persistence and replication, step by step.
- [Web console](../guides/02-web-console.md), [deployment](../guides/03-deployment.md) (config files, Docker Compose, Kubernetes, systemd), [security](../guides/05-security.md).
- [Why DistCache](../why-distcache.md) and [Redis compatibility](../redis-compatibility.md).
- From a browser, iOS or Android app: [examples/gateway](../../examples/gateway/README.md) and the [gateway guide](../guides/09-gateway.md).
- Typed requests over protobuf (Go, Java, Python): [examples/protobuf](../../examples/protobuf/README.md) and the [protobuf guide](../guides/06-protobuf.md).
- The console's **Playground** (<http://127.0.0.1:7380/playground>) has 14 click-to-run tutorials, from first steps to vector search.

## 7. Common problems

**The server says `address already in use`.** Something else uses port 7390.
The log shows:

```text
time=... level=ERROR msg="server error" err="listen tcp 0.0.0.0:7390: bind: address already in use"
```

Often it is another copy of DistCache. Find what uses the port with
`lsof -i :7390` (macOS and Linux), then stop it or pick another port:
`--port 7391`. Clients must use the same port. If the web console port is
taken, the server keeps running and logs
`web console disabled: listen tcp 127.0.0.1:7380: bind: address already in use`.
Use `--web-port 7381`, or `--web-port 0` to turn the console off.

**`(error) NOAUTH Authentication required.`** The server has a password and
your client did not send it. In `distcache-cli`, type `AUTH <password>`, or
start it with `DISTCACHECLI_AUTH`. In code, pass the password to the client
(see your language page). The wrong password gives
`(error) WRONGPASS invalid username-password pair or user is disabled.`

**`DENIED DistCache is running in protected mode...`** The server has no
password, and your client is on another machine (or in a container, or reached
through a Docker port). Pick one fix, from safest:

1. Set a password with `--requirepass-file` ([section 5](#5-passwords)).
2. Run the client on the same machine as the server.
3. On a private network you trust, start the server with `--protected-mode no`.
   Because it would then be open to the network, the server makes a password
   itself (section 5) unless you add `--allow-no-auth yes`.

**`Could not connect to DistCache at 127.0.0.1:7390: Connection refused`.**
Nothing listens there. Check that:

- the server is still running (look at its terminal),
- the port matches (`--port`, and `-p` in the client),
- from another machine: the host name is right, the server's `bind` is not
  `127.0.0.1` only, and no firewall blocks the port,
- with Docker: you published the port (`-p 127.0.0.1:7390:7390`).

**The web console says forbidden (403) or does not load.** Without a password
the console answers browsers on the same machine only, and only when the
address in the browser is `localhost` or `127.0.0.1`. In Docker the console
is off the host by default: add `-p 127.0.0.1:7380:7380` and
`--web-bind 0.0.0.0` after the image name (this also needs a password, which
the image has, and the console then uses HTTPS with its own certificate, so
open `https://127.0.0.1:7380` and accept the browser warning). See
[the web console guide](../guides/02-web-console.md#5-docker).

**Your data is gone after a restart.** The snapshot goes to `dump.dcs` in
`--dir`. Start the server from the same folder, or always pass the same
`--dir`. Add `--appendonly yes` to lose less after a crash.

**Something else.** Run `./bin/distcache-cli INFO server` for the version and
settings, and read the [deployment guide](../guides/03-deployment.md).
