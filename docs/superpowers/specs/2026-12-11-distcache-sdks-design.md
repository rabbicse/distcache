# DistCache SDKs for Go, Python and Node: design

Date: 2026-12-11. Status: approved 2026-12-11.

## Intent

Developers can already use DistCache with any Redis client. That is our biggest adoption lever,
and it stays. What they lack is a package named `distcache`. Without one they:
- have to find DistCache features without help;
- send DistCache-only options as raw commands (`rdb.Do(ctx, "SET", k, v, "EX", 60, "COMPRESS")`);
- get defaults wrong, such as cluster mode, the password from the environment, and per-connection
  `CLIENT COMPRESSION` with a pool.

The SDKs are **thin layers on the standard Redis client of each language**. They are not new
protocol clients.

## Goals
- `distcache` packages for **Go, Python and Node**. Each wraps the client the language already
  trusts and gives access to it unchanged, so all existing Redis code and docs still apply.
- One-line connect that follows DistCache's conventions:
  - `DISTCACHE_URL` (or host/port);
  - `DISTCACHE_PASSWORD`, plus `DISTCACHE_USERNAME` for ACL users;
  - `rediss://` for TLS;
  - automatic choice of a single-node or cluster client (asks the seed node `INFO cluster`, or
    takes an explicit option).
- Typed helpers for what plain clients don't cover well:
  - **compression:** `COMPRESS`/`NOCOMPRESS` on SET (with every SET option), `OBJECT COMPRESSION`,
    and a client-wide compression mode applied to **every pooled connection on connect**, which
    fixes the pool trap described in guide 08;
  - **vector sets:** VADD/VSIM/VREM/VCARD/VDIM/VEMB/VINFO/VGETATTR/VSETATTR with typed results.
    These are thin pass-throughs where the base client already has them;
  - **server info:** typed `ServerInfo` (version, role, cluster, compression ratio, memory) so the
    SDK can tell it is talking to DistCache and say so in errors.
- The same names and options across the three languages, each written in that language's idiom.
- Tested against a real DistCache server, single node and a 3-primary cluster, in CI and on .50.

## Non-goals (v1)
- Our own RESP, pooling or cluster-routing code.
- The protobuf port: guide 06 already says it is for programs that don't want a Redis client.
- The HTTP/3 gateway client: it is for browsers and mobile, and needs quic-go and similar libraries.
  Possible later as a separate package.
- Java, Kotlin, PHP, Ruby, Rust and C#: they come later, based on demand.

## Anti-goals
- Hiding or replacing the base client. Users must always be able to reach the underlying
  go-redis/redis-py/ioredis object.
- Making DistCache look incompatible with Redis. The README and the Connect page keep "any Redis
  client works" as the first option.
- Heavy dependencies beyond the base client.

## Constraints
- The server's root Go module stays **stdlib-only**. SDKs live in their own modules or packages.
- Base clients, matching `examples/`:
  - **go-redis v9** (examples use v9.23.0);
  - **redis-py ≥ 5.2** (examples pin 5.2.1); support 5.x and 6.x;
  - **ioredis 5** (examples use 5.4.1). Its cluster client is built in, and the Connect page and
    examples already use it.
- Language floors:
  - Go: the base client's floor (no newer than the repo's Go 1.27, and lower if go-redis allows it);
  - Python ≥ 3.9;
  - Node ≥ 18, written in TypeScript and shipping ESM + CJS builds with `.d.ts`.
- Tests run on the Linux test host (.50) or in CI, never on the Mac.
- Commits authored by Md Mehedi Hasan, with no AI trailers.

## Approaches considered
1. **From-scratch native clients.** Full control, but years of pooling, cluster and RESP3 edge cases
   in three languages, and less trusted. Rejected.
2. **Thin wrappers on standard clients (chosen).** Small code, inherits mature clients, and users
   keep their Redis knowledge.
3. **Docs and snippets only.** Zero code, but no `distcache` package to find and no typed
   compression. The Connect page already covers this level.

## Layout and naming (proposal)
Monorepo, in this repository, as separate projects (same pattern as `gateway/` and `src/test/e2e`):
```
sdk/go/       module github.com/rabbicse/distcache/sdk/go   (package distcache)
sdk/python/   PyPI "distcache"  (package distcache), pyproject + hatchling
sdk/node/     npm  "distcache"  (TypeScript, tsup)
sdk/README.md feature matrix, versioning, how to test
```
- **Registry names:** if `distcache` is taken on PyPI or npm, the fallback is
  `distcache-client` / `@rabbicse/distcache`. This is checked before publishing.
- **Versioning:** independent semver per SDK, starting at 0.1.0. Go tags `sdk/go/v0.1.0`.

## API shape (same concepts in all three)
| Concept | Go | Python | Node |
|---|---|---|---|
| connect | `distcache.New(ctx, distcache.Options{...})` / `distcache.FromEnv(ctx)` | `distcache.connect(url=None, **opts)` / async `distcache.asyncio.connect` | `await connect(opts?)` |
| base client | `c.Redis()` → `redis.UniversalClient` | `c.redis` | `c.redis` (Redis \| Cluster) |
| set with compression | `c.Set(ctx, k, v, distcache.SetOpts{TTL, Compress: distcache.On})` | `c.set(k, v, ex=60, compress=True)` | `c.set(k, v, {ex: 60, compress: true})` |
| compression of a key | `c.ObjectCompression(ctx, k)` | `c.object_compression(k)` | `c.objectCompression(k)` |
| client-wide mode | `Options.Compression = On/Off/Default`, applied per connection on connect | `compression="on"` | `{compression: 'on'}` |
| vector sets | `c.VAdd`, `c.VSim(... VSimOpts)` → `[]VSimResult` | `c.vadd`, `c.vsim(...)` | `c.vadd`, `c.vsim(...)` |
| server info | `c.ServerInfo(ctx)` | `c.server_info()` | `c.serverInfo()` |

Every other command goes straight to the base client.

## Testing
- **Unit tests:** option parsing, env precedence, argument building for SET and VSIM (exact argv
  checks), and reply parsing.
- **Integration tests:** against a DistCache started in Docker from the repo build (single node,
  and a 3-primary + 3-replica cluster): connect, auth via env, cluster auto-detect, compression
  round-trip (`OBJECT COMPRESSION` = lz4 when on), the pool trap (every pooled connection
  compresses), vector add/search, and failover tolerance through the base client.
- **CI:** a job per SDK (go test; pytest on 3.9 and 3.13; node 18 and 22), using the server image.

## Docs and integration
- `sdk/<lang>/README.md` with quickstart.
- `docs/getting-started/<lang>.md` gains "DistCache SDK" as the first option and "any Redis client"
  as the second.
- The web console **Connect** page gets a "DistCache SDK" tab per language (Go, Python, Node).
- `examples/go|python|node` stay on the plain clients, plus a new `examples/<lang>-sdk` each.

## Publishing
Publishing to PyPI or npm, and tagging the Go module, are outward-facing and need explicit
approval from the user at release time. v1 work ends with packages built and tested locally, not
published.

## Left to the builder
- Internal file structure per SDK, error types, logging hooks.
- Exactly which vector-set commands the base clients already type (wrap them, don't duplicate).
- Whether the async Python API ships in v1, or right after if it doubles the work.
