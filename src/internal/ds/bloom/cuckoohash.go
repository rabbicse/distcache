// The hash the cuckoo filter shares with the Bloom filter: RedisBloom uses
// the same vendored MurmurHash64A for both.

package bloom

// CuckooHash is RedisBloom's CUCKOO_GEN_HASH: MurmurHash64A of item with
// seed 0.
func CuckooHash(item []byte) uint64 { return murmurHash64A(item, 0) }
