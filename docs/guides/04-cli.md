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
| Container image | `/distcache-cli`, next to `/distcache-server` |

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
2. `DISTCACHECLI_AUTH=secret distcache-cli` (`REDISCLI_AUTH` is read when
   `DISTCACHECLI_AUTH` is not set).
3. `-a secret`, `--pass secret` or a password in `-u`. These show up in `ps`
   and shell history, so the client prints the same warning as `redis-cli`;
   `--no-auth-warning` silences it. Add `--user name` for ACL users.

`-t 2.5` limits how long connecting may take.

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

## 7. Where it differs from redis-cli

| Difference | Why |
|---|---|
| `-c`, `--cluster`, `--tls` and its options, `--rdb`, `--functions-rdb`, `--replica`, `--ldb`, `--lru-test`, `--hotkeys` are refused with "DistCache does not support ..." | DistCache has no cluster mode, TLS, RDB transfer or Lua debugger |
| Connection errors say "Could not connect to DistCache at ..." | Branding; the rest of the message is the same |
| Ctrl-C at the prompt clears the line instead of exiting; Ctrl-C during a blocking command returns to the prompt | Fewer lost sessions; use Ctrl-D or `quit` to leave |
| `--name` sets the client name | `redis-cli` 8.4 has no such option |
| A RESP3 big number is printed as `(big number) 123...` | `redis-cli` 8.4.8 stops with "Unknown reply type" |
| The interactive editor scrolls a long line sideways | `redis-cli` wraps it over several lines |
| `--bigkeys` and `--memkeys` print their report without the live progress view; `--keystats` percentiles are computed from the sampled keys, not an HDR histogram | Simpler output with the same totals |
| No `~/.redisclirc` | Use `:set hints` / `:set nohints` per session |
| Argument hints and `help` syntax need `COMMAND DOCS` to list arguments. DistCache's reply lists only a summary today, so against DistCache the hints are empty and `help` shows the summary and group | A server-side gap, not a client one; against Redis the hints are complete |

## 8. How it is tested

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
  builds the binary and runs it against a started server.
