// Key to hash slot mapping, as in the Redis Cluster specification.

package cluster

// NumSlots is the number of hash slots the keyspace is divided into.
const NumSlots = 16384

// crcTable is the lookup table of CRC16-XMODEM (polynomial 0x1021, initial
// value 0, no reflection).
var crcTable = func() (t [256]uint16) {
	for i := range t {
		crc := uint16(i) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
		t[i] = crc
	}
	return t
}()

// Slot returns the hash slot of key. If the key contains a "{" followed
// later by a "}" with at least one byte between them, only the bytes between
// the first "{" and the next "}" are hashed (the hash tag). It does not
// allocate.
func Slot(key string) uint16 { return slotOf(key) }

// SlotBytes is Slot for a key held as a byte slice. It does not allocate and
// does not retain key.
func SlotBytes(key []byte) uint16 { return slotOf(key) }

// slotOf implements Slot and SlotBytes.
func slotOf[K string | []byte](key K) uint16 {
	start, end := 0, len(key)
	for i := 0; i < len(key); i++ {
		if key[i] != '{' {
			continue
		}
		for j := i + 1; j < len(key); j++ {
			if key[j] == '}' {
				if j > i+1 {
					start, end = i+1, j
				}
				break
			}
		}
		break // only the first "{" counts
	}
	var crc uint16
	for i := start; i < end; i++ {
		crc = crc<<8 ^ crcTable[byte(crc>>8)^key[i]]
	}
	return crc & (NumSlots - 1)
}
