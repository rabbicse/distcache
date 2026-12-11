package cluster

import "testing"

func TestSlotKnownValues(t *testing.T) {
	tests := []struct {
		key  string
		want uint16
	}{
		{"foo", 12182},
		{"bar", 5061},
		{"hello", 866},
		{"somekey", 11058},
		{"123456789", 0x31C3 % NumSlots}, // the CRC16-XMODEM check value
		{"", 0},
	}
	for _, tc := range tests {
		if got := Slot(tc.key); got != tc.want {
			t.Errorf("Slot(%q) = %d, want %d", tc.key, got, tc.want)
		}
		if got := SlotBytes([]byte(tc.key)); got != tc.want {
			t.Errorf("SlotBytes(%q) = %d, want %d", tc.key, got, tc.want)
		}
	}
}

func TestSlotHashTags(t *testing.T) {
	same := []struct{ key, tag string }{
		{"{user1000}.following", "user1000"},
		{"{user1000}.followers", "user1000"},
		{"foo{bar}", "bar"},
		{"foo{bar}{zap}", "bar"},
		{"foo{{bar}}zap", "{bar"},
		{"{a}", "a"},
		{"x{y}z", "y"},
	}
	for _, tc := range same {
		if Slot(tc.key) != Slot(tc.tag) {
			t.Errorf("Slot(%q) = %d, want the slot of %q = %d", tc.key, Slot(tc.key), tc.tag, Slot(tc.tag))
		}
	}
	// An empty tag, an unclosed brace, or a closing brace first: the whole
	// key is hashed.
	whole := []string{"foo{}{bar}", "foo{}", "{}", "foo{bar", "foo}bar{", "}{", "{"}
	for _, key := range whole {
		// Compare with the hash of the same bytes computed without the tag rule.
		var crc uint16
		for i := 0; i < len(key); i++ {
			crc = crc<<8 ^ crcTable[byte(crc>>8)^key[i]]
		}
		if want := crc & (NumSlots - 1); Slot(key) != want {
			t.Errorf("Slot(%q) = %d, want whole-key hash %d", key, Slot(key), want)
		}
	}
}

func TestSlotAllocationFree(t *testing.T) {
	key := []byte("{user1000}.following")
	s := string(key)
	if n := testing.AllocsPerRun(100, func() { _ = Slot(s) }); n != 0 {
		t.Errorf("Slot allocates %v times", n)
	}
	if n := testing.AllocsPerRun(100, func() { _ = SlotBytes(key) }); n != 0 {
		t.Errorf("SlotBytes allocates %v times", n)
	}
}

func TestSlotRange(t *testing.T) {
	seen := map[uint16]bool{}
	for i := range 100000 {
		s := Slot(string(rune('a'+i%26)) + string(rune(i)))
		if s >= NumSlots {
			t.Fatalf("slot %d out of range", s)
		}
		seen[s] = true
	}
	if len(seen) < 10000 {
		t.Errorf("only %d distinct slots from 100000 keys", len(seen))
	}
}

func BenchmarkSlot(b *testing.B) {
	key := "user:1000:profile"
	b.ReportAllocs()
	for range b.N {
		_ = Slot(key)
	}
}

func TestParseSlot(t *testing.T) {
	for _, s := range []string{"-1", "16384", "x", "", "1.5"} {
		if _, err := ParseSlot(s); err != ErrInvalidSlot {
			t.Errorf("ParseSlot(%q) err = %v", s, err)
		}
	}
	if n, err := ParseSlot("16383"); err != nil || n != 16383 {
		t.Errorf("ParseSlot(16383) = %d, %v", n, err)
	}
}
