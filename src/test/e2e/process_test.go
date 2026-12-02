// End-to-end tests of the server binary as an operator runs it: startup from
// a config file with command-line overrides, what INFO reports about the
// process, and a clean shutdown on SIGTERM and SIGINT that keeps the data.

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// stopWith sends sig to the server and waits up to 10 s for it to exit,
// failing unless it exits cleanly.
func stopWith(t *testing.T, p *proc, sig os.Signal) {
	t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("server exited with %v after %v; log:\n%s", err, sig, p.log)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("server still running 10 s after %v; log:\n%s", sig, p.log)
	}
}

func TestConfigFileWithFlagOverrides(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "distcache.conf")
	body := "# test config\n" +
		"maxmemory 64mb\n" +
		"maxmemory-policy allkeys-lru\n" +
		"databases 4\n" +
		"hz 20\n"
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	p := startProcConf(t, dir, conf, "--maxmemory", "32mb")
	ctx := context.Background()

	get := func(name string) string {
		t.Helper()
		v, err := p.rc.ConfigGet(ctx, name).Result()
		if err != nil {
			t.Fatalf("CONFIG GET %s: %v", name, err)
		}
		return v[name]
	}
	if got := get("maxmemory"); got != strconv.Itoa(32<<20) {
		t.Errorf("maxmemory = %s, want the flag's 32mb (%d)", got, 32<<20)
	}
	if got := get("maxmemory-policy"); got != "allkeys-lru" {
		t.Errorf("maxmemory-policy = %s, want allkeys-lru from the file", got)
	}
	if got := get("hz"); got != "20" {
		t.Errorf("hz = %s, want 20 from the file", got)
	}
	// databases 4: indexes 0-3 exist, 4 does not.
	if err := p.rc.Do(ctx, "SELECT", "3").Err(); err != nil {
		t.Errorf("SELECT 3: %v", err)
	}
	if err := p.rc.Do(ctx, "SELECT", "4").Err(); err == nil {
		t.Error("SELECT 4 succeeded with databases 4")
	}
}

func TestInfoDescribesTheProcess(t *testing.T) {
	p := startProc(t, t.TempDir())
	if got, want := infoField(t, p.rc, "server", "process_id"), strconv.Itoa(p.cmd.Process.Pid); got != want {
		t.Errorf("process_id = %s, want %s", got, want)
	}
	port := p.rc.Options().Addr[len("127.0.0.1:"):]
	if got := infoField(t, p.rc, "server", "tcp_port"); got != port {
		t.Errorf("tcp_port = %s, want %s", got, port)
	}
	if got := infoField(t, p.rc, "server", "redis_version"); got == "" {
		t.Error("INFO server has no redis_version")
	}
}

// A signal with save points configured writes a snapshot on the way out,
// like Redis, and the next start loads it, expiry times included.
func TestSignalShutdownSavesSnapshot(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			dir := t.TempDir()
			p := startProc(t, dir, "--save", "3600 1")
			ctx := context.Background()
			for i := range 100 {
				if err := p.rc.Set(ctx, "k:"+strconv.Itoa(i), i, 0).Err(); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.rc.Set(ctx, "ttl", "v", time.Hour).Err(); err != nil {
				t.Fatal(err)
			}
			if err := p.rc.RPush(ctx, "list", "a", "b", "c").Err(); err != nil {
				t.Fatal(err)
			}
			stopWith(t, p, sig)
			if _, err := os.Stat(filepath.Join(dir, "dump.dcs")); err != nil {
				t.Fatalf("no snapshot after %v: %v; log:\n%s", sig, err, p.log)
			}

			q := startProc(t, dir, "--save", "3600 1")
			if n, err := q.rc.DBSize(ctx).Result(); err != nil || n != 102 {
				t.Fatalf("DBSIZE after restart = %d, %v; want 102", n, err)
			}
			if v, err := q.rc.Get(ctx, "k:42").Result(); err != nil || v != "42" {
				t.Errorf("GET k:42 = %q, %v", v, err)
			}
			if ttl, err := q.rc.TTL(ctx, "ttl").Result(); err != nil || ttl <= 59*time.Minute {
				t.Errorf("TTL ttl = %v, %v; want about an hour", ttl, err)
			}
			if l, err := q.rc.LRange(ctx, "list", 0, -1).Result(); err != nil || len(l) != 3 || l[2] != "c" {
				t.Errorf("LRANGE list = %v, %v", l, err)
			}
		})
	}
}

// With the append-only log on, a signal shutdown flushes it and the next
// start replays it.
func TestSignalShutdownKeepsAppendOnlyData(t *testing.T) {
	dir := t.TempDir()
	p := startProc(t, dir, "--appendonly", "yes", "--appendfsync", "everysec")
	ctx := context.Background()
	for range 500 {
		if err := p.rc.Incr(ctx, "counter").Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.rc.HSet(ctx, "h", "f", "v").Err(); err != nil {
		t.Fatal(err)
	}
	stopWith(t, p, syscall.SIGTERM)

	q := startProc(t, dir, "--appendonly", "yes")
	if v, err := q.rc.Get(ctx, "counter").Result(); err != nil || v != "500" {
		t.Fatalf("GET counter after restart = %q, %v; want 500", v, err)
	}
	if v, err := q.rc.HGet(ctx, "h", "f").Result(); err != nil || v != "v" {
		t.Errorf("HGET h f = %q, %v", v, err)
	}
}
