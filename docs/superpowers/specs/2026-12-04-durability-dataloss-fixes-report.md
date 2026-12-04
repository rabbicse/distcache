# Durability: data-loss fixes, report

Date: 2026-12-04. Branch `durability-dataloss-fixes`, based on master 936b4f8. Fixes gaps G3 and G6
of the durability design (research branch `worktree-agent-ac3e003e39de748b6`,
`docs/superpowers/specs/2026-12-04-durability-design.md`; not merged, and its prototype commit is not
used). Line numbers marked "at 936b4f8" refer to master; the others to this branch's head.

## Bug 1: `everysec` and `no` replied before the AOF write

### Root cause

- `propagate` runs while the writer holds its shard locks and calls `writeAOF`
  (`src/internal/server/propagate.go:167` at 936b4f8). For `always` it writes and fsyncs inline. For
  `everysec` and `no` it only appended to `p.aofBuf` (`propagate.go:180` at 936b4f8) and signalled the
  `aofWriter` goroutine (`propagate.go:208`, signal case `:215` at 936b4f8), which wrote the buffer later.
- The client loop flushed replies as soon as its input buffer was empty
  (`src/internal/server/client.go:239` at 936b4f8), and the reply writer could also auto-flush mid-handler
  once 64 KiB was buffered (`src/internal/resp/writer.go:116` at 936b4f8). Neither waited for the
  `aofWriter`, so `+OK` could reach the client before `write(2)`. `kill -9` drops what is still in the
  process: acknowledged writes were lost.

### Change

- `resp.Writer.AckGate func(wait bool) bool` (`src/internal/resp/writer.go:41`): `Flush` calls it with
  `wait=true` before sending; the auto-flush (`writer.go:134`), which can run inside a handler under shard
  locks, calls it with `wait=false` and keeps the bytes buffered while it refuses. Every client writer
  gets the propagator's gate (`client.go:106`, in-process sessions `exec.go:148`).
- `propagator.aofQueued` / `aofWritten` (`propagate.go:58`): bytes handed to the AOF and bytes already
  passed to `write(2)`. `ackGate` (`propagate.go:264`) returns at once when nothing is pending (two atomic
  loads); otherwise the client calls `writeBatch` (`propagate.go:280`) and writes the whole buffer
  itself. Clients that wait at the same time share that one `write(2)`: whoever gets `ioMu` first writes
  everything buffered, the rest find their bytes written. The `aofWriter` goroutine still writes on its
  signal and fsyncs once a second for `everysec`; `no` never fsyncs. No fsync policy changed.
- `writeBatch` swaps the buffer out under `p.mu` and does the `write(2)` holding only the new `ioMu`
  (`propagate.go:33`), so commands keep executing and fill the next batch meanwhile. `ioMu` is always
  taken before `p.mu`; it orders batches and guards closing or replacing the file (`closeAOF`, the
  rewrite swap, WAITAOF's flush, `always`'s inline write and fsync). No shard lock is held while a
  client waits: the explicit flush runs after `call` released them, and the auto-flush does not wait.
- `always` is unchanged in behaviour: it writes and fsyncs inline before the reply, now under `ioMu` as
  well so it can never interleave with a batch still being written.
- The first version (commits 72f420a, 09d61cf) wrote the batch while holding `p.mu`. It was correct but
  cost 7-24% at 10-50 clients with pipeline 16 (both rounds below). Commit e4bf08b moved the write out of
  `p.mu`.

### Evidence

Unit, `src/internal/resp/writer_test.go` `TestWriter_AckGate`: the auto-flush is held back while the gate
refuses and `Flush` waits once. RED: did not compile (`w.AckGate undefined`). GREEN: passes.

Integration, `src/internal/server/aof_ack_test.go` `TestAOF_ReplyAfterKernelWrite`: the test hook
`PauseAOFWriter` (field `writerPaused`, `aof_export_test.go`) stops the background writer, so only the
reply path can write the buffer; after each reply the test reads the AOF file (page cache, which is what
survives `kill -9`) and requires the acknowledged key. Covers a single SET, a 3-command pipeline,
MULTI/EXEC and EVAL. Deterministic, no sleeps. RED on 936b4f8 code:

```
--- FAIL: TestAOF_ReplyAfterKernelWrite (0.06s)
    --- PASS: TestAOF_ReplyAfterKernelWrite/always (0.05s)
    --- FAIL: TestAOF_ReplyAfterKernelWrite/everysec (0.01s)
        aof_ack_test.go:36: write to "ack:single" was acknowledged but is not in the AOF file (0 bytes)
    --- FAIL: TestAOF_ReplyAfterKernelWrite/no (0.01s)
        aof_ack_test.go:36: write to "ack:single" was acknowledged but is not in the AOF file (0 bytes)
```

GREEN: all three subtests pass. `TestAOF_BatchesKeepOrder` (added with e4bf08b): 8 writers of
RPUSH + INCR under `everysec` and `no` with three BGREWRITEAOFs; after a restart every list is in order
and the counter is exact. Passes with `-race -count=3`.

E2E, `src/test/e2e/crash_ack_test.go` `TestCrashKeepsEveryAcknowledgedWrite`: builds the server, runs
1 and 8 connections of sequential SETs, SIGKILLs the process once 20,000 writes (`everysec`, `no`) or
400 (`always`) are acknowledged, restarts on the same dir and MGETs every acknowledged key. RED against
the 936b4f8 server sources (`-count=5`, `everysec` and `no` only), 5 of 20 runs lost writes:

```
everysec, 8 connections: 2 of 20006 acknowledged writes lost by SIGKILL
everysec, 8 connections: 1 of 20003 acknowledged writes lost by SIGKILL
no, 1 connections: 1 of 20001 acknowledged writes lost by SIGKILL
everysec, 8 connections: 1 of 20005 acknowledged writes lost by SIGKILL
no, 8 connections: 2 of 20006 acknowledged writes lost by SIGKILL
```

GREEN: 30 of 30 runs (`-count=5`, all modes) and 12 of 12 after e4bf08b (`-count=2`) kept every
acknowledged write.

## Bug 2: turning on the AOF lost the snapshot's data

### Root cause

- `loadData` (`src/internal/server/persistence.go:21` at 936b4f8): with `appendonly yes` it loads the AOF
  only if the file exists (`:26`); otherwise it falls through and loads the snapshot (`:34`).
- `Start` then calls `openAOF` (`src/internal/server/server.go:198`), which creates an empty AOF. The
  snapshot's keys are served from memory but are not in the AOF, so the next restart, which loads only
  the AOF, drops them.
- At runtime, `CONFIG SET appendonly yes` ran one `rewriteAOF` in a goroutine
  (`src/internal/server/cmd_server.go:609` at 936b4f8). If another rewrite was running (BGREWRITEAOF
  while the AOF is off), `rewriteAOF` returned "already in progress" (`propagate.go:293` at 936b4f8), the
  warning was logged and the AOF stayed off although `appendonly` said yes: writes from then on were not
  logged.

### Change

- `loadData` (`persistence.go:32`, `:57`): with `appendonly yes`, no AOF file and a snapshot, it loads the
  snapshot and then runs `rewriteAOF` synchronously, before the listeners open. The AOF starts with a
  DCSNAP preamble holding every key (and function libraries), as BGREWRITEAOF produces, fsynced and
  renamed with a directory fsync. One log line:
  `appendonly is on but there was no AOF file: wrote a new AOF from the snapshot before serving clients`
  (with the snapshot path, AOF path and key count). A failure stops startup with an error.
- `enableAOF` (`persistence.go:71`, called from `cmd_server.go:608`): retries every 10 ms while another
  rewrite is running, until it succeeds, `appendonly` is turned off again, or the server stops.
- Deliberate divergence from Redis 8.4.8, which ignores the RDB in this case and starts empty. Documented
  in `docs/redis-compatibility.md` (Append-only file row), `docs/architecture.md` (Durability) and
  `docs/guides/03-deployment.md` (`appendonly` row).

### Evidence

Integration, `src/internal/server/aof_enable_test.go`:
- `TestAOF_StartupWithSnapshotKeepsData`: SAVE a string, hash, list and TTL key with the AOF off; start
  with `appendonly yes` (the AOF must start with `DCSNAP`, the keys must be served); write one more key;
  restart; every key must be present.
- `TestAOF_ConfigSetAppendonlyKeepsData`: snapshot, start without the AOF, write, `CONFIG SET appendonly
  yes`, write, restart with the AOF; `idle` and `rewrite-in-progress` (test hook `HoldAOFRewrite` marks a
  rewrite as running until CONFIG SET has returned).

RED on 936b4f8 code:

```
--- FAIL: TestAOF_StartupWithSnapshotKeepsData (0.03s)
    aof_enable_test.go:85: AOF after first start with appendonly yes: want a DCSNAP preamble, got 0 bytes starting ""
    aof_enable_test.go:95: second start with appendonly yes: [GET snap:str]: got (nil), want "v1"
    aof_enable_test.go:95: second start with appendonly yes: [HGET snap:hash f]: got (nil), want "v"
    aof_enable_test.go:95: second start with appendonly yes: [LRANGE snap:list 0 -1]: got *[], want *["a", "b"]
    aof_enable_test.go:95: second start with appendonly yes: [GET snap:ttl]: got (nil), want "v"
    --- PASS: TestAOF_ConfigSetAppendonlyKeepsData/idle (0.03s)
    --- FAIL: TestAOF_ConfigSetAppendonlyKeepsData/rewrite-in-progress (5.02s)
        aof_enable_test.go:125: INFO persistence: [...] want a line "aof_enabled:1"
```

The `idle` runtime path already kept the data; the test stays as a regression guard. GREEN: all pass.

Functional, `src/test/functional/durability_test.go` `TestDurability_SwitchSnapshotToAppendOnly`: the
suite's full mixed dataset, SAVE, restart with the AOF, write, restart. RED on 936b4f8:
`durability_test.go:108: GET str = (nil), want "hello"`. GREEN: passes.

### Checks run

- `go test -race` on `src/internal/resp`, `src/internal/server`, `src/internal/testutil`,
  `src/test/functional`, `src/internal/web/...`: pass.
- `go vet ./...`, `gofmt -l src` (empty), `go test ./...`: pass.
- `make test-e2e` (race): pass. One earlier run failed in the existing
  `TestAOFSurvivesRestart/always` with `TTL k:150 = 59m57s, want ~1h (±1s)`: that subtest writes 1000
  keys with an fsync each (about 1.9 s on this Mac) against a 2 s TTL tolerance, so it is timing-bound;
  `always` is not changed in behaviour by this branch. Three reruns of it, and the next full run, passed.

## Measurements on 192.168.0.50

Host as in the research measurements: 8 cores, Linux 6.8.0-151, ext4 on a SATA SSD. Data dirs under
`~/distcache-ci/dl/data` on that ext4 file system. Builds with `CGO_ENABLED=0 go build` in `golang:1.27`
(go1.27.4 linux/amd64): `base` = 936b4f8, `fix` = 59942ad (batch written under `p.mu`), `fix2` = e4bf08b
(batch written outside `p.mu`, the branch's final code; the report commit only adds this file). Other
containers on the host were running but not under load from us.

### Commands

Server (`lib.sh srv_start`):

```
docker run -d --name distcache-dl-$name --user $(id -u):$(id -g) --network host -v ~/distcache-ci/dl:/dl -w /dl golang:1.27 \
  /dl/bin/dc-$build --port $port --bind 127.0.0.1 --dir /dl/data/$data \
  --appendonly yes --appendfsync $mode --save "" --web-port 0
```

Client (`lib.sh bench`), same as the research:

```
docker run --rm --name distcache-dl-bench-$port --network host redis:8.4.8 \
  redis-benchmark -p $port -t set -n $N -c $CLIENTS -P $PIPELINE -r 100000 -d 16 --csv
```

`matrix.sh OUT BUILD...`: per fsync mode, a fresh server per build (ports 6470, 6471, 6472); per point
(clients 1/10/50 x pipeline 1/16) and per build, one discarded calibration pass
(`n = max(2000, 200*clients*pipeline)`), then 3 passes with `n = 4 * calibrated rps` (clamped to
3000..4,000,000), about 4 s each. Builds alternate per point. Round 1: `matrix.sh matrix.csv base fix`.
Round 2 (same session, after e4bf08b): `matrix.sh matrix2.csv base fix fix2`.

`crash.sh BUILD MODE CONNS RUNS`: per run, wipe the data dir, start the server (port 6472), start the
probe (a stdlib Go program: CONNS connections of sequential `SET p:<conn>:<i> <i>`, i from 1, each
waiting for `+OK`), `docker kill -s KILL` the server after `2 + run % 3` s, restart on the same data,
then check with EXISTS that keys 1..acked exist per connection (missing) and whether key acked+1 exists
(applied_unacked).

### Throughput, round 2 (final code)

Median SET/s of three passes with min-max; p50/p99 are medians of the three passes.

| appendfsync | clients | pipeline | master (base) | fix (under p.mu) | fix2 (final) | fix / base | fix2 / base | base p50 / p99 ms | fix p50 / p99 ms | fix2 p50 / p99 ms |
|---|---|---|---|---|---|---|---|---|---|---|
| everysec | 1 | 1 | 25,932 (25,368-26,426) | 22,980 (18,721-23,892) | 23,851 (23,316-26,316) | 88.6% | 92.0% | 0.031 / 0.071 | 0.039 / 0.087 | 0.039 / 0.079 |
| everysec | 1 | 16 | 210,345 (187,869-211,383) | 146,096 (144,905-167,519) | 208,171 (204,219-211,298) | 69.5% | 99.0% | 0.063 / 0.151 | 0.079 / 0.279 | 0.063 / 0.135 |
| everysec | 10 | 1 | 69,954 (68,166-71,225) | 68,959 (68,870-69,918) | 70,148 (69,720-70,547) | 98.6% | 100.3% | 0.087 / 0.167 | 0.087 / 0.167 | 0.087 / 0.167 |
| everysec | 10 | 16 | 588,782 (585,101-590,020) | 513,979 (511,907-515,937) | 672,892 (664,012-673,742) | 87.3% | 114.3% | 0.199 / 0.911 | 0.239 / 1.055 | 0.183 / 0.527 |
| everysec | 50 | 1 | 70,869 (69,860-71,049) | 70,181 (69,392-70,609) | 69,382 (68,764-70,028) | 99.0% | 97.9% | 0.367 / 0.535 | 0.375 / 0.543 | 0.375 / 0.559 |
| everysec | 50 | 16 | 672,256 (670,351-686,990) | 537,476 (528,759-538,802) | 774,655 (758,238-786,134) | 80.0% | 115.2% | 0.943 / 3.791 | 1.279 / 4.775 | 0.727 / 2.951 |
| no | 1 | 1 | 26,151 (26,119-26,582) | 25,449 (24,985-26,056) | 25,403 (25,163-25,765) | 97.3% | 97.1% | 0.031 / 0.063 | 0.039 / 0.063 | 0.031 / 0.063 |
| no | 1 | 16 | 195,456 (194,837-213,961) | 191,806 (138,283-207,576) | 192,320 (188,358-202,680) | 98.1% | 98.4% | 0.063 / 0.143 | 0.071 / 0.151 | 0.071 / 0.143 |
| no | 10 | 1 | 70,028 (69,535-70,175) | 68,166 (67,238-68,184) | 69,173 (68,588-69,364) | 97.3% | 98.8% | 0.087 / 0.167 | 0.087 / 0.231 | 0.087 / 0.191 |
| no | 10 | 16 | 549,058 (543,574-570,007) | 503,503 (484,961-505,173) | 648,324 (640,859-649,687) | 91.7% | 118.1% | 0.223 / 0.967 | 0.247 / 1.079 | 0.191 / 0.567 |
| no | 50 | 1 | 70,247 (69,821-71,248) | 69,669 (68,698-69,994) | 68,773 (68,706-69,446) | 99.2% | 97.9% | 0.375 / 0.599 | 0.375 / 0.567 | 0.383 / 0.583 |
| no | 50 | 16 | 667,188 (655,906-674,928) | 522,798 (522,137-525,325) | 759,938 (757,711-784,243) | 78.4% | 113.9% | 1.015 / 3.711 | 1.319 / 4.863 | 0.775 / 2.919 |

### Throughput, round 1 (base vs the first fix)

| appendfsync | clients | pipeline | master (base) | fix (under p.mu) | fix / base | base p50 / p99 ms | fix p50 / p99 ms |
|---|---|---|---|---|---|---|---|
| everysec | 1 | 1 | 25,649 (25,374-26,119) | 24,053 (23,976-24,573) | 93.8% | 0.031 / 0.071 | 0.039 / 0.079 |
| everysec | 1 | 16 | 216,979 (167,259-217,037) | 199,067 (194,381-208,554) | 91.7% | 0.063 / 0.127 | 0.071 / 0.127 |
| everysec | 10 | 1 | 66,693 (64,133-70,985) | 69,104 (66,457-70,355) | 103.6% | 0.087 / 0.231 | 0.087 / 0.167 |
| everysec | 10 | 16 | 545,260 (536,053-561,880) | 465,724 (453,767-507,836) | 85.4% | 0.215 / 1.039 | 0.263 / 1.167 |
| everysec | 50 | 1 | 69,177 (67,519-69,950) | 69,480 (67,803-70,833) | 100.4% | 0.375 / 0.639 | 0.375 / 0.567 |
| everysec | 50 | 16 | 658,454 (653,100-660,725) | 518,272 (507,597-524,040) | 78.7% | 0.967 / 4.007 | 1.327 / 4.927 |
| no | 1 | 1 | 27,011 (26,821-27,114) | 25,636 (24,879-25,812) | 94.9% | 0.031 / 0.055 | 0.039 / 0.055 |
| no | 1 | 16 | 223,834 (220,845-224,045) | 213,165 (206,062-214,193) | 95.2% | 0.063 / 0.103 | 0.071 / 0.103 |
| no | 10 | 1 | 68,566 (65,802-71,715) | 70,176 (68,418-70,517) | 102.3% | 0.087 / 0.175 | 0.087 / 0.175 |
| no | 10 | 16 | 548,531 (529,962-560,365) | 507,698 (485,580-510,774) | 92.6% | 0.223 / 0.951 | 0.247 / 1.063 |
| no | 50 | 1 | 67,893 (67,877-70,761) | 69,116 (68,386-69,116) | 101.8% | 0.383 / 0.783 | 0.375 / 0.775 |
| no | 50 | 16 | 665,557 (632,496-665,726) | 509,883 (502,782-529,292) | 76.6% | 0.999 / 3.815 | 1.343 / 5.031 |

What the numbers show:
- Final code vs master, same session: 1 client 92.0-98.4% (everysec 1x1 is the largest drop, 25,932 to
  23,851; p50 0.031 to 0.039 ms: the reply now waits for one `write(2)`). 10-50 clients without
  pipelining 97.9-100.3%. 10-50 clients with pipeline 16: 113.9-118.1%, p99 down from 0.911-3.791 ms to
  0.527-2.951 ms, because the batch write no longer holds `p.mu`, which master's `aofWriter` did.
- The first fix (write under `p.mu`) lost 7-24% at 10-50 clients with pipeline 16 in both rounds.
- Session noise: the research measured up to 39% between sessions at 1x16; here `fix` at
  everysec 1x16 was 199,067 in round 1 and 146,096 in round 2 with unchanged code, and master moved
  3-8% between rounds at several points. Treat single-point differences under about 10% as noise.

### Crash loss (`docker kill -s KILL`, 5 runs per row)

| build | appendfsync | connections | runs with loss | missing acked writes per run | applied, not acked, per run |
|---|---|---|---|---|---|
| master (round 1) | everysec | 1 | 2 of 5 | 0, 0, 1, 0, 1 | 0, 0, 0, 0, 0 |
| master (round 1) | everysec | 50 | 3 of 5 | 0, 1, 2, 4, 0 | 0, 0, 0, 0, 0 |
| master (round 1) | no | 1 | 0 of 5 | 0, 0, 0, 0, 0 | 0, 0, 0, 0, 0 |
| master (round 1) | no | 50 | 5 of 5 | 50, 1, 124, 14, 3 | 0, 0, 0, 0, 0 |
| fix (round 1) | everysec | 1 | 0 of 5 | 0, 0, 0, 0, 0 | 0, 0, 0, 0, 0 |
| fix (round 1) | everysec | 50 | 0 of 5 | 0, 0, 0, 0, 0 | 1, 13, 2, 0, 11 |
| fix (round 1) | no | 1 | 0 of 5 | 0, 0, 0, 0, 0 | 0, 0, 0, 0, 0 |
| fix (round 1) | no | 50 | 0 of 5 | 0, 0, 0, 0, 0 | 0, 4, 2, 0, 0 |
| fix2 (round 2, final) | everysec | 1 | 0 of 5 | 0, 0, 0, 0, 0 | 0, 0, 0, 0, 0 |
| fix2 (round 2, final) | everysec | 50 | 0 of 5 | 0, 0, 0, 0, 0 | 0, 2, 22, 18, 14 |
| fix2 (round 2, final) | no | 1 | 0 of 5 | 0, 0, 0, 0, 0 | 0, 0, 0, 0, 0 |
| fix2 (round 2, final) | no | 50 | 0 of 5 | 0, 0, 0, 0, 0 | 1, 29, 2, 0, 3 |

Acknowledged writes per run: master 56,479-112,958 (1 connection) and 354,545-752,580 (50); fix2
50,814-108,471 and 336,621-716,109. Raw lines:

```
base,everysec,conns=1: acked=85414/110348/56479/86958/112958 missing=0/0/1/0/1
base,everysec,conns=50: acked=560040/701162/354545/547715/710571 missing=0/1/2/4/0
base,no,conns=1: acked=85995/113720/58609/87165/112035 missing=0/0/0/0/0
base,no,conns=50: acked=511327/736362/383608/576354/752580 missing=50/1/124/14/3
fix,everysec,conns=1: acked=80379/108042/52620/81277/108238 missing=0 (all)
fix,everysec,conns=50: acked=456936/632328/323565/473648/642169 missing=0 (all)
fix,no,conns=1: acked=70642/58511/41745/81054/102964 missing=0 (all)
fix,no,conns=50: acked=452617/584391/301642/455840/635209 missing=0 (all)
fix2,everysec,conns=1: acked=81448/103759/50814/78727/103905 missing=0 (all)
fix2,everysec,conns=50: acked=525805/641933/336621/515229/711967 missing=0 (all)
fix2,no,conns=1: acked=79812/103751/51000/81591/108471 missing=0 (all)
fix2,no,conns=50: acked=541753/716109/342900/533301/702071 missing=0 (all)
```

"Applied, not acked" is a write whose bytes reached the kernel but whose reply was not read before the
kill; it is expected and harmless (Redis shows the same under `always` in the research log).
SIGKILL leaves the page cache intact, so these runs test write-before-reply, not fsync; power loss was
not tested.

## Concerns and limits

- A write error under `everysec`/`no` still acknowledges the batch it failed for (MISCONF applies to later
  writes, as before). That is gap G5 of the design and is not changed here.
- The gate is global: any client whose flush finds AOF bytes pending writes them, including a client that
  only read. This matches Redis (all replies of an iteration wait for the AOF write) and means a reader
  never sees a value that `kill -9` could lose; the cost is one `write(2)` shared per batch.
- A large reply produced while AOF bytes are pending is held in memory until the command ends instead of
  being streamed at 64 KiB; it is sent right after the batch is written.
- Pub/sub and MONITOR pushes do not pass the gate, so a subscriber can see a PUBLISH or keyspace event a
  moment before the write's AOF bytes are written (unchanged from master).
- `TestAOF_ConfigSetAppendonlyKeepsData/rewrite-in-progress` failed reliably on master, but in principle
  the enabling goroutine could start after the hold is released; it does not depend on that for GREEN.
- `cfg.AppendFsync` is still read without synchronisation (gap G10, unchanged).
- Existing e2e `TestAOFSurvivesRestart/always` is timing-bound on macOS (see Checks run).
