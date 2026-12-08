// PFDEBUG, PFSELFTEST and the cluster-only commands ASKING, RESTORE-ASKING
// and TRIMSLOTS, with the replies of a standalone (non-cluster) Redis 8.4.

package server

import (
	"fmt"

	"github.com/rabbicse/distcache/src/internal/ds"
)

// cmdPFDebug implements PFDEBUG subcommand key (hyperloglog.c's
// pfdebugCommand). GETREG and TODENSE convert a sparse HLL to dense in
// place and count as writes, so they propagate. Like Redis it is an admin
// command but is not gated by enable-debug-command. SIMD reports "disabled":
// this implementation has no SIMD paths. Redis replies twice to SIMD with a
// bad argument; this server sends only the error, to keep the stream sane.
func cmdPFDebug(c *Ctx) {
	sub := c.Arg(1)
	if c.Is(1, "simd") {
		switch {
		case c.Is(2, "on"), c.Is(2, "off"):
			c.W.WriteSimple("disabled")
		default:
			c.Err("ERR Argument must be ON or OFF")
		}
		return
	}
	key := c.Arg(2)
	v, ok := c.getHLLString(key)
	if !ok {
		return
	}
	if v == nil {
		c.Err("ERR The specified key does not exist")
		return
	}
	switch {
	case c.Is(1, "getreg"):
		d, valid := ds.HLLToDense(v)
		if !valid {
			c.Err(errInvalidHLL)
			return
		}
		if !ds.HLLIsDense(v) {
			c.DB.SetValue(key, d, true)
			c.Dirty(1)
		}
		h, _ := ds.DecodeHLL(d)
		c.W.WriteArrayLen(len(h.Reg))
		for _, r := range h.Reg {
			c.W.WriteInt(int64(r))
		}
	case c.Is(1, "decode"):
		s, sparse := ds.HLLSparseDecode(v)
		if !sparse {
			c.Err("ERR HLL encoding is not sparse")
			return
		}
		c.W.WriteBulkString(s)
	case c.Is(1, "encoding"):
		if ds.HLLIsDense(v) {
			c.W.WriteSimple("dense")
		} else {
			c.W.WriteSimple("sparse")
		}
	case c.Is(1, "todense"):
		if ds.HLLIsDense(v) {
			c.W.WriteInt(0)
			return
		}
		d, valid := ds.HLLToDense(v)
		if !valid {
			c.Err(errInvalidHLL)
			return
		}
		c.DB.SetValue(key, d, true)
		c.Dirty(1)
		c.W.WriteInt(1)
	default:
		c.Err(fmt.Sprintf("ERR Unknown PFDEBUG subcommand '%s'", sub))
	}
}

// cmdPFSelfTest implements PFSELFTEST: it runs the HyperLogLog self test and
// replies OK or a TESTFAILED error.
func cmdPFSelfTest(c *Ctx) {
	if msg := ds.HLLSelfTest(c.hllSparseMax()); msg != "" {
		c.Err(msg)
		return
	}
	c.W.WriteOK()
}

// cmdTrimSlots implements TRIMSLOTS, which on a server without cluster
// support fails with the same error as ASKING (arity -5 is checked first).
func cmdTrimSlots(c *Ctx) { c.Err("ERR This instance has cluster support disabled") }
