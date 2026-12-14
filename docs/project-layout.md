# Project layout

All Go code lives under `src/`. The module root is the repository root, so
import paths are `github.com/rabbicse/distcache/src/internal/...`, and Go's
`internal` rule means only code under `src/` may import those packages.

```
src/cmd/          distcache-server, distcache-cli, distcache-bench, vectorbench, gencommands (writes docs/commands.md), democapture (records the console demo)
src/internal/     server, storage, ds, resp, lua, config, logger, web, cli, term, testutil
src/test/         functional/, e2e/ (own Go module), load/ (build tag "load")
gateway/          distcache-gateway, the HTTP/3 JSON gateway (own Go module)
examples/         client and framework examples (one project per folder)
deploy/           distcache.conf, docker/, kubernetes/, systemd/
scripts/          release, benchmarks, diagrams, wiki
bench/results/    raw benchmark output
docs/             architecture, diagrams, features, commands, compatibility, benchmarks, testing, guides
```

Which package does what inside the server is in the
[code map](architecture.md#9-code-map) of the architecture page. The test
suites and where they live are in [testing.md](testing.md).

## Generated files

- `docs/commands.md` is written by `make docs-commands` from the command
  table. CI fails if it is stale, so do not edit it by hand.
- The diagrams in `docs/diagrams` are generated from the JSON sources in
  `docs/diagrams/src`; see [diagrams](diagrams/README.md#regenerating).
- The GitHub wiki is generated from `docs/` by `make wiki`
  (`scripts/wiki.sh <outdir>`). Edit the files in `docs/`, not the wiki.

## Contributing

Issues and pull requests are welcome. Run `make test` and `make lint` before
sending a change, and `make docs-commands` if you change the command table.
Report vulnerabilities privately as described in
[SECURITY.md](../SECURITY.md).

## Credits

- [Redis](https://github.com/redis/redis): the reference for behaviour and protocol.
- https://www.youtube.com/watch?v=sRXIRikME14&t=178s: inspiration and background.
- Diagrams generated with [archify](https://github.com/tt-a1i/archify).
