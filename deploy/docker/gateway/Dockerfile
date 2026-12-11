# distcache-gateway container image: the HTTP gateway for browsers and
# mobile apps (see docs/guides/09-gateway.md).
#
#   docker build -f deploy/docker/gateway/Dockerfile -t distcache-gateway:dev .     (make docker-gateway)
#
# The default target is the gateway on a distroless base, running as an
# unprivileged user. It needs a token file and a certificate, for example:
#
#   docker run --rm -p 8443:8443/tcp -p 8443:8443/udp \
#     -v "$PWD/tokens.json:/etc/distcache-gateway/tokens.json:ro" \
#     -v "$PWD/tls:/etc/distcache-gateway/tls:ro" \
#     -e DISTCACHE_GATEWAY_UPSTREAM=distcache:7390 \
#     distcache-gateway:dev \
#     --tls-cert /etc/distcache-gateway/tls/cert.pem --tls-key /etc/distcache-gateway/tls/key.pem
#
# The "bench" target is an Alpine image with gateway-bench and tc
# (iproute2), used by scripts/gateway-netem.sh as the load client:
#
#   docker build -f deploy/docker/gateway/Dockerfile --target bench -t distcache-gateway-bench:dev .
#
# The gateway is its own Go module (gateway/); its one outside dependency is
# quic-go, for HTTP/3. The build needs only that directory (and fetches the
# module).
#
# HTTP/3 listens on UDP 8443: publish it as 8443/udp. quic-go asks for 7 MiB
# UDP socket buffers; net.core.rmem_max and net.core.wmem_max are host-wide,
# not per container, so no --sysctl can raise them. Set them on the host
# (sudo sysctl -w net.core.rmem_max=7500000 net.core.wmem_max=7500000) or
# accept smaller buffers and quic-go's one-line warning.
FROM --platform=$BUILDPLATFORM golang:1.27.4@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=
WORKDIR /src
COPY gateway/go.mod gateway/go.sum ./
RUN go mod download
COPY gateway ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w ${VERSION:+-X main.Version=$VERSION}" \
      -o /out/distcache-gateway ./cmd/distcache-gateway \
    && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" \
      -o /out/gateway-bench ./cmd/gateway-bench

FROM alpine:3.22 AS bench
RUN apk add --no-cache iproute2 iproute2-tc
COPY --from=build /out/gateway-bench /usr/local/bin/gateway-bench
ENTRYPOINT ["sleep", "infinity"]

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS gateway
LABEL org.opencontainers.image.title="DistCache gateway" \
      org.opencontainers.image.description="HTTP gateway for browsers and mobile apps in front of DistCache" \
      org.opencontainers.image.source="https://github.com/rabbicse/distcache" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.authors="Md Mehedi Hasan <rabbi.se@gmail.com>"
COPY --from=build /out/distcache-gateway /distcache-gateway
USER 65532:65532
# TCP for HTTP/1.1 and HTTP/2; UDP for HTTP/3.
EXPOSE 8443/tcp 8443/udp
ENV DISTCACHE_GATEWAY_TOKENS=/etc/distcache-gateway/tokens.json
ENTRYPOINT ["/distcache-gateway"]
