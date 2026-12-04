# go-htmx: one binary, templates and htmx embedded. Build context: examples/fullstack
#   docker build -f go-htmx/Dockerfile -t distcache-leaderboard-htmx .
FROM golang:1.27.3 AS build
WORKDIR /src
COPY go-htmx/go.mod go-htmx/go.sum ./
RUN go mod download
COPY go-htmx/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/leaderboard-htmx .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/leaderboard-htmx /leaderboard-htmx
ENV PORT=8082
EXPOSE 8082
ENTRYPOINT ["/leaderboard-htmx"]
