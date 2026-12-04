# DistCache container image.
#
#   docker build -f deploy/docker/Dockerfile -t distcache:dev .       (make docker)
#   docker run --rm -p 127.0.0.1:6379:6379 -v distcache-data:/data distcache:dev
#   docker logs <container>        # shows the generated password
#
# To choose the password, mount it as a secret file with mode 0444 (the
# image runs as uid 65532, so the file must be readable by others; keep it in
# a private directory):
#
#   docker run --rm -p 127.0.0.1:6379:6379 -v distcache-data:/data \
#     -v "$PWD/pw:/run/secrets/distcache_password:ro" distcache:dev
#
# The build stage runs on the build machine's own architecture and
# cross-compiles, so a multi-architecture build (make docker-multiarch) needs
# no emulation. The result is one static binary on a distroless base, running
# as an unprivileged user with /data as its only writable path.
FROM --platform=$BUILDPLATFORM golang:1.27.3@sha256:e519d3b0a5b285e5aa53ab9eef02bc6bbb9cb04608389b743a136a9ce75f0d1e AS build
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
EXPOSE 6379 7380
VOLUME /data
ENTRYPOINT ["/distcache-server"]
# Protected mode is off because every container client is remote; without a
# password the server generates one (see docker logs) unless
# DISTCACHE_ALLOW_NO_AUTH=yes.
CMD ["--dir","/data","--protected-mode","no"]
