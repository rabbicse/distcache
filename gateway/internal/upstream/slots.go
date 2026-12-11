// Redis Cluster hash slots: CRC16 (XMODEM) of the key, or of its hash tag,
// modulo 16384.

package upstream

// SlotCount is the number of hash slots in a cluster.
const SlotCount = 16384

// crcTable is the CRC16-CCITT (XMODEM, polynomial 0x1021) table.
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

// crc16 returns the CRC16 Redis Cluster uses.
func crc16(b []byte) uint16 {
	var crc uint16
	for _, c := range b {
		crc = crc<<8 ^ crcTable[byte(crc>>8)^c]
	}
	return crc
}

// Slot returns key's hash slot. When the key has a non-empty hash tag (the
// text between the first '{' and the next '}'), only the tag is hashed.
func Slot(key []byte) int {
	for i, c := range key {
		if c != '{' {
			continue
		}
		for j := i + 1; j < len(key); j++ {
			if key[j] == '}' {
				if j > i+1 {
					key = key[i+1 : j]
				}
				return int(crc16(key)) & (SlotCount - 1)
			}
		}
		break
	}
	return int(crc16(key)) & (SlotCount - 1)
}
