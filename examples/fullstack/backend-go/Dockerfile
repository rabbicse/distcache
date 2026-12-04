# backend-go with the built React app. Build context: examples/fullstack
#   docker build -f backend-go/Dockerfile -t distcache-leaderboard-react .
FROM node:26-alpine AS web
WORKDIR /web
COPY frontend-react/package.json frontend-react/package-lock.json ./
RUN npm ci
COPY frontend-react/ ./
RUN npm run build

FROM golang:1.27.3 AS api
WORKDIR /src
COPY backend-go/go.mod backend-go/go.sum ./
RUN go mod download
COPY backend-go/*.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/leaderboard-api .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=api /out/leaderboard-api /leaderboard-api
COPY --from=web /web/dist /static
ENV STATIC_DIR=/static PORT=8081
EXPOSE 8081
ENTRYPOINT ["/leaderboard-api"]
