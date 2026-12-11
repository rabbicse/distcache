//go:build pprof

// Profiling endpoint for development builds only. Built with -tags pprof, the
// server serves net/http/pprof on the address in DISTCACHE_PPROF (for example
// 127.0.0.1:6060). Release builds leave this file out, so they carry no
// profiling handler.
package main

import (
	"net/http"
	_ "net/http/pprof"
	"os"
	"runtime"
)

func init() {
	addr := os.Getenv("DISTCACHE_PPROF")
	if addr == "" {
		return
	}
	// Sample blocking and mutex contention as well, for lock profiles.
	runtime.SetBlockProfileRate(10_000)
	runtime.SetMutexProfileFraction(100)
	go func() { _ = http.ListenAndServe(addr, nil) }()
}
