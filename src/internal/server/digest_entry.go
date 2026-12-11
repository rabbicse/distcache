// Per-key fingerprint of DEBUG DIGEST.

package server

import (
	"crypto/sha1"
	"strconv"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// entryDigest returns the SHA-1 of one key's db, name, canonical encoding and
// expiry. The encoding is streamed into the hash, so a large module value is
// never materialised just to be fingerprinted. A storage.DigestModuleValue
// contributes its WriteDigest form instead of its encoding.
func entryDigest(db int, key string, e *storage.Entry) ([20]byte, error) {
	h := sha1.New()
	h.Write([]byte(strconv.Itoa(db) + "\x00" + key + "\x00"))
	if d, ok := e.Value.(storage.DigestModuleValue); ok {
		h.Write([]byte{d.ModuleType().Tag})
		if err := d.WriteDigest(h); err != nil {
			return [20]byte{}, err
		}
	} else if err := storage.EncodeValueTo(h, canonicalValue(e.Value)); err != nil {
		return [20]byte{}, err
	}
	h.Write([]byte(strconv.FormatInt(e.ExpireAt, 10)))
	var out [20]byte
	h.Sum(out[:0])
	return out, nil
}
