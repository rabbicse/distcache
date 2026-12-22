// Performance settings: how many OS threads run Go code (threads, with
// Redis's io-threads as an alias), the write batching switches and the
// expected-keys sizing hint.

package config

import (
	"errors"
	"runtime"
	"strconv"
	"strings"
)

// net-mode values.
const (
	// NetModeGoroutine serves each connection on its own goroutine.
	NetModeGoroutine = "goroutine"
	// NetModeEpoll serves TCP connections from a few event loops (Linux).
	NetModeEpoll = "epoll"
)

// NetMode returns net-mode: NetModeGoroutine or NetModeEpoll. It is fixed
// at startup; on systems other than Linux epoll falls back to goroutine.
func (c *Config) NetMode() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.netMode
}

// MaxExpectedKeys is the largest accepted expected-keys value.
const MaxExpectedKeys = 1 << 32

// ExpectedKeys returns expected-keys: how many keys the keyspace is sized for
// at startup (storage.Keyspace.Presize), 0 for maps that start empty and
// grow. It is fixed at startup.
func (c *Config) ExpectedKeys() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.expectedKeys
}

// MaxThreads is the largest accepted threads value.
const MaxThreads = 1024

// Threads returns the threads setting: the GOMAXPROCS the server runs with,
// or 0 for automatic (Go's default: the CPUs in the process's affinity mask,
// capped by a cgroup CPU limit, and following that limit as it changes).
func (c *Config) Threads() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.threads
}

// EffectiveThreads returns the number of threads in use: threads when set,
// else the current GOMAXPROCS.
func (c *Config) EffectiveThreads() int {
	if n := c.Threads(); n > 0 {
		return n
	}
	return runtime.GOMAXPROCS(0)
}

// ApplyThreads sets GOMAXPROCS from threads. With threads 0 it changes
// nothing, so Go's automatic sizing (and an explicit GOMAXPROCS environment
// variable) stays in effect. Only the server binary calls it: in-process
// servers in tests leave the test process alone.
func (c *Config) ApplyThreads() {
	if n := c.Threads(); n > 0 {
		runtime.GOMAXPROCS(n)
	}
}

// registerPerfParams registers threads and its io-threads alias, both fixed
// at startup (CONFIG GET reads them, CONFIG SET refuses them), net-mode and
// expected-keys, also fixed at startup, and the batching switches and
// loop-slow-handoff-us, which CONFIG SET changes at run time.
//
// io-threads differs from Redis's: Redis keeps one thread executing commands
// and adds threads that only read and write sockets, while here every thread
// runs whole requests. "io-threads 1", Redis's default, means "no extra
// threads" there and so maps to automatic sizing here rather than to a
// single thread; any larger value sets threads. CONFIG GET io-threads
// answers the number of threads in use.
func (c *Config) registerPerfParams() {
	c.add("threads", false, func(c *Config) string { return strconv.Itoa(c.threads) },
		func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > MaxThreads {
				return errors.New("argument must be between 0 and 1024 inclusive")
			}
			c.threads = n
			return nil
		})
	c.add("io-threads", false, func(c *Config) string {
		if c.threads > 0 {
			return strconv.Itoa(c.threads)
		}
		return strconv.Itoa(runtime.GOMAXPROCS(0))
	},
		func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > MaxThreads {
				return errors.New("argument must be between 1 and 1024 inclusive")
			}
			if n == 1 {
				n = 0
			}
			c.threads = n
			return nil
		})
	c.netMode = NetModeGoroutine
	c.add("net-mode", false, func(c *Config) string { return c.netMode },
		func(c *Config, v string) error {
			switch m := strings.ToLower(v); m {
			case NetModeGoroutine, NetModeEpoll:
				c.netMode = m
				return nil
			}
			return errors.New("argument must be one of the following: goroutine, epoll")
		})
	c.boolParam("repl-write-coalesce", &c.ReplWriteCoalesce)
	c.boolParam("reply-coalesce", &c.ReplyCoalesce)
	c.intParam("loop-slow-handoff-us", &c.LoopSlowHandoffUs, 0, MaxLoopSlowHandoffUs)
	c.add("expected-keys", false, func(c *Config) string { return strconv.Itoa(c.expectedKeys) },
		func(c *Config, v string) error {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 || n > MaxExpectedKeys {
				return errors.New("argument must be between 0 and " + strconv.Itoa(MaxExpectedKeys) + " inclusive")
			}
			c.expectedKeys = int(n)
			return nil
		})
	p := c.params["expected-keys"]
	p.kind, p.min, p.max = KindInt, 0, MaxExpectedKeys
}

// loop-slow-handoff-us bounds.
const (
	// DefaultLoopSlowHandoffUs is 1 ms: 25-50 loopback round trips of the
	// other clients on the loop.
	DefaultLoopSlowHandoffUs = 1000
	// MaxLoopSlowHandoffUs is one hour.
	MaxLoopSlowHandoffUs = 3_600_000_000
)
