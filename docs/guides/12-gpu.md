# Guide 12 — GPU vector search

`distcache-gpu` is an optional helper program. It keeps the vectors of large
vector sets in the memory of an NVIDIA GPU and answers exact top-k searches
for the server. With no helper, or with `vset-gpu off`, DistCache behaves
exactly as without this feature.

## 1. What it does and when

An ordinary `VSIM` walks the HNSW graph on the CPU and is approximate. A
`VSIM ... TRUTH` scans every element and is exact, which is slow on a large
set. The GPU scans every element too, and does many queries at once.

The server sends a `VSIM` to the helper when all of these hold:

- a helper is connected and the set has a current mirror (a copy of its
  vectors in the helper; sets under `vset-gpu-min-size` elements have none),
- the command has no `FILTER`, the quantization is Q8 or `NOQUANT` (`BIN`
  stays on the CPU), and `COUNT` is at most `vset-gpu-max-count`,
- and either `TRUTH` was given, or (only with `vset-gpu auto`, which is not
  the default) the CPU is saturated: at least `vset-gpu-busy` goroutines are
  waiting for a CPU (the Go run queue, sampled every 5 ms while busy routing
  is possible).

The default, `vset-gpu truth-only`, sends only `VSIM ... TRUTH` to the GPU.
Busy routing (`auto`) is opt-in because it cost throughput where it was
measured: an i7-6700 (server on 4 CPUs) with a GTX 970, 200,000 random
100-dimensional Q8 vectors, `COUNT 10`, 15 s per run:

| Clients | `truth-only` searches/s (p50 / p99 ms) | `auto` searches/s (p50 / p99 ms) |
|---|---|---|
| 8 | 7,918 (0.88 / 2.5) | 7,953 (0.87 / 2.5) |
| 50 | 7,955 (4.6 / 24.1) | 5,780 (9.4 / 14.7) |
| 100 | 7,932 (11.6 / 25.7) | 6,516 (16.2 / 24.1) |

`auto` lowered p99 at 50 clients but did 18-27% fewer searches. Turn it on
only if your own measurements show a gain, for example with a faster GPU or
a slower CPU per query.

Everything else runs on the CPU as before. In `net-mode epoll`, only a
`VSIM ... TRUTH` is routed; a normal `VSIM` from an epoll client stays on the
CPU, so busy routing applies to the default `net-mode goroutine`.

A routed normal `VSIM` returns exact results, the same as `TRUTH` would. That
is a valid and more accurate answer to an approximate query. Q8 distances and
`WITHSCORES` values are identical to the CPU's for the same stored vectors;
`NOQUANT` is built to give the same bits too. Elements with exactly equal
distances may come in a different order, as on the CPU.

No shard lock is held while the helper works. If the helper is slow (longer
than `vset-gpu-timeout-ms`), behind on updates, out of GPU memory, gone, or
speaks another protocol version, or the set changed during the search, the
search runs on the CPU. The client sees no error; `INFO gpu` counts each
fallback by reason.

<!-- TODO(controller): add the measured numbers for Gate 1 (TRUTH routing,
GloVe-100) here. No figures are claimed until then. -->

## 2. Requirements

- Linux with an NVIDIA GPU of compute capability 5.2 or newer (the kernels
  are built for sm_52 with PTX, so newer cards JIT) and the NVIDIA driver.
- To build: the CUDA 12 toolkit (`nvcc`), Go, and a C toolchain. The helper
  is its own Go module (`gpu/`) and is the only part of DistCache that uses
  cgo; the server stays standard-library only.
- One helper per server. Several servers sharing one GPU is not supported;
  if you do it, split the card by hand with each helper's `--gpu-mem-limit`.
- Only the vectors are copied to the GPU; names and attributes stay in the
  server.

## 3. Docker

The GPU image is built from `deploy/docker/Dockerfile.gpu` and is not
published; build it locally:

```sh
make docker-gpu        # docker build -f deploy/docker/Dockerfile.gpu -t distcache:dev-gpu .
docker run --rm --device nvidia.com/gpu=all -p 127.0.0.1:7390:7390 \
  -v distcache-data:/data distcache:dev-gpu
```

`--gpus all` works as well. The host needs the NVIDIA Container Toolkit. The
entrypoint (`gpu-entrypoint.sh`) starts `distcache-gpu --socket
/data/distcache-gpu.sock` when `nvidia-smi -L` succeeds inside the container,
then runs `distcache-server` with the same arguments as the plain image
(`--dir /data --protected-mode no`). Without a GPU only the server runs, and
`INFO gpu` shows `gpu_helper:disconnected`. Password and other settings work
as in [guide 3](03-deployment.md#6-docker).

The image is `nvidia/cuda:12.4.1-runtime-ubuntu22.04` and runs as uid 65532.

## 4. Without Docker

```sh
cd gpu
make build                      # nvcc kernels, then go build -tags cuda -> gpu/bin/distcache-gpu
sudo install -m 0755 bin/distcache-gpu /usr/local/bin/
```

Run it as the user that runs the server, with the socket in the server's
`dir`:

```sh
distcache-gpu --socket /var/lib/distcache/distcache-gpu.sock
```

The server looks for `<dir>/distcache-gpu.sock`, tries at start and every 5
seconds while it is not connected, and logs once. Either program can start
first. The socket has mode 0600.

For systemd, install `deploy/systemd/distcache-gpu.service` next to
`distcache.service`; it runs as the `distcache` user and starts before the
server (`Before=distcache.service`). The server does not require it.

A build without the `cuda` tag (a plain `go build ./...` in `gpu/`) gives a
helper that searches on the CPU (`--backend cpu`). It exists for tests; it is
not faster than the server.

### Helper flags

| Flag | Default | Meaning |
|---|---|---|
| `--socket` | required | unix socket to listen on |
| `--backend` | `cuda` with the tag, else `cpu` | `cuda` or `cpu` |
| `--gpu-mem-limit` | 90% of free GPU memory at start | memory budget for mirrors: bytes (`3gb`, `512mb`) or a percentage of free memory (`80%`) |
| `--batch-wait` | `200us` | how long a batch waits for more searches after its first |
| `--batch-max` | `256` | most searches in one batch |
| `--threads` | GOMAXPROCS | goroutines of the `cpu` backend |
| `--log-level` | `info` | `debug`, `info`, `warn`, `error` |

The helper logs the device name, compute capability and memory; it never logs
vectors.

## 5. Configuration

All six parameters can be set in the config file, on the command line, or live
with `CONFIG SET`.

| Parameter | Default | Meaning |
|---|---|---|
| `vset-gpu` | `truth-only` | `truth-only`: route only `TRUTH`; `auto`: route `TRUTH` and busy searches (opt-in, see section 1); `off`: never use the helper (it is disconnected) |
| `vset-gpu-socket` | empty, meaning `<dir>/distcache-gpu.sock` | the helper's unix socket |
| `vset-gpu-min-size` | `100000` | elements a set needs before it is mirrored; smaller sets never touch the GPU |
| `vset-gpu-busy` | `0`, meaning GOMAXPROCS | goroutines waiting for a CPU that count as saturated |
| `vset-gpu-max-count` | `1000` | largest `COUNT` that is routed |
| `vset-gpu-timeout-ms` | `1000` | how long a routed search waits before it runs on the CPU |

GPU memory is the helper's budget: it accepts a mirror only if it fits under
`--gpu-mem-limit`. As a size guide, 1,000,000 Q8 vectors of 768 dimensions
take about 0.77 GB (one byte per component plus a small range per vector);
unquantized vectors take four times that.

## 6. Watching it

`INFO gpu` (not in the plain `INFO`; ask for it by name, or use `INFO all`):

| Field | Meaning |
|---|---|
| `gpu_helper` | `connected`, `disconnected` or `off` (`vset-gpu off`) |
| `gpu_device` | device name the helper reported |
| `gpu_compute` | compute capability, such as `8.6` |
| `gpu_mem_used`, `gpu_mem_total` | the helper's mirror memory in use, and its budget, in bytes |
| `gpu_mirrors` | sets currently mirrored |
| `gpu_routed_truth`, `gpu_routed_busy` | searches answered by the GPU, by why they were routed |
| `gpu_fallback_stale` | the mirror was behind or the set changed during the search |
| `gpu_fallback_version` | helper protocol version not accepted |
| `gpu_fallback_timeout` | no answer within `vset-gpu-timeout-ms` |
| `gpu_fallback_error` | any other helper error |
| `gpu_fallback_nomirror` | the set had no mirror (too small, no room, not yet built) |
| `gpu_batches` | batches the helper ran |
| `gpu_avg_batch` | average searches per batch |
| `gpu_avg_batch_us` | average GPU time per batch, in microseconds |

The web console's Server page has a GPU tab with the same fields, shown only
when the helper is connected or disconnected (not when `vset-gpu off`).

## 7. Troubleshooting

- `gpu_helper:disconnected`: the helper is not running, or the socket is not
  where the server looks. Compare `vset-gpu-socket` (or `<dir>`) with the
  helper's `--socket`, and check that both run as the same user.
- Counters under `gpu_fallback_*` growing: `gpu_fallback_timeout` means the
  helper is slow or overloaded (raise `vset-gpu-timeout-ms` or shrink
  `--batch-max`); `gpu_fallback_nomirror` means the sets are small or the
  GPU memory budget is full.
- No GPU in the container: check `docker run ... nvidia-smi -L` with the same
  flags; the entrypoint prints a message to stderr when it finds none.
