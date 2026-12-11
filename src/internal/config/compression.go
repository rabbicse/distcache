// Value compression settings: value-compression, value-compression-min-size,
// value-compression-keys and value-compression-algorithm.
//
// The write path must cost one flag check when compression is off, so the
// settings are summarised in two atomics: ValueCompressionStored (the server
// default or a key pattern can compress something) and ValueCompressionGate
// (that, or some connection has CLIENT COMPRESSION ON). Both are recomputed
// under compressionMu whenever an input changes, so concurrent updates never
// leave a stale summary behind.

package config

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/rabbicse/distcache/src/internal/compress"
	"github.com/rabbicse/distcache/src/internal/ds"
)

// DefaultValueCompressionMinSize is the default value-compression-min-size:
// smaller values are not compressed by the server default, key patterns or
// CLIENT COMPRESSION ON.
const DefaultValueCompressionMinSize = 4096

// DefaultValueCompressionAlgorithm is the default
// value-compression-algorithm.
const DefaultValueCompressionAlgorithm = compress.LZ4

// valueCompression holds the settings and their summaries. It is embedded in
// Config.
type valueCompression struct {
	// ValueCompression is value-compression: compress eligible string
	// values of every key.
	ValueCompression atomic.Bool
	// ValueCompressionMinSize is value-compression-min-size in bytes.
	ValueCompressionMinSize atomic.Int64
	// ValueCompressionStored is true when value-compression is yes or
	// value-compression-keys is not empty: a write without an explicit
	// choice may be compressed. Commands that modify a string check it.
	ValueCompressionStored atomic.Bool
	// ValueCompressionGate is true when anything at all can compress a
	// plain write: ValueCompressionStored, or a connection with CLIENT
	// COMPRESSION ON. When it is false a write stores its bytes as they
	// are after this one check.
	ValueCompressionGate atomic.Bool

	valueCompressionAlgo atomic.Uint32
	valueCompressionKeys atomic.Pointer[[]string]

	// compressionMu serialises updates of the summaries; compressionClients
	// counts connections with CLIENT COMPRESSION ON (guarded by it).
	compressionMu      sync.Mutex
	compressionClients int64
}

// ValueCompressionAlgorithm returns value-compression-algorithm.
func (c *Config) ValueCompressionAlgorithm() compress.Algorithm {
	return compress.Algorithm(c.valueCompressionAlgo.Load())
}

// ValueCompressionKeys returns the value-compression-keys patterns (nil
// when there are none). The slice must not be modified.
func (c *Config) ValueCompressionKeys() []string {
	if p := c.valueCompressionKeys.Load(); p != nil {
		return *p
	}
	return nil
}

// ValueCompressionKeyMatches reports whether key matches one of the
// value-compression-keys patterns.
func (c *Config) ValueCompressionKeyMatches(key string) bool {
	p := c.valueCompressionKeys.Load()
	if p == nil {
		return false
	}
	for _, pat := range *p {
		if ds.Match(pat, key, false) {
			return true
		}
	}
	return false
}

// AddCompressionClient records that a connection turned CLIENT COMPRESSION
// ON (delta 1) or left that mode (delta -1).
func (c *Config) AddCompressionClient(delta int64) {
	c.compressionMu.Lock()
	c.compressionClients += delta
	c.updateCompressionLocked()
	c.compressionMu.Unlock()
}

// updateCompression recomputes the summaries after a setting changed.
func (c *Config) updateCompression() {
	c.compressionMu.Lock()
	c.updateCompressionLocked()
	c.compressionMu.Unlock()
}

// updateCompressionLocked is updateCompression with compressionMu held.
func (c *Config) updateCompressionLocked() {
	stored := c.ValueCompression.Load() || c.valueCompressionKeys.Load() != nil
	c.ValueCompressionStored.Store(stored)
	c.ValueCompressionGate.Store(stored || c.compressionClients > 0)
}

// registerCompressionParams registers the value compression parameters and
// their defaults.
func (c *Config) registerCompressionParams() {
	c.ValueCompressionMinSize.Store(DefaultValueCompressionMinSize)
	c.valueCompressionAlgo.Store(uint32(DefaultValueCompressionAlgorithm))
	c.add("value-compression", true, func(c *Config) string { return yesno(c.ValueCompression.Load()) },
		func(c *Config, v string) error {
			b, err := parseYesNo(v)
			if err != nil {
				return err
			}
			c.ValueCompression.Store(b)
			c.updateCompression()
			return nil
		})
	c.memParam("value-compression-min-size", &c.ValueCompressionMinSize)
	c.add("value-compression-algorithm", true, func(c *Config) string { return c.ValueCompressionAlgorithm().String() },
		func(c *Config, v string) error {
			a, ok := compress.Parse(v)
			if !ok {
				return errors.New("argument(s) must be one of the following: lz4, deflate")
			}
			c.valueCompressionAlgo.Store(uint32(a))
			return nil
		})
	c.add("value-compression-keys", true, func(c *Config) string { return strings.Join(c.ValueCompressionKeys(), " ") },
		func(c *Config, v string) error {
			if f := strings.Fields(v); len(f) > 0 {
				c.valueCompressionKeys.Store(&f)
			} else {
				c.valueCompressionKeys.Store(nil)
			}
			c.updateCompression()
			return nil
		})
}
