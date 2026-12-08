package bloom

import "encoding/binary"

// murmurHash64A is Austin Appleby's MurmurHash64A as RedisBloom vendors it
// (MurmurHash64A_Bloom): 8-byte blocks read little-endian, which is what the
// C code reads on the little-endian machines Redis runs on.
func murmurHash64A(key []byte, seed uint64) uint64 {
	const m = 0xc6a4a7935bd1e995
	const r = 47
	h := seed ^ (uint64(len(key)) * m)
	n := len(key) &^ 7
	for i := 0; i < n; i += 8 {
		k := binary.LittleEndian.Uint64(key[i:])
		k *= m
		k ^= k >> r
		k *= m
		h ^= k
		h *= m
	}
	tail := key[n:]
	switch len(tail) {
	case 7:
		h ^= uint64(tail[6]) << 48
		fallthrough
	case 6:
		h ^= uint64(tail[5]) << 40
		fallthrough
	case 5:
		h ^= uint64(tail[4]) << 32
		fallthrough
	case 4:
		h ^= uint64(tail[3]) << 24
		fallthrough
	case 3:
		h ^= uint64(tail[2]) << 16
		fallthrough
	case 2:
		h ^= uint64(tail[1]) << 8
		fallthrough
	case 1:
		h ^= uint64(tail[0])
		h *= m
	}
	h ^= h >> r
	h *= m
	h ^= h >> r
	return h
}

// murmurHash2 is the 32-bit MurmurHash2, used by filters created without
// the 64-bit hashing option (only ones loaded from old RedisBloom dumps).
func murmurHash2(key []byte, seed uint32) uint32 {
	const m = 0x5bd1e995
	const r = 24
	h := seed ^ uint32(len(key))
	n := len(key) &^ 3
	for i := 0; i < n; i += 4 {
		k := binary.LittleEndian.Uint32(key[i:])
		k *= m
		k ^= k >> r
		k *= m
		h *= m
		h ^= k
	}
	tail := key[n:]
	switch len(tail) {
	case 3:
		h ^= uint32(tail[2]) << 16
		fallthrough
	case 2:
		h ^= uint32(tail[1]) << 8
		fallthrough
	case 1:
		h ^= uint32(tail[0])
		h *= m
	}
	h ^= h >> 13
	h *= m
	h ^= h >> 15
	return h
}

// hashPair is the two hashes double hashing derives every bit index from.
type hashPair struct{ a, b uint64 }

// hash64 is bloom_calc_hash64: two chained MurmurHash64A rounds.
func hash64(item []byte) hashPair {
	a := murmurHash64A(item, 0xc6a4a7935bd1e995)
	return hashPair{a, murmurHash64A(item, a)}
}

// hash32 is bloom_calc_hash: two chained 32-bit MurmurHash2 rounds.
func hash32(item []byte) hashPair {
	a := murmurHash2(item, 0x9747b28c)
	return hashPair{uint64(a), uint64(murmurHash2(item, a))}
}
