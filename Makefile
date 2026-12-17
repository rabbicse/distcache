# DistCache developer tooling. Run `make help` for targets.
.PHONY: gateway test-gateway test-gpu test-gpu-cuda docker-gpu docker-gateway gateway-netem lab lab-bins test-lab docker-lab k6-showcase build test test-unit test-integration test-functional test-e2e test-load test-smoke test-examples test-fullstack test-all lint cover bench bench-report microbench docker docker-multiarch dist docs-commands wiki screenshots demo-gif fuzz help

help:
	@echo "targets: gateway test-gateway test-gpu test-gpu-cuda docker-gpu docker-gateway gateway-netem lab lab-bins test-lab docker-lab k6-showcase build test test-unit test-integration test-functional test-e2e test-load test-smoke test-examples test-fullstack test-all lint cover bench bench-report microbench docker docker-multiarch dist docs-commands wiki screenshots demo-gif fuzz"
	@echo "bench lab: lab (build), lab-bins (Linux binaries), test-lab [LAB_PKG=./test/] [LAB_RUN=regexp] (Linux + Docker), docker-lab (image distcache-lab:dev);"
	@echo "           run it with: docker compose -f deploy/lab/compose.yaml up --build, then open http://127.0.0.1:7480"

build:
	go build -o bin/distcache-server ./src/cmd/distcache-server
	go build -o bin/distcache-bench ./src/cmd/distcache-bench
	go build -o bin/distcache-cli ./src/cmd/distcache-cli

# The HTTP gateway is its own module in gateway/ (its one dependency is
# quic-go, for HTTP/3); see docs/guides/09-gateway.md. Its end-to-end tests build
# distcache-server from this repository.
gateway:
	cd gateway && go build -o ../bin/distcache-gateway ./cmd/distcache-gateway && go build -o ../bin/gateway-bench ./cmd/gateway-bench

test-gateway:
	cd gateway && go test -race -count=1 ./...

# The distcache-gpu helper is its own module in gpu/; test-gpu runs its tests
# on the pure-Go CPU backend, test-gpu-cuda adds the CUDA backend (needs a GPU).
test-gpu:
	cd gpu && go test ./...

test-gpu-cuda:
	cd gpu && go test -tags cuda ./...

docker-gateway:
	docker build -f deploy/docker/gateway/Dockerfile -t distcache-gateway:dev .

# HTTP/3 vs HTTP/2 vs HTTP/1.1 under emulated latency and loss (Linux, Docker).
gateway-netem:
	./scripts/gateway-netem.sh

# Bench Lab is its own module in lab/ (stdlib only): a web app that runs Redis
# and DistCache side by side in Docker and stores the results.
LAB_PKG ?= ./...
LAB_RUN ?=
lab:
	cd lab && go build -o ../bin/distcache-lab ./cmd/distcache-lab

# Linux binaries the lab uploads into the target containers when it runs natively.
lab-bins:
	mkdir -p bin/lab-linux
	CGO_ENABLED=0 GOOS=linux go build -trimpath -o bin/lab-linux/distcache-server ./src/cmd/distcache-server
	cd lab && CGO_ENABLED=0 GOOS=linux go build -trimpath -o ../bin/lab-linux/distcache-lab ./cmd/distcache-lab

# Runs on the Linux test host: needs Docker. -p 1: every lab test shares the
# one distcache-lab label, so one package's cleanup sees the other packages' objects.
# -timeout 40m: the end-to-end package (lab/test) runs whole benchmark runs.
test-lab:
	cd lab && LAB_DOCKER=1 go test -p 1 -race -count=1 -timeout 40m $(if $(LAB_RUN),-run '$(LAB_RUN)') $(LAB_PKG)

docker-lab:
	docker build -f deploy/lab/Dockerfile --build-arg GIT_COMMIT=$$(git rev-parse --short HEAD 2>/dev/null) -t distcache-lab:dev .

# k6 load tests of the fullstack demo and the gateway, against DistCache or
# Redis (Linux, Docker); BACKENDS="distcache redis" for a side by side.
k6-showcase:
	./scripts/k6-showcase.sh

# Test suites (see docs/testing.md):
#   unit         package tests beside the code, no server
#   integration  in-process server over TCP, one command family at a time
#   functional   user scenarios (cache, queue, leaderboard, locks, restart, replica)
#   e2e          the built binary driven by go-redis, in its own module
#   smoke        a running server (local build or container): RESP, console, login, one edit
#   load         sustained concurrent load with invariants; LOAD_* env vars
# `make test` runs unit, integration and functional together.
UNIT_PKGS = ./src/cmd/... ./src/internal/config/... ./src/internal/logger/... \
	./src/internal/resp/... ./src/internal/storage/... ./src/internal/ds/... \
	./src/internal/lua/... ./src/internal/web/edit/... ./src/internal/web/srvview/... ./src/internal/web/monitor/... ./src/internal/term/... ./src/internal/pbwire/... ./src/internal/compress/...

test:
	go test -race -count=1 ./...

test-unit:
	go test -race -count=1 $(UNIT_PKGS)

test-integration:
	go test -race -count=1 ./src/internal/server/... ./src/internal/testutil/... ./src/internal/cli/... ./src/internal/web

test-functional:
	go test -race -count=1 ./src/test/functional/...

# src/test/e2e is a separate module (it depends on go-redis; the server stays stdlib-only).
test-e2e:
	cd src/test/e2e && go test -race -count=1 ./...

# Not part of test-all: it runs for minutes. Examples:
#   make test-load LOAD_DURATION=2s
#   make test-load LOAD_ADDR=10.0.0.5:7390 LOAD_CLIENTS=200
test-load:
	go test -tags load -count=1 -timeout 60m -v ./src/test/load/...

# Smoke: one short pass over a running server (RESP, console, login, one edit).
# Without SMOKE_ADDR it builds and starts a local server; see docs/testing.md.
test-smoke:
	go test -tags smoke -count=1 -timeout 2m -v ./src/test/smoke/...

# Examples: every client example in examples/ in its language's Docker image
# against a DistCache container built from this checkout, and the fullstack demo
# under docker compose. Linux with Docker; not part of test-all. Pick examples
# with EXAMPLES="go rails" (scripts/examples-test.sh list); NOPW=1 runs them
# against a server without a password.
test-examples:
	scripts/examples-test.sh $(EXAMPLES)

test-fullstack:
	scripts/examples-fullstack-test.sh

test-all: test test-e2e test-smoke

lint:
	golangci-lint run ./...

cover:
	go test -count=1 -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

bench:
	./scripts/bench.sh

# Markdown report with SVG charts from benchmark output (src/cmd/benchreport):
#   make bench-report REPORT_IN="run1.csv run2.csv" REPORT_OUT=bench/report
REPORT_IN ?=
REPORT_OUT ?= bench-report
bench-report:
	@test -n "$(REPORT_IN)" || { echo 'usage: make bench-report REPORT_IN="file ..." [REPORT_OUT=dir]'; exit 2; }
	go run ./src/cmd/benchreport -o "$(REPORT_OUT)" $(REPORT_IN)

microbench:
	go test -run '^$$' -bench . -benchmem ./src/internal/server ./src/internal/resp ./src/internal/storage

docker:
	docker build -f deploy/docker/Dockerfile -t distcache:dev .

# GPU image (needs no GPU to build; the NVIDIA Container Toolkit to use it).
# Built locally only; see docs/guides/12-gpu.md.
docker-gpu:
	docker build -f deploy/docker/Dockerfile.gpu -t distcache:dev-gpu .

# Multi-architecture image (linux/amd64 + linux/arm64). Needs docker buildx;
# add "--push" through DOCKER_FLAGS to publish, for example:
#   make docker-multiarch IMAGE=ghcr.io/rabbicse/distcache:2.1.0 DOCKER_FLAGS=--push
IMAGE ?= distcache:dev
DOCKER_FLAGS ?=
docker-multiarch:
	docker buildx build --platform linux/amd64,linux/arm64 -f deploy/docker/Dockerfile -t $(IMAGE) $(DOCKER_FLAGS) .

# Release archives for Linux, macOS and Windows in dist/ (see scripts/release.sh).
dist:
	./scripts/release.sh

# Regenerate docs/commands.md from the command table.
docs-commands:
	go run ./src/cmd/gencommands > docs/commands.md

# Generate the GitHub wiki pages from docs/ into WIKI_OUT (see scripts/wiki.sh).
# To publish, point WIKI_OUT at a clone of the wiki repository and push it.
WIKI_OUT ?= bin/wiki
wiki:
	./scripts/wiki.sh $(WIKI_OUT)

# Web console screenshots and the README demo GIF (need Chrome; the GIF needs ffmpeg).
screenshots:
	scripts/screenshots.sh

demo-gif:
	scripts/demo-gif.sh

# Fuzz targets run one after another for FUZZTIME each. Patterns are anchored
# so FuzzDecode does not also match FuzzDecodeValue (go test refuses that).
FUZZTIME ?= 30s
fuzz:
	go test -run '^$$' -fuzz '^FuzzDecodeValue$$' -fuzztime $(FUZZTIME) ./src/internal/storage
	go test -run '^$$' -fuzz '^FuzzDecode$$' -fuzztime $(FUZZTIME) ./src/internal/storage
	go test -run '^$$' -fuzz '^FuzzLoadAOF$$' -fuzztime $(FUZZTIME) ./src/internal/server
	go test -run '^$$' -fuzz '^FuzzReplicaSync$$' -fuzztime $(FUZZTIME) ./src/internal/server
	go test -run '^$$' -fuzz '^FuzzReadValue$$' -fuzztime $(FUZZTIME) ./src/internal/resp
	go test -run '^$$' -fuzz '^FuzzReadCommand$$' -fuzztime $(FUZZTIME) ./src/internal/resp
	go test -run '^$$' -fuzz '^FuzzReadCommand_BufferedMatchesStreamed$$' -fuzztime $(FUZZTIME) ./src/internal/resp
	go test -run '^$$' -fuzz '^FuzzRequestReader$$' -fuzztime $(FUZZTIME) ./src/internal/pbwire
	go test -run '^$$' -fuzz '^FuzzAppendOp$$' -fuzztime $(FUZZTIME) ./src/internal/pbwire
	go test -run '^$$' -fuzz '^FuzzReadReply$$' -fuzztime $(FUZZTIME) ./src/internal/pbwire
	go test -run '^$$' -fuzz '^FuzzLZ4Decode$$' -fuzztime $(FUZZTIME) ./src/internal/compress
	go test -run '^$$' -fuzz '^FuzzRoundTrip$$' -fuzztime $(FUZZTIME) ./src/internal/compress
	go test -run '^$$' -fuzz '^FuzzDeflateDecode$$' -fuzztime $(FUZZTIME) ./src/internal/compress
	cd gateway && go test -run '^$$' -fuzz '^FuzzDecode$$' -fuzztime $(FUZZTIME) ./internal/pbcodec
