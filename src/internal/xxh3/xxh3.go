// Package xxh3 implements the XXH3 64-bit hash with seed 0 and the default
// secret, bit for bit compatible with the reference xxHash 0.8 library. Redis
// 8.4 uses it for DIGEST and the IFDEQ/IFDNE conditions.
package xxh3

import (
	"encoding/binary"
	"math/bits"
)

const (
	prime32_1 = 0x9E3779B1
	prime32_2 = 0x85EBCA77
	prime32_3 = 0xC2B2AE3D

	prime64_1 = 0x9E3779B185EBCA87
	prime64_2 = 0xC2B2AE3D27D4EB4F
	prime64_3 = 0x165667B19E3779F9
	prime64_4 = 0x85EBCA77C2B2AE63
	prime64_5 = 0x27D4EB2F165667C5

	primeMX1 = 0x165667919E3779F9
	primeMX2 = 0x9FB21C651E98DF25

	stripeLen            = 64
	secretConsumeRate    = 8
	secretSize           = 192
	stripesPerBlock      = (secretSize - stripeLen) / secretConsumeRate
	blockLen             = stripeLen * stripesPerBlock
	midSizeMax           = 240
	midSizeStartOffset   = 3
	midSizeLastOffset    = 17
	secretLastAccOffset  = 7
	secretMergeAccOffset = 11
)

// kSecret is the default XXH3 secret.
var kSecret = [secretSize]byte{
	0xb8, 0xfe, 0x6c, 0x39, 0x23, 0xa4, 0x4b, 0xbe, 0x7c, 0x01, 0x81, 0x2c, 0xf7, 0x21, 0xad, 0x1c,
	0xde, 0xd4, 0x6d, 0xe9, 0x83, 0x90, 0x97, 0xdb, 0x72, 0x40, 0xa4, 0xa4, 0xb7, 0xb3, 0x67, 0x1f,
	0xcb, 0x79, 0xe6, 0x4e, 0xcc, 0xc0, 0xe5, 0x78, 0x82, 0x5a, 0xd0, 0x7d, 0xcc, 0xff, 0x72, 0x21,
	0xb8, 0x08, 0x46, 0x74, 0xf7, 0x43, 0x24, 0x8e, 0xe0, 0x35, 0x90, 0xe6, 0x81, 0x3a, 0x26, 0x4c,
	0x3c, 0x28, 0x52, 0xbb, 0x91, 0xc3, 0x00, 0xcb, 0x88, 0xd0, 0x65, 0x8b, 0x1b, 0x53, 0x2e, 0xa3,
	0x71, 0x64, 0x48, 0x97, 0xa2, 0x0d, 0xf9, 0x4e, 0x38, 0x19, 0xef, 0x46, 0xa9, 0xde, 0xac, 0xd8,
	0xa8, 0xfa, 0x76, 0x3f, 0xe3, 0x9c, 0x34, 0x3f, 0xf9, 0xdc, 0xbb, 0xc7, 0xc7, 0x0b, 0x4f, 0x1d,
	0x8a, 0x51, 0xe0, 0x4b, 0xcd, 0xb4, 0x59, 0x31, 0xc8, 0x9f, 0x7e, 0xc9, 0xd9, 0x78, 0x73, 0x64,
	0xea, 0xc5, 0xac, 0x83, 0x34, 0xd3, 0xeb, 0xc3, 0xc5, 0x81, 0xa0, 0xff, 0xfa, 0x13, 0x63, 0xeb,
	0x17, 0x0d, 0xdd, 0x51, 0xb7, 0xf0, 0xda, 0x49, 0xd3, 0x16, 0x55, 0x26, 0x29, 0xd4, 0x68, 0x9e,
	0x2b, 0x16, 0xbe, 0x58, 0x7d, 0x47, 0xa1, 0xfc, 0x8f, 0xf8, 0xb8, 0xd1, 0x7a, 0xd0, 0x31, 0xce,
	0x45, 0xcb, 0x3a, 0x8f, 0x95, 0x16, 0x04, 0x28, 0xaf, 0xd7, 0xfb, 0xca, 0xbb, 0x4b, 0x40, 0x7e,
}

func r32(b []byte) uint64 { return uint64(binary.LittleEndian.Uint32(b)) }
func r64(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

// mulFold multiplies a and b to 128 bits and xors the two halves.
func mulFold(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return hi ^ lo
}

// avalanche64 is the XXH64 finalizer.
func avalanche64(h uint64) uint64 {
	h ^= h >> 33
	h *= prime64_2
	h ^= h >> 29
	h *= prime64_3
	h ^= h >> 32
	return h
}

// avalanche3 is the XXH3 finalizer.
func avalanche3(h uint64) uint64 {
	h ^= h >> 37
	h *= primeMX1
	h ^= h >> 32
	return h
}

// rrmxmx is the finalizer for 4 to 8 byte inputs.
func rrmxmx(h uint64, n uint64) uint64 {
	h ^= bits.RotateLeft64(h, 49) ^ bits.RotateLeft64(h, 24)
	h *= primeMX2
	h ^= (h >> 35) + n
	h *= primeMX2
	return h ^ (h >> 28)
}

// mix16 mixes 16 input bytes with 16 secret bytes.
func mix16(in []byte, sec []byte) uint64 {
	return mulFold(r64(in)^r64(sec), r64(in[8:])^r64(sec[8:]))
}

// Sum64 returns the XXH3 64-bit hash of b (seed 0, default secret).
func Sum64(b []byte) uint64 {
	n := len(b)
	switch {
	case n <= 16:
		return hashLen0to16(b)
	case n <= 128:
		return hashLen17to128(b)
	case n <= midSizeMax:
		return hashLen129to240(b)
	}
	return hashLong(b)
}

// hashLen0to16 handles the 0, 1-3, 4-8 and 9-16 byte branches.
func hashLen0to16(b []byte) uint64 {
	n := len(b)
	s := kSecret[:]
	switch {
	case n > 8:
		bf1 := r64(s[24:]) ^ r64(s[32:])
		bf2 := r64(s[40:]) ^ r64(s[48:])
		lo := r64(b) ^ bf1
		hi := r64(b[n-8:]) ^ bf2
		acc := uint64(n) + bits.ReverseBytes64(lo) + hi + mulFold(lo, hi)
		return avalanche3(acc)
	case n >= 4:
		in1 := r32(b)
		in2 := r32(b[n-4:])
		bf := r64(s[8:]) ^ r64(s[16:])
		return rrmxmx((in2+in1<<32)^bf, uint64(n))
	case n > 0:
		c := uint32(b[0])<<16 | uint32(b[n>>1])<<24 | uint32(b[n-1]) | uint32(n)<<8
		bf := uint64(binary.LittleEndian.Uint32(s) ^ binary.LittleEndian.Uint32(s[4:]))
		return avalanche64(uint64(c) ^ bf)
	}
	return avalanche64(r64(s[56:]) ^ r64(s[64:]))
}

// hashLen17to128 handles inputs of 17 to 128 bytes.
func hashLen17to128(b []byte) uint64 {
	n := len(b)
	s := kSecret[:]
	acc := uint64(n) * prime64_1
	if n > 32 {
		if n > 64 {
			if n > 96 {
				acc += mix16(b[48:], s[96:])
				acc += mix16(b[n-64:], s[112:])
			}
			acc += mix16(b[32:], s[64:])
			acc += mix16(b[n-48:], s[80:])
		}
		acc += mix16(b[16:], s[32:])
		acc += mix16(b[n-32:], s[48:])
	}
	acc += mix16(b, s)
	acc += mix16(b[n-16:], s[16:])
	return avalanche3(acc)
}

// hashLen129to240 handles inputs of 129 to 240 bytes.
func hashLen129to240(b []byte) uint64 {
	n := len(b)
	s := kSecret[:]
	acc := uint64(n) * prime64_1
	rounds := n / 16
	for i := 0; i < 8; i++ {
		acc += mix16(b[16*i:], s[16*i:])
	}
	acc = avalanche3(acc)
	for i := 8; i < rounds; i++ {
		acc += mix16(b[16*i:], s[16*(i-8)+midSizeStartOffset:])
	}
	acc += mix16(b[n-16:], s[136-midSizeLastOffset:])
	return avalanche3(acc)
}

// accumulate folds one 64-byte stripe into acc.
func accumulate(acc *[8]uint64, in, sec []byte) {
	_ = in[63]
	_ = sec[63]
	for i := 0; i < 8; i++ {
		v := r64(in[8*i:])
		k := v ^ r64(sec[8*i:])
		acc[i^1] += v
		acc[i] += (k & 0xFFFFFFFF) * (k >> 32)
	}
}

// scramble mixes the accumulators at the end of each 1024-byte block.
func scramble(acc *[8]uint64, sec []byte) {
	_ = sec[63]
	for i := 0; i < 8; i++ {
		a := acc[i]
		a ^= a >> 47
		a ^= r64(sec[8*i:])
		a *= prime32_1
		acc[i] = a
	}
}

// hashLong handles inputs longer than 240 bytes.
func hashLong(b []byte) uint64 {
	n := len(b)
	s := kSecret[:]
	acc := [8]uint64{prime32_3, prime64_1, prime64_2, prime64_3, prime64_4, prime32_2, prime64_5, prime32_1}
	blocks := (n - 1) / blockLen
	for i := 0; i < blocks; i++ {
		blk := b[i*blockLen:]
		for j := 0; j < stripesPerBlock; j++ {
			accumulate(&acc, blk[j*stripeLen:], s[j*secretConsumeRate:])
		}
		scramble(&acc, s[secretSize-stripeLen:])
	}
	stripes := ((n - 1) - blockLen*blocks) / stripeLen
	last := b[blocks*blockLen:]
	for j := 0; j < stripes; j++ {
		accumulate(&acc, last[j*stripeLen:], s[j*secretConsumeRate:])
	}
	accumulate(&acc, b[n-stripeLen:], s[secretSize-stripeLen-secretLastAccOffset:])
	res := uint64(n) * prime64_1
	m := s[secretMergeAccOffset:]
	for i := 0; i < 4; i++ {
		res += mulFold(acc[2*i]^r64(m[16*i:]), acc[2*i+1]^r64(m[16*i+8:]))
	}
	return avalanche3(res)
}
