// The garbage collector settings gc-heap-floor and gc-memory-limit: each is
// "auto" (the default), a memory size, or 0/off.

package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/rabbicse/distcache/src/internal/gcfloor"
)

// GCHeapFloorString returns gc-heap-floor as CONFIG GET shows it: "auto" or
// a byte count.
func (c *Config) GCHeapFloorString() string {
	return gcHeapFloorString(c.GCHeapFloor.Load())
}

// GCMemoryLimitString returns gc-memory-limit as CONFIG GET and INFO show
// it: "auto" or a byte count (0 for off).
func (c *Config) GCMemoryLimitString() string {
	return gcHeapFloorString(c.GCMemoryLimit.Load())
}

// gcHeapFloorString formats a stored gc-heap-floor or gc-memory-limit value.
func gcHeapFloorString(v int64) string {
	if v == gcfloor.Auto {
		return "auto"
	}
	return strconv.FormatInt(v, 10)
}

// registerGCHeapFloor registers gc-heap-floor, which CONFIG SET changes at
// run time; the watcher picks it up after the next collection.
func (c *Config) registerGCHeapFloor() {
	c.autoMemParam("gc-heap-floor", &c.GCHeapFloor, 0, nil)
}

// registerGCMemoryLimit registers gc-memory-limit. A size below
// gcfloor.MinMemoryLimit is refused, in CONFIG SET and at startup alike.
// CONFIG SET applies it at once through gcfloor.Reapply, which does nothing
// before the server's watcher runs (while the configuration loads, or in
// tests).
func (c *Config) registerGCMemoryLimit() {
	c.autoMemParam("gc-memory-limit", &c.GCMemoryLimit, gcfloor.MinMemoryLimit, gcfloor.Reapply)
}

// autoMemParam registers a mutable parameter stored in a that takes "auto"
// (stored as gcfloor.Auto), "off" (stored as 0) or a memory value, which
// must be 0 or at least least bytes. A non-nil changed runs after every
// accepted value.
func (c *Config) autoMemParam(name string, a *atomic.Int64, least int64, changed func()) {
	c.add(name, true, func(*Config) string { return gcHeapFloorString(a.Load()) },
		func(_ *Config, v string) error {
			var n int64
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "auto":
				n = gcfloor.Auto
			case "off":
				n = 0
			default:
				m, err := ParseMemory(v)
				if err != nil {
					return errors.New("argument must be auto, off or a memory value")
				}
				if m != 0 && m < least {
					return fmt.Errorf("argument must be auto, off, 0 or a memory value of at least %dmb", least>>20)
				}
				n = m
			}
			a.Store(n)
			if changed != nil {
				changed()
			}
			return nil
		})
}
