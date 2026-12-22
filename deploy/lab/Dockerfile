# distcache-lab container image: Bench Lab, the web app that starts Redis and
# DistCache side by side in Docker, runs the same workload against each and
# stores the results (lab/, its own stdlib-only Go module).
#
#   docker build -f deploy/lab/Dockerfile -t distcache-lab:dev .     (make docker-lab)
#   docker compose -f deploy/lab/compose.yaml up --build             (the usual way to run it)
#
# The image holds distcache-lab and a distcache-server built from this
# repository, both in /usr/local/lib/distcache-lab: the lab copies them into a
# labelled volume that the stock redis:8.12.2 target and load containers mount.
#
# The lab drives Docker through the Engine API, so it needs the host's socket
# mounted (-v /var/run/docker.sock:/var/run/docker.sock). Whoever can use that
# socket is root on the host, and the socket's group differs from host to
# host, so the image runs as root: an unprivileged user would gain nothing
# but a permission error. Publish the UI on 127.0.0.1 only (compose.yaml
# does); listening on 0.0.0.0 inside the container, the lab writes a
# generated password to /data/lab.password unless DISTCACHE_LAB_PASSWORD or
# DISTCACHE_LAB_PASSWORD_FILE is set.
FROM --platform=$BUILDPLATFORM golang:1.27.4@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=
ARG GIT_COMMIT=
WORKDIR /src
COPY go.mod ./
COPY src ./src
COPY lab ./lab
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w ${VERSION:+-X github.com/rabbicse/distcache/src/internal/server.Version=$VERSION}" \
      -o /out/distcache-server ./src/cmd/distcache-server
RUN cd lab && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w ${VERSION:+-X main.Version=$VERSION} ${GIT_COMMIT:+-X main.GitCommit=$GIT_COMMIT}" \
      -o /out/distcache-lab ./cmd/distcache-lab

FROM alpine:3.22
LABEL org.opencontainers.image.title="DistCache Bench Lab" \
      org.opencontainers.image.description="Runs Redis and DistCache side by side in Docker and stores comparable results" \
      org.opencontainers.image.source="https://github.com/rabbicse/distcache" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.authors="Md Mehedi Hasan <rabbi.se@gmail.com>"
COPY --from=build /out/distcache-server /out/distcache-lab /usr/local/lib/distcache-lab/
RUN ln -s /usr/local/lib/distcache-lab/distcache-lab /usr/local/bin/distcache-lab \
    && mkdir -p /data
# Root on purpose: see the header (the Docker socket's group differs per host).
USER root
EXPOSE 7480
VOLUME /data
ENTRYPOINT ["distcache-lab","serve","--listen","0.0.0.0:7480","--data","/data"]
