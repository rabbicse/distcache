package moduletest

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// tag is the last module tag, which no real type uses.
const tag = 0x3E

// setValue is a module value holding a set of integers. Its encoding writes
// the members in Go map order when unordered is true, the bug CheckEncoding
// exists to catch.
type setValue struct {
	m         map[uint64]struct{}
	unordered bool
}

var setType = &storage.ModuleType{Tag: tag, Name: "moduletest-set", Decode: decodeSet}

func init() { storage.RegisterModuleType(setType) }

func (s *setValue) ModuleType() *storage.ModuleType { return setType }
func (s *setValue) MemUsage() int64                 { return int64(16 * len(s.m)) }
func (s *setValue) EncodedSize() int64              { return 1 + 8 + 8*int64(len(s.m)) }

func (s *setValue) CloneModule() storage.ModuleValue {
	c := &setValue{m: make(map[uint64]struct{}, len(s.m)), unordered: s.unordered}
	for k := range s.m {
		c.m[k] = struct{}{}
	}
	return c
}

func (s *setValue) WriteEncoded(w io.Writer) error {
	keys := make([]uint64, 0, len(s.m))
	for k := range s.m {
		keys = append(keys, k) // Go randomises this order between calls
	}
	if !s.unordered {
		sortUint64(keys) // the canonical form sorts first
	}
	b := binary.LittleEndian.AppendUint64([]byte{1}, uint64(len(keys)))
	for _, k := range keys {
		b = binary.LittleEndian.AppendUint64(b, k)
	}
	_, err := w.Write(b)
	return err
}

func sortUint64(a []uint64) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j-1] > a[j]; j-- {
			a[j-1], a[j] = a[j], a[j-1]
		}
	}
}

func decodeSet(r io.Reader, n int64) (storage.ModuleValue, error) {
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return nil, err
	}
	if len(p) < 9 || p[0] != 1 || binary.LittleEndian.Uint64(p[1:]) != uint64(len(p)-9)/8 {
		return nil, errors.New("bad set")
	}
	s := &setValue{m: map[uint64]struct{}{}}
	for i := 9; i+8 <= len(p); i += 8 {
		s.m[binary.LittleEndian.Uint64(p[i:])] = struct{}{}
	}
	return s, nil
}

// recorder collects the errors CheckEncoding reports.
type recorder struct{ errs []string }

func (r *recorder) Helper() {}
func (r *recorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func newSet(n int, unordered bool) *setValue {
	s := &setValue{m: map[uint64]struct{}{}, unordered: unordered}
	for range n {
		s.m[rand.Uint64()] = struct{}{}
	}
	return s
}

// TestCheckEncodingAcceptsCanonicalEncoding checks a value that sorts its
// members passes at every size.
func TestCheckEncodingAcceptsCanonicalEncoding(t *testing.T) {
	for _, n := range []int{0, 1, 2, 50} {
		var r recorder
		CheckEncoding(&r, newSet(n, false))
		if len(r.errs) != 0 {
			t.Fatalf("%d members: %v", n, r.errs)
		}
	}
}

// TestCheckEncodingCatchesMapOrder checks a value that writes members in map
// order fails.
func TestCheckEncodingCatchesMapOrder(t *testing.T) {
	var r recorder
	CheckEncoding(&r, newSet(50, true))
	if len(r.errs) == 0 {
		t.Fatal("a non-deterministic encoding passed")
	}
}
