// Command leaderboard-htmx is the DistCache fullstack demo (a live
// leaderboard with chat) as one Go server: html/template pages, htmx for the
// forms and the htmx SSE extension for live updates. No JavaScript build step;
// htmx is vendored in static/ and embedded in the binary.
//
// Environment:
//
//	DISTCACHE_ADDR      host:port of DistCache (default localhost:7390)
//	DISTCACHE_PASSWORD  optional AUTH password
//	PORT                HTTP port (default 8082)
//	KEY_PREFIX          key namespace (default ex:fs:, shared with backend-go)
//	TRUST_PROXY         1 to trust X-Forwarded-For/-Proto (only behind a proxy that sets them)
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/redis/go-redis/v9"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func main() {
	rdb := redis.NewClient(&redis.Options{
		Addr:     env("DISTCACHE_ADDR", "localhost:7390"),
		Password: os.Getenv("DISTCACHE_PASSWORD"),
	})
	defer rdb.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("cannot reach DistCache at %s: %v", rdb.Options().Addr, err)
	}
	cancel()

	store := NewStore(rdb, env("KEY_PREFIX", "ex:fs:"))
	proxy := Proxy(os.Getenv("TRUST_PROXY") == "1")
	addr := ":" + env("PORT", "8082")
	log.Printf("listening on %s, DistCache at %s", addr, rdb.Options().Addr)
	// No WriteTimeout: the SSE stream stays open as long as the browser does.
	srv := &http.Server{Addr: addr, Handler: NewWeb(store, proxy).Handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
