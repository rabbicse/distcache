// Command leaderboard-api is the Go backend of the DistCache fullstack demo:
// a live leaderboard with chat. It serves a JSON API and a Server-Sent Events
// stream, and in production also the built React app.
//
// Environment:
//
//	DISTCACHE_ADDR      host:port of DistCache (default localhost:7390)
//	DISTCACHE_PASSWORD  optional AUTH password
//	PORT                HTTP port (default 8081)
//	STATIC_DIR          built React app to serve (default ../frontend-react/dist, if present)
//	KEY_PREFIX          key namespace (default ex:fs:, shared with the go-htmx app)
//	TRUST_PROXY         1 to trust X-Forwarded-For/-Proto (only behind a proxy that sets them)
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"path/filepath"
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
	mux := NewAPI(store, proxy).Routes()

	static := env("STATIC_DIR", "../frontend-react/dist")
	if _, err := os.Stat(filepath.Join(static, "index.html")); err == nil {
		mux.Handle("GET /", spa(static))
		log.Printf("serving the React app from %s", static)
	} else {
		log.Printf("no React build in %s: API only (run the Vite dev server)", static)
	}

	addr := ":" + env("PORT", "8081")
	log.Printf("listening on %s, DistCache at %s", addr, rdb.Options().Addr)
	// No WriteTimeout: the SSE stream stays open as long as the browser does.
	srv := &http.Server{Addr: addr, Handler: limitBody(mux), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

// spa serves files from dir and falls back to index.html for unknown paths,
// so client-side routes still load the app.
func spa(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(filepath.Join(dir, filepath.Clean("/"+r.URL.Path))); err != nil {
			http.ServeFile(w, r, filepath.Join(dir, "index.html"))
			return
		}
		files.ServeHTTP(w, r)
	})
}
