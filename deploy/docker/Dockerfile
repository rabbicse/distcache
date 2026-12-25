# DistCache container image.
#
#   docker build -f deploy/docker/Dockerfile -t distcache:dev .       (make docker)
#   docker run --rm -p 127.0.0.1:7390:7390 -v distcache-data:/data distcache:dev
#   docker logs <container>        # shows the generated password
#   docker run --rm -it --network host --entrypoint /distcache-cli distcache:dev -p 7390
#
# To choose the password, mount it as a secret file with mode 0444 (the
# image runs as uid 65532, so the file must be readable by others; keep it in
# a private directory):
#
#   docker run --rm -p 127.0.0.1:7390:7390 -v distcache-data:/data \
#     -v "$PWD/pw:/run/secrets/distcache_password:ro" distcache:dev
#
# The build stage runs on the build machine's own architecture and
# cross-compiles, so a multi-architecture build (make docker-multiarch) needs
# no emulation. The result is one static binary on a distroless base, running
# as an unprivileged user with /data as its only writable path.
FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
ARG TARGETOS
ARG TARGETARCH
# Optional: --build-arg VERSION=1.2.0 stamps the version the server reports.
ARG VERSION=
WORKDIR /src
COPY go.mod ./
COPY src ./src
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w ${VERSION:+-X github.com/rabbicse/distcache/src/internal/server.Version=$VERSION}" \
      -o /out/distcache-server ./src/cmd/distcache-server \
    && mkdir /out/data
# The client, for `docker exec <container> /distcache-cli PING`: the base
# image has no shell, so it is run directly.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w ${VERSION:+-X github.com/rabbicse/distcache/src/internal/cli.Version=$VERSION}" \
      -o /out/distcache-cli ./src/cmd/distcache-cli

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
LABEL org.opencontainers.image.title="DistCache" \
      org.opencontainers.image.description="Redis-compatible multi-core in-memory server written in Go" \
      org.opencontainers.image.source="https://github.com/rabbicse/distcache" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.authors="Md Mehedi Hasan <rabbi.se@gmail.com>"
COPY --from=build /out/distcache-server /distcache-server
COPY --from=build /out/distcache-cli /distcache-cli
# The data directory belongs to the unprivileged user (uid 65532, "nonroot").
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
EXPOSE 7390 7380
VOLUME /data
# PING over loopback, in exec form (there is no shell). --server-auth finds
# the password the way the server does: DISTCACHE_PASSWORD, the file in
# DISTCACHE_PASSWORD_FILE, /run/secrets/distcache_password, or the one the
# server generated in /data; -e makes an error reply (NOAUTH, LOADING) a
# failure. A container started with another --port or --dir, or with the
# password in a config file or argument, needs its own --health-cmd. During
# the start period it checks every 2 s (Docker Engine 25 and later).
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --start-interval=2s --retries=3 \
  CMD ["/distcache-cli", "-t", "3", "--server-auth", "/data", "-e", "PING"]
ENTRYPOINT ["/distcache-server"]
# Protected mode is off because every container client is remote; without a
# password the server generates one (see docker logs) unless
# DISTCACHE_ALLOW_NO_AUTH=yes.
CMD ["--dir","/data","--protected-mode","no"]
