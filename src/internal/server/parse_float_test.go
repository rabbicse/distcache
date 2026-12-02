// Tests for parseFloat's integer fast path.
package server

import (
	"math"
	"strconv"
	"testing"
)

// TestParseDecimalFloat_MatchesSlowPath checks that every input the fast
// path accepts parses to the same float, sign included, as the general
// parser, and that it leaves everything else to that parser.
func TestParseDecimalFloat_MatchesSlowPath(t *testing.T) {
	inputs := []string{
		"0", "7", "-7", "42", "007", "-007", "123456789012345", "-123456789012345",
		"999999999999999", "1234567890123456", "-0", "+5", "", "-", "1.5", "1e3",
		" 1", "1 ", "inf", "-inf", "12a", "--1", "0x10", "1_0",
	}
	for _, in := range inputs {
		fast, ok := parseDecimalFloat([]byte(in))
		slowF, slowErr := strconv.ParseFloat(in, 64)
		if !ok {
			continue
		}
		if slowErr != nil {
			t.Errorf("%q: fast path accepted what ParseFloat rejects", in)
			continue
		}
		if fast != slowF || math.Signbit(fast) != math.Signbit(slowF) {
			t.Errorf("%q: fast %v, slow %v", in, fast, slowF)
		}
	}
	for _, in := range []string{"-0", "+5", "1234567890123456", "1.5", "1e3", " 1", "", "-"} {
		if _, ok := parseDecimalFloat([]byte(in)); ok {
			t.Errorf("%q: fast path should leave it to the slow path", in)
		}
	}
	if f, ok := parseFloat([]byte("-0")); !ok || !math.Signbit(f) {
		t.Errorf("parseFloat(-0) = %v,%v; want negative zero", f, ok)
	}
}
