// The gc-heap-floor setting: "auto" (the default), a memory size, or 0/off.

package config

import (
	"errors"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/gcfloor"
)

// GCHeapFloorString returns gc-heap-floor as CONFIG GET shows it: "auto" or
// a byte count.
func (c *Config) GCHeapFloorString() string {
	return gcHeapFloorString(c.GCHeapFloor.Load())
}

// gcHeapFloorString formats a stored gc-heap-floor value.
func gcHeapFloorString(v int64) string {
	if v == gcfloor.Auto {
		return "auto"
	}
	return strconv.FormatInt(v, 10)
}

// registerGCHeapFloor registers gc-heap-floor, which CONFIG SET changes at
// run time. It takes "auto", "off" (stored as 0) or a memory value.
func (c *Config) registerGCHeapFloor() {
	c.add("gc-heap-floor", true, func(c *Config) string { return c.GCHeapFloorString() },
		func(c *Config, v string) error {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "auto":
				c.GCHeapFloor.Store(gcfloor.Auto)
				return nil
			case "off":
				c.GCHeapFloor.Store(0)
				return nil
			}
			n, err := ParseMemory(v)
			if err != nil {
				return errors.New("argument must be auto, off or a memory value")
			}
			c.GCHeapFloor.Store(n)
			return nil
		})
}
