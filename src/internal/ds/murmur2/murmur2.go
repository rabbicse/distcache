// Package murmur2 is Austin Appleby's 32-bit MurmurHash2, the hash
// RedisBloom places items with in Count-min sketches and Top-K. DistCache
// uses the same one so a sketch answers as RedisBloom's does.
package murmur2

import "encoding/binary"

// Sum32 hashes p with seed. Four-byte blocks are read little-endian, which is
// what the C code reads on the machines Redis runs on.
func Sum32(p []byte, seed uint32) uint32 {
	const m = 0x5bd1e995
	const r = 24
	h := seed ^ uint32(len(p))
	for len(p) >= 4 {
		k := binary.LittleEndian.Uint32(p)
		k *= m
		k ^= k >> r
		k *= m
		h *= m
		h ^= k
		p = p[4:]
	}
	switch len(p) {
	case 3:
		h ^= uint32(p[2]) << 16
		fallthrough
	case 2:
		h ^= uint32(p[1]) << 8
		fallthrough
	case 1:
		h ^= uint32(p[0])
		h *= m
	}
	h ^= h >> 13
	h *= m
	h ^= h >> 15
	return h
}
