// A fixed history and the exact bytes it encodes to.

package topk

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// TestEncodingGolden checks that a history with many collisions, expulsions
// and decays encodes to the same bytes as it always has: replicas and saved
// data depend on both the format and the decay's random sequence.
func TestEncodingGolden(t *testing.T) {
	s := mustNew(t, 12, 8, 3, 0.9)
	workload(s, 3000, 1)
	s.Add(nil, 50)
	workload(s, 500, 2)
	sum := sha256.Sum256(encoded(t, s))
	const want = "f1e8f4cede45bac1a8f1649d601c3c97f820a22cd65a1ed05cba6d255ee0b61e"
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("encoding changed: %s", got)
	}
}
