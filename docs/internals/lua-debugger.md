# The Lua debugger (SCRIPT DEBUG)

DistCache implements Redis 8.4's Lua debugger: `SCRIPT DEBUG YES|SYNC|NO` and the session protocol
that `redis-cli --ldb` speaks. The code is in `src/internal/server/script_debug.go` (session and
commands) and `src/internal/lua/debug.go` (interpreter support).

## Using it

```
SCRIPT DEBUG YES        # or SYNC; NO turns it off
EVAL "local a = 1\nreturn a" 0
```

Only the client that ran `SCRIPT DEBUG` is affected, and only its `EVAL` and `EVAL_RO` (`EVALSHA`
answers "Please use EVAL instead of EVALSHA for debugging"; `FCALL` is not debuggable). The EVAL
does not return a normal reply. The server answers with a multi-bulk of status replies, for
example `* Stopped at 1, stop reason = step over` and `-> 1   local a = 1`, then reads one debugger
command from the same socket. Commands (the first letter works too):

| Command | Effect |
|---|---|
| `step`, `next` | run the current line and stop again; commands the line runs are logged as `<redis> ...` and `<reply> ...` |
| `continue` | run to the next breakpoint |
| `list [line [ctx]]`, `whole` | show source |
| `print [var]` | all locals of the current frame, or one variable (locals outward, then `KEYS` and `ARGV`) |
| `break`, `break <line>`, `break -<line>`, `break 0` | list, add, remove, clear breakpoints (64 at most) |
| `trace` | the call stack |
| `eval <code>` | run Lua in a frame of its own (it does not see the script's locals) |
| `redis <cmd ...>` | run a command through `redis.call` |
| `maxlen [n]` | trim replies and dumps (default 256, `0` unlimited) |
| `abort` | stop the script; it fails with `script aborted for user request` |
| `help` | the command list |

When the script ends, the server sends `<endsession>`, then the script's reply, and closes the
connection, as Redis does. `redis.debug(...)` and `redis.breakpoint()` work inside a session and
do nothing outside one. A script that runs for longer than `busy-reply-threshold` without
stopping is stopped by the debugger ("timeout reached, infinite loop?"). If the client goes away
the debugger switches itself off and the script runs to its end.

`SCRIPT DEBUG` must not be pipelined (it fails with "must be called outside a pipeline"), and a
debugging session cannot start while a script is busy.

## The server waits for the debugger

**While a session is open, no other client's key command runs.** Both modes execute the script
inside `EVAL`, which holds every shard lock (write locks for `EVAL`, read locks for `EVAL_RO`).
A debugger that waits for a person is therefore a stalled server. This is the price of having no
fork; do not debug on a server others use. The bounds:

| Bound | Effect |
|---|---|
| `script-debug-idle-timeout` (default 300 s, `0` = no limit; `CONFIG SET` works) | A session whose client completes no debugger command for this long is ended (the timer restarts only when a whole command has arrived, so a client dripping the bytes of an unfinished command is idle too): the script stops with `script debug session idle ...`, a YES session is rolled back, the locks are released and the connection closes |
| `script-debug-max-session` (default 3600 s, `0` = no cap; `CONFIG SET` works) | An absolute limit on one session, however busy its client: past it the script stops with `script debug session longer than ...` and the session ends like an idle one. The cap is checked at debugger prompts, so a script running freely (`continue` into a runaway loop) is stopped at the next prompt, which comes after `busy-reply-threshold` of free running: the locks can be held for up to the larger of the cap and `busy-reply-threshold`, the same bound as the BUSY path (`SCRIPT KILL` works at any time) |
| 5 s write deadline on every debugger output | A client that stops reading ends the session the same way |
| `SCRIPT KILL` | Ends the session. SYNC follows the Redis rule (`UNKILLABLE` once the script wrote); YES may be killed after writes because they are rolled back |
| client disconnect | The debugger switches itself off and the script runs to its end |
| `SHUTDOWN` | Ends the session |

Restrict who may start one: `SCRIPT DEBUG` is in `@scripting` and `@slow`; deny it with
`-script|debug` for users who must not stall the server.

## Differences from Redis

* **No fork, so no concurrency.** Redis's `YES` mode forks a child that owns the connection and
  works on a private copy of the dataset; the server goes on serving. DistCache has no fork. Both
  modes run the script inside the `EVAL`, holding every shard lock for the whole session, which
  is what Redis's `SYNC` does: no other command runs until the debugger finishes, and a debugger
  waiting for a person blocks the server. Do not debug on a server others use.
* **`YES` rolls back instead of forking.** When the session starts the keyspace begins an undo
  log (`Keyspace.BeginUndo`, built on the copy-on-write overlay BGSAVE uses): before each write
  command runs, a deep copy of the key's prior state (or a note that it did not exist) is kept,
  with its TTL and LRU/LFU data, and `FLUSH*` and `SWAPDB` are recorded too. When the session ends
  the copies are put back in memory, so the cost is proportional to the keys the script wrote, not
  to the dataset, and the rollback has no step that can fail halfway. Keys that were logically
  expired but not yet deleted, and the idle time of every key, come back as they were. If the undo
  log cannot start (a snapshot is somehow active) the `EVAL` is refused with
  `Can't run EVAL in debugging mode: ...`, debugging is turned off for the client and nothing
  changes. While the session runs, the script's own commands leave no trace outside it: nothing is
  propagated to the AOF or replicas, no keyspace notification, WATCH invalidation or client-side
  caching invalidation is sent, wake-ups of clients blocked on a key are not
  triggered, and no command statistics, slow log entry or `rdb_changes_since_last_save` count is
  recorded. A key whose TTL the script itself set (or that the script created) and that then
  runs out during the session is deleted inside the session only: it is not announced, not
  propagated, not counted in `expired_keys`, and the rollback brings it back. Not suppressed,
  because they are real events the session did not cause: a key that had already expired before
  the session started is deleted for real when a script write reaches it, and announced,
  propagated and counted as usual; evictions under `maxmemory` are real; and reads leave their
  LRU/LFU touch on keys the script only read (keys the script wrote get their old access data
  back). A key that was already expired before the session, expired for real in it
  (the script wrote to it) and was then re-created by the script with a short TTL also expires for
  real only once: the script's TTL on the new key is not a second real expiry. Which record
  decides this is the one the rollback will restore, so it is also correct after `SWAPDB`.
* A restored set is a deep copy with the same members; sets are hash tables here, so member order
  (visible in `SMEMBERS` and `DUMP`) was never defined and may differ after a rollback.
* **`SYNC` keeps and propagates the changes**, like Redis, and everything above fires normally.
* An `EVAL` queued in `MULTI` is refused while debugging is on (`EVAL cannot be debugged inside
  MULTI/EXEC`): Redis writes debugger output straight to the socket, here it goes through the
  reply buffer and would land inside the `EXEC` reply.
* Hidden loop variables (`(for index)` and friends) are not listed by `print`.
* The unit is the statement: a line holding two statements stops twice, where Lua stops once per line.
* The debugger reads commands in the loose multi-bulk form Redis uses; it also keeps input that
  arrives after the first command instead of dropping it.

## How the hook costs nothing

`State.CompileDebug` compiles the chunk with a hook statement in front of every statement and at
the end of every loop iteration, plus a frame record around each function body. `Compile`, used for
every normal script, contains none of it: there is no flag or branch in the interpreter loop. A
debug chunk is compiled for the session and never cached. `redisCall` makes one nil check of the
session pointer. In the interpreter benchmark (`BenchmarkRun`, `src/internal/lua/bench_test.go`)
the ordinary path measured the same before and after the change (about 0.45 ms/op in both);
`BenchmarkRunDebug`, a debug chunk with an empty hook, is about 18% slower.
