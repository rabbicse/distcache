package store

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/gpu/internal/backend"
	"github.com/rabbicse/distcache/src/gpuproto"
)

// TestStoreBudget checks a mirror over the limit is refused with a reason and
// that DropAll returns the used bytes to zero.
func TestStoreBudget(t *testing.T) {
	b := backend.NewCPU(1)
	one := backend.BytesFor(gpuproto.QuantQ8, 16, 1000)
	s := New(b, one*2+one/2)
	if err := s.Create(1, gpuproto.QuantQ8, 16, 1000); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(2, gpuproto.QuantQ8, 16, 1000); err != nil {
		t.Fatal(err)
	}
	err := s.Create(3, gpuproto.QuantQ8, 16, 1000)
	if err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("want budget refusal, got %v", err)
	}
	if s.Used() != 2*one {
		t.Fatalf("used %d want %d", s.Used(), 2*one)
	}
	if _, ok := s.Get(1); !ok {
		t.Fatal("mirror 1 missing")
	}
	s.Drop(1)
	if _, ok := s.Get(1); ok || s.Used() != one {
		t.Fatalf("after drop used %d", s.Used())
	}
	s.DropAll()
	if s.Used() != 0 {
		t.Fatalf("used %d after DropAll", s.Used())
	}
}

// TestStoreGrowth checks a put past the capacity grows within the budget and
// is refused when the grown mirror would not fit.
func TestStoreGrowth(t *testing.T) {
	b := backend.NewCPU(1)
	s := New(b, backend.BytesFor(gpuproto.QuantQ8, 4, 8))
	if err := s.Create(1, gpuproto.QuantQ8, 4, 2); err != nil {
		t.Fatal(err)
	}
	m, _ := s.Get(1)
	put := func(slot uint32) error {
		return m.Put(&gpuproto.MirrorPut{Slots: []uint32{slot}, Live: []bool{true}, Vecs: []byte{1, 2, 3, 4}, Ranges: []float32{1}})
	}
	if err := put(5); err != nil {
		t.Fatal(err)
	}
	if want := backend.BytesFor(gpuproto.QuantQ8, 4, 8); s.Used() != want {
		t.Fatalf("used %d want %d", s.Used(), want)
	}
	if err := put(8); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("want budget refusal, got %v", err)
	}
	if want := backend.BytesFor(gpuproto.QuantQ8, 4, 8); s.Used() != want {
		t.Fatalf("used %d after refusal", s.Used())
	}
}
