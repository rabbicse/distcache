// Value compression on the write path: which string writes are stored
// compressed, CLIENT COMPRESSION and OBJECT COMPRESSION.
//
// Four layers decide, the most specific winning:
//
//  1. the server default, value-compression (values of at least
//     value-compression-min-size bytes);
//  2. value-compression-keys: keys matching a pattern are compressed even
//     when value-compression is no (the minimum size still applies);
//  3. CLIENT COMPRESSION ON|OFF|DEFAULT on the connection: ON compresses its
//     eligible writes (at least the minimum size), OFF none, DEFAULT follows
//     layers 1 and 2;
//  4. SET ... COMPRESS | NOCOMPRESS on one write. COMPRESS ignores the
//     minimum size.
//
// Whatever decides, a compressed form is kept only when it saves at least an
// eighth of the value (storage.CompressString). Commands that modify a
// string in place (APPEND, SETRANGE, INCR..., SETBIT, BITFIELD) and BITOP
// and RESTORE use layers 1 and 2 only, so a replica or an AOF replay, which
// apply those commands as written, store the same form as the master did.
// Writes that carry layer 3 or 4 propagate as SET with an explicit COMPRESS
// or NOCOMPRESS for the same reason (SET, SETEX, PSETEX, GETSET); SETNX,
// MSET, MSETNX and MSETEX propagate as written, so a replica applies its
// own server and pattern settings to them.
//
// With compression off the whole cost on a write is one atomic load
// (config.ValueCompressionGate, or ValueCompressionStored for a
// modification); reads of uncompressed values cost nothing extra
// (storage.StringBytes).

package server

import (
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// compressionMode is a connection's CLIENT COMPRESSION setting.
type compressionMode uint8

const (
	compressionDefault compressionMode = iota // follow the server and key pattern settings
	compressionOn                             // compress eligible writes
	compressionOff                            // never compress
)

// compressChoice is the per-write SET option.
type compressChoice uint8

const (
	choiceNone       compressChoice = iota // no COMPRESS or NOCOMPRESS
	choiceCompress                         // COMPRESS
	choiceNoCompress                       // NOCOMPRESS
)

// Propagated forms of a compression decision.
var (
	tokenCompress   = []byte("COMPRESS")
	tokenNoCompress = []byte("NOCOMPRESS")
)

// stringValue returns what a write of val to key without a COMPRESS or
// NOCOMPRESS option stores: val itself, or its compressed form when the
// layers ask for compression and it pays off. With compression off it is
// one atomic load, inlined into the caller.
func (c *Ctx) stringValue(key string, val []byte) any {
	if c.server.cfg.ValueCompressionGate.Load() {
		return c.compressValue(key, val, choiceNone)
	}
	return val
}

// compressValue is stringValue past the gate, and SET with COMPRESS or
// NOCOMPRESS: it applies the layers.
func (c *Ctx) compressValue(key string, val []byte, choice compressChoice) any {
	cfg := c.server.cfg
	minSize := cfg.ValueCompressionMinSize.Load()
	switch choice {
	case choiceNoCompress:
		return val
	case choiceCompress:
		minSize = 0
	default:
		if int64(len(val)) < minSize {
			return val
		}
		switch c.compressionMode() {
		case compressionOff:
			return val
		case compressionDefault:
			if !serverCompresses(cfg, key) {
				return val
			}
		}
	}
	if int64(len(val)) < minSize {
		return val
	}
	if z := storage.CompressString(cfg.ValueCompressionAlgorithm(), val); z != nil {
		return z
	}
	return val
}

// serverCompresses reports whether layers 1 and 2 compress a value of key
// that is large enough.
func serverCompresses(cfg *config.Config, key string) bool {
	return cfg.ValueCompression.Load() || cfg.ValueCompressionKeyMatches(key)
}

// compressionMode returns the CLIENT COMPRESSION mode the command runs with.
func (c *Ctx) compressionMode() compressionMode {
	if c.client == nil {
		return compressionDefault
	}
	return c.client.compression
}

// modifiedString returns what a command that rewrites a string (APPEND,
// SETRANGE, INCR...) stores for its result val: the server and key pattern
// layers decide, never the connection or a write option.
func (c *Ctx) modifiedString(key string, val []byte) any {
	if c.server.cfg.ValueCompressionStored.Load() {
		return c.recompress(key, val)
	}
	return val
}

// recompress is modifiedString past its flag check.
func (c *Ctx) recompress(key string, val []byte) any {
	cfg := c.server.cfg
	if int64(len(val)) < cfg.ValueCompressionMinSize.Load() || !serverCompresses(cfg, key) {
		return val
	}
	if z := storage.CompressString(cfg.ValueCompressionAlgorithm(), val); z != nil {
		return z
	}
	return val
}

// storeModified stores val, the new content of the string at key, as
// modifiedString decides. e is the key's live entry, nil when the command
// creates the key; an existing entry keeps its TTL.
func (c *Ctx) storeModified(key string, e *storage.Entry, val []byte) {
	v := c.modifiedString(key, val)
	if e == nil {
		c.DB.Add(key, v)
	} else {
		c.DB.ReplaceValue(key, e, v)
	}
}

// compressionToken returns the token a SET-shaped write propagates with, so
// replicas and the AOF store the value as this server did, or nil when the
// write follows the server and key pattern settings (which the replica
// applies itself). stored is what the write stored.
func (c *Ctx) compressionToken(choice compressChoice, stored any) []byte {
	switch choice {
	case choiceCompress:
		return tokenCompress
	case choiceNoCompress:
		return tokenNoCompress
	}
	if c.compressionMode() == compressionDefault {
		return nil
	}
	if _, ok := stored.(*storage.Compressed); ok {
		return tokenCompress
	}
	return tokenNoCompress
}

// setCompressionMode changes a connection's CLIENT COMPRESSION mode, keeping
// the count of connections in ON mode that the write gate depends on.
func (s *Server) setCompressionMode(cl *Client, mode compressionMode) {
	if cl.compression == mode {
		return
	}
	if cl.compression == compressionOn {
		s.cfg.AddCompressionClient(-1)
	}
	if mode == compressionOn {
		s.cfg.AddCompressionClient(1)
	}
	cl.compression = mode
}

// cmdClientCompression is CLIENT COMPRESSION ON|OFF|DEFAULT.
func cmdClientCompression(c *Ctx) {
	if len(c.Args) != 3 {
		c.WrongSubArgs()
		return
	}
	var mode compressionMode
	switch {
	case c.Is(2, "on"):
		mode = compressionOn
	case c.Is(2, "off"):
		mode = compressionOff
	case c.Is(2, "default"):
		mode = compressionDefault
	default:
		c.SyntaxErr()
		return
	}
	if c.client != nil {
		c.server.setCompressionMode(c.client, mode)
	}
	c.W.WriteOK()
}

// objectCompression is the OBJECT COMPRESSION reply for a value: the
// algorithm of a compressed string, else "none".
func objectCompression(v any) string { return storage.CompressionOf(v).String() }
