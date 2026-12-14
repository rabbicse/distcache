# Guide 4 — The command-line client, distcache-cli

New to DistCache? The [getting-started guide](../getting-started/README.md) shows the first `distcache-cli` commands.

`distcache-cli` is DistCache's own command-line client. It takes the same
options as `redis-cli` 8.4 and prints replies the same way, so scripts and
habits built around `redis-cli` keep working. It is a single static binary
with no dependencies: use it where Redis is not installed, on Windows, and
inside the DistCache container image, which has no shell.

It is written from scratch in Go; no code comes from the Redis source tree.
Its output was checked against what `redis-cli` 8.4.8 printed for the same
replies (see "How it is tested" below).

## 1. Get it

| Where | How |
|---|---|
| Source checkout | `make build` writes `bin/distcache-cli`; or `go run ./src/cmd/distcache-cli` |
| Release archive | Every archive from `make dist` holds `distcache-cli` (`distcache-cli.exe` on Windows) |
| CLI-only download | `distcache-cli-<version>-<os>-<arch>.tar.gz` (`.zip` on Windows): the client, LICENSE, NOTICE and a README |
| Homebrew | the `distcache-cli.rb` release asset, through a tap (below) |
| Scoop | the `distcache-cli.json` release asset |
| Container image | `/distcache-cli`, next to `/distcache-server` |

The client alone, from a release (`<os>` is `linux` or `darwin`, `<arch>`
`amd64` or `arm64`):

```sh
VERSION=2.1.0
curl -fsSLO "https://github.com/rabbicse/distcache/releases/download/v$VERSION/distcache-cli-$VERSION-linux-amd64.tar.gz"
tar -xzf "distcache-cli-$VERSION-linux-amd64.tar.gz"
sudo install "distcache-cli-$VERSION-linux-amd64/distcache-cli" /usr/local/bin/
distcache-cli --version
```

On macOS, a binary downloaded by a browser is quarantined:
`xattr -d com.apple.quarantine distcache-cli`.

With Homebrew: current Homebrew only installs formulae from a tap and
refuses `brew install <formula URL>`, and there is no `rabbicse/tap` yet.
Until there is, use a local tap:

```sh
brew tap-new --no-git "$USER/local"
curl -fsSL -o "$(brew --repository "$USER/local")/Formula/distcache-cli.rb" \
  "https://github.com/rabbicse/distcache/releases/download/v$VERSION/distcache-cli.rb"
brew install "$USER/local/distcache-cli"
```

Once the tap exists, this is `brew install rabbicse/tap/distcache-cli`. The
`distcache` formula installs the client too, with the server; install one or
the other.

With Scoop on Windows, straight from the release:

```powershell
scoop install "https://github.com/rabbicse/distcache/releases/download/v2.1.0/distcache-cli.json"
```

[Guide 3](03-deployment.md#1-get-the-binaries) has the details of both, and
of how a tap or bucket would be published.

In a running container:

```sh
docker exec -it distcache /distcache-cli            # interactive
docker exec distcache /distcache-cli INFO server    # one command
```

## 2. Connect

```sh
distcache-cli                                  # 127.0.0.1:7390
distcache-cli -h cache.internal -p 6380 -n 2   # host, port, database
distcache-cli -s /run/distcache.sock           # Unix socket
distcache-cli -u redis://alice:secret@cache.internal:6380/2   # distcache:// works too
distcache-cli -3                               # RESP3 (sends HELLO 3)
distcache-cli --name backup-job                # CLIENT SETNAME after connecting
```

Passwords, safest first:

1. `--askpass` prompts for it with the input masked.
2. `--pass-file FILE` reads it from a file (one line). The file must pass
   the same check as the server's secret files: no access for group or
   others, owned by you or root (any owner, read-only, under
   `/run/secrets`). For example
   `sudo distcache-cli --pass-file /etc/distcache/password` on a host set up
   by the `.deb` or `.rpm` package. A DistCache addition; redis-cli has no
   such option.
3. `--server-auth DIR` uses the password a DistCache server in the same
   environment uses: `DISTCACHE_PASSWORD`, else the file named by
   `DISTCACHE_PASSWORD_FILE`, else `/run/secrets/distcache_password`, else
   the generated `DIR/distcache.password`. It is meant for health checks
   that run next to the server, such as the container image's
   (`/distcache-cli --server-auth /data -e PING`). A password set in the
   server's config file or arguments is not seen; use `--pass-file` then.
4. `DISTCACHECLI_AUTH=secret distcache-cli` (`REDISCLI_AUTH` is read when
   `DISTCACHECLI_AUTH` is not set).
5. `-a secret`, `--pass secret` or a password in `-u`. These show up in `ps`
   and shell history, so the client prints the same warning as `redis-cli`;
   `--no-auth-warning` silences it. Add `--user name` for ACL users.

When several are given, `-a`/`--pass`/`-u` win, then `--pass-file`, then
`--server-auth`, then the environment; `--askpass` replaces them all.

`-t 2.5` limits how long connecting may take. For TLS (`--tls`, `rediss://`)
see "TLS" below, for `-c` see "Cluster mode".

## 3. Run one command

Arguments after the options are the command:

```sh
distcache-cli SET greeting hello
distcache-cli --no-raw LRANGE list 0 -1
distcache-cli -r 5 -i 0.5 INCR counter      # five times, half a second apart
distcache-cli -r -1 -i 1 DBSIZE             # forever, once a second
echo -n "from a file" | distcache-cli -x SET k            # stdin as the last argument
distcache-cli -X @in SET k @in < value.bin                # stdin replaces the @in argument
distcache-cli --quoted-input SET '"a\x00b"' v             # parse arguments as quoted strings
distcache-cli -e GET k || echo "failed"                   # exit status 1 on an error reply
distcache-cli --eval script.lua key1 key2 , arg1 arg2     # EVAL a file: keys , args
```

`MONITOR`, `SUBSCRIBE`, `PSUBSCRIBE` and `SSUBSCRIBE` keep printing until
Ctrl-C.

## 4. Output formats

| Option | Output | Default when |
|---|---|---|
| `--no-raw` | `redis-cli`'s formatted view: `(integer) 1`, `1) "a"`, `(nil)`, `(error) ...` | stdout is a terminal |
| `--raw` | Bare values, one per line; `-d` sets the delimiter between elements, `-D` the one after each reply | stdout is a pipe or a file |
| `--csv` | Comma-separated, strings quoted | |
| `--json` | JSON; switches to RESP3 unless `-2` is given | |
| `--quoted-json` | JSON with every string escaped to ASCII | |

As with `redis-cli`, a few commands whose replies are reports (`INFO`,
`CLIENT LIST`, `MEMORY DOCTOR`, `LATENCY DOCTOR`, `LOLWUT`, ...) are always
printed as plain text.

## 5. Interactive mode

Run it without a command:

```
$ distcache-cli -p 6380
127.0.0.1:6380> SET user:1 alice
OK
127.0.0.1:6380> SELECT 2
OK
127.0.0.1:6380[2]> help GET
```

| Key | Action |
|---|---|
| Left, Right, Home, End, Ctrl-A, Ctrl-E, Ctrl-B, Ctrl-F | Move the cursor |
| Backspace, Delete, Ctrl-H, Ctrl-D (on text) | Delete a character |
| Ctrl-K, Ctrl-U, Ctrl-W | Delete to the end, the whole line, the previous word |
| Ctrl-T | Swap two characters |
| Up, Down, Ctrl-P, Ctrl-N | History |
| Ctrl-R | Search the history backwards; Enter takes the match, Ctrl-G gives up |
| Tab | Complete a command name (press again for the next match) |
| Ctrl-L | Clear the screen |
| Ctrl-C | Clear the line |
| Ctrl-D on an empty line | Exit |

- `help` lists the help topics, `help SET` shows one command, `help @list`
  a whole group. The text comes from the server's `COMMAND DOCS`.
- After a command name and a space the client shows the remaining
  arguments as a grey hint. `:set nohints` turns hints off, `:set hints` on.
- `5 INCR counter` runs a command five times.
- `connect host port` switches server; `clear` clears the screen;
  `quit` or `exit` leaves.
- If the server goes away the prompt becomes `not connected>` and the client
  reconnects on the next command.
- History is kept in `~/.distcachecli_history`; set `DISTCACHECLI_HISTFILE`
  to move it, or to `/dev/null` to keep none. Lines with a password
  (`AUTH`, `HELLO ... AUTH`, `ACL SETUSER`, `CONFIG SET requirepass`, ...)
  are not saved.
- When stdin is not a terminal, commands are read line by line with no
  prompt: `distcache-cli < commands.txt`.

## 6. Tools

| Option | What it does |
|---|---|
| `--scan [--pattern p \| --quoted-pattern p] [--count n]` | List keys with `SCAN` |
| `--bigkeys` | The key with the most elements of each type, and totals |
| `--memkeys [--memkeys-samples n]` | The same by `MEMORY USAGE` |
| `--keystats [--top n] [--cursor c]` | Both, with size and length percentiles |
| `--stat` | A line of server stats per interval: keys, memory, clients, requests, connections |
| `--latency` | `PING` round-trip times: min, max, average |
| `--latency-history` | The same, a new line every 15 s (`-i` changes it) |
| `--latency-dist` | Latency as a coloured spectrum (256-colour terminal) |
| `--intrinsic-latency 10` | How long this machine stalls a busy thread, with no server involved |
| `--pipe [--pipe-timeout n]` | Send raw RESP from stdin as fast as possible (mass insert) |
| `--hotkeys` | The most frequently accessed keys, by `OBJECT FREQ` over `SCAN`; needs `maxmemory-policy allkeys-lfu` or `volatile-lfu`. Prints each new hot key as it is found and a summary of the top 16 |
| `--lru-test <keys>` | Simulate a cache workload (about 80% of requests on 20% of `<keys>` keys) and print the hit and miss rate every second, until Ctrl-C |
| `--replica` (or `--slave`) | Sync as a replica, then print every propagated command as a CSV line (`"SET","k","v"`) until the link closes. Progress goes to stderr |
| `--rdb <file>` | Save the full-sync payload to `<file>` (`-` for stdout) and exit |
| `--functions-rdb <file>` | Like `--rdb`; see the note below |
| `--ldb`, `--ldb-sync-mode` | Debug the `--eval` script at a `lua debugger>` prompt; see below |

Mass insert:

```sh
printf '*3\r\n$3\r\nSET\r\n$1\r\na\r\n$1\r\n1\r\n' > data.resp
distcache-cli --pipe < data.resp
# All data transferred. Waiting for the last reply...
# Last reply received from server.
# errors: 0, replies: 1
```

`-i` slows the key tools down (a pause per 100 keys) so they can run against
a busy production server.

`--rdb` and `--functions-rdb` use `SYNC`, the same way a replica does, so the
file is DistCache's own `DCSNAP` snapshot, written byte for byte. It is **not
an RDB file** and Redis cannot load it. DistCache has no functions-only
transfer, so `--functions-rdb` saves the whole dataset and says so on stderr.
The file is written to a temporary name and renamed when the transfer is
complete.

`--ldb` runs the script given with `--eval` (keys, `,`, arguments, as usual)
under `SCRIPT DEBUG YES`: the script's writes are rolled back when the session
ends. `--ldb-sync-mode` uses `SCRIPT DEBUG SYNC`, which keeps them. Type
`help` at the prompt for the debugger commands (`step`, `continue`, `break`,
`print`, `eval`, `redis`, ...). `restart` starts the script again, `quit`
leaves; when the script finishes its reply is printed and a new session
starts, as in `redis-cli`. A debugging session holds every shard lock, so the
server does nothing else until it ends.

## 7. Cluster mode

`-c` makes the client follow redirections the way `redis-cli -c` does, in
one-shot commands and at the prompt (also when the commands come from a pipe):

- `-MOVED <slot> <host:port>`: connect to that node and run the command
  again. The client stays on the new node, so the next command goes there.
- `-ASK <slot> <host:port>`: connect to that node, send `ASKING`, and run the
  command again there.

At the prompt each redirection prints
`-> Redirected to slot [3999] located at 127.0.0.1:7391`, and the prompt shows
the new node. The client keeps no slot map. Unlike `redis-cli`, which would
follow two nodes that keep redirecting to each other for ever, it gives up
after 16 redirections for one command and prints the last error. `--pipe`
does not follow redirections (neither does `redis-cli`): they count as
errors. `--cluster` (the cluster manager) is not implemented.

Against a single DistCache node `-c` changes nothing; it is for talking to a
DistCache cluster ([cluster mode](07-cluster.md)) or a cluster of Redis
nodes. To create, check or reshard a cluster, use `redis-cli --cluster`.

## 8. TLS

DistCache's server does not terminate TLS, but the client can speak it, for
instance to a TLS proxy such as stunnel in front of DistCache, or to a
managed Redis.

| Option | Meaning |
|---|---|
| `--tls`, or a `rediss://` URI | Wrap the connection in TLS (TLS 1.2 or 1.3) |
| `--cacert <file>` | Trust the CAs in this PEM file (default: the system roots) |
| `--cacertdir <dir>` | Trust every PEM certificate file in this directory |
| `--insecure` | Do not verify the server certificate or name |
| `--sni <name>` | Server name sent and verified (default: the host given with `-h`) |
| `--cert <file>`, `--key <file>` | Client certificate and key; `--cert` alone reads the key from the same file |
| `--tls-ciphers <list>` | Colon-separated TLS 1.2 ciphers, OpenSSL names (`ECDHE-ECDSA-AES128-GCM-SHA256`) or Go's `TLS_...` names |
| `--tls-ciphersuites <list>` | TLS 1.3 suites. Go cannot restrict them: the names are validated and nothing more happens |

```sh
stunnel ...                                            # listens on 7391, forwards to 7390
distcache-cli -p 7391 --tls --cacert ca.pem --sni cache.internal PING
distcache-cli -u rediss://:secret@cache.internal:7391 --cert c.pem --key c.key
```

A handshake failure prints `Could not connect to DistCache at host:port: ...`
and exits with status 1.

## 9. Where it differs from redis-cli

| Difference | Why |
|---|---|
| `--cluster` (the cluster manager) is refused with "DistCache does not support the cluster manager" | Not implemented yet |
| `-c` stops after 16 redirections per command and keeps no slot map | `redis-cli` has no limit; see "Cluster mode" |
| `--rdb`, `--functions-rdb` save a DCSNAP snapshot, not an RDB file; `--functions-rdb` saves everything | DistCache's snapshot format is its own |
| `--tls-ciphersuites` is validated but cannot restrict the TLS 1.3 suites; `--cacertdir` takes every PEM file in the directory, not only OpenSSL hash-named links | Go's `crypto/tls` |
| `--lru-test` draws keys from its own power-law generator | Same shape, not the same random sequence |
| Connection errors say "Could not connect to DistCache at ..." | Branding; the rest of the message is the same |
| Ctrl-C at the prompt clears the line instead of exiting; Ctrl-C during a blocking command returns to the prompt | Fewer lost sessions; use Ctrl-D or `quit` to leave |
| `--name` sets the client name | `redis-cli` 8.4 has no such option |
| A RESP3 big number is printed as `(big number) 123...` | `redis-cli` 8.4.8 stops with "Unknown reply type" |
| The interactive editor scrolls a long line sideways | `redis-cli` wraps it over several lines |
| `--bigkeys` and `--memkeys` print their report without the live progress view; `--keystats` percentiles are computed from the sampled keys, not an HDR histogram | Simpler output with the same totals |
| No `~/.redisclirc` | Use `:set hints` / `:set nohints` per session |
| Argument hints and `help` syntax need `COMMAND DOCS` to list arguments. DistCache's reply lists only a summary today, so against DistCache the hints are empty and `help` shows the summary and group | A server-side gap, not a client one; against Redis the hints are complete |

## 10. How it is tested

- Reply formatting: `src/internal/cli/testdata/format.golden` holds, for 42
  commands, the raw RESP2 and RESP3 replies of `redis-server` 8.4.8
  and what `redis-cli` 8.4.8 printed for them in each output mode. The test
  feeds the same bytes to the formatter and compares.
  `testdata/capture_format.sh` is the script that captured them.
- Help and hints: `testdata/help.golden` and `testdata/capture_help.sh`, in
  the same way, plus hints observed in a pseudo-terminal session.
- The line editor is tested byte by byte (escape sequences, control keys,
  UTF-8), including the exact screen redraws `redis-cli` produces.
- Integration tests run the client against an in-process server
  (`src/internal/cli/integration_test.go`), and `src/test/e2e/cli_test.go`
  builds the binary and runs it against a started server. Cluster mode is
  tested against fake nodes that answer `-MOVED` and `-ASK`
  (`cluster_test.go`), TLS against an in-test TLS listener with generated
  certificates (`tls_test.go`), and the replication tools and the debugger
  against an in-process server (`tools_test.go`).
