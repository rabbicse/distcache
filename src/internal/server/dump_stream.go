// DUMP and MIGRATE of large module values send the payload as it is encoded
// instead of building it first, so a big filter or document needs no second
// copy in memory. Every other value takes the ordinary buffered path.

package server

import (
	"io"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// streamDumpMin is the encoded size from which a module value is streamed.
const streamDumpMin = 1 << 20

// streamsDump reports whether v is a module value large enough to stream.
// Only a type that knows its size cheaply is considered.
func streamsDump(v any) bool {
	m, ok := v.(storage.SizedModuleValue)
	return ok && m.EncodedSize() >= streamDumpMin
}

// dumpStreamed replies with the DUMP payload of v, encoding it twice: once to
// learn the length the reply starts with, then into the reply.
func (c *Ctx) dumpStreamed(v any) {
	n, err := storage.DumpSize(v)
	if err == nil {
		err = c.W.WriteBulkFrom(n, func(w io.Writer) error { return storage.EncodeValueTo(w, v) })
	}
	// A writer that already failed has dropped the client.
	if err != nil && c.W.Err() == nil {
		c.Err("ERR DUMP failed: " + err.Error())
	}
}
