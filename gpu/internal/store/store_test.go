package store

import (
	"strings"
	"sync"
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

// TestStoreFailedPutAfterGrowth checks a rejected put leaves Used equal to the
// backend's real bytes, and that Drop after growth returns Used to zero.
func TestStoreFailedPutAfterGrowth(t *testing.T) {
	s := New(backend.NewCPU(1), 1<<20)
	if err := s.Create(1, gpuproto.QuantQ8, 4, 2); err != nil {
		t.Fatal(err)
	}
	m, _ := s.Get(1)
	good := &gpuproto.MirrorPut{Slots: []uint32{20}, Live: []bool{true}, Vecs: []byte{1, 2, 3, 4}, Ranges: []float32{1}}
	if err := m.Put(good); err != nil {
		t.Fatal(err)
	}
	bad := &gpuproto.MirrorPut{Slots: []uint32{500}, Live: []bool{true}, Vecs: []byte{1}, Ranges: []float32{1}}
	if err := m.Put(bad); err == nil {
		t.Fatal("want error")
	}
	if s.Used() != m.Bytes() {
		t.Fatalf("used %d, backend holds %d", s.Used(), m.Bytes())
	}
	s.Drop(1)
	if s.Used() != 0 {
		t.Fatalf("used %d after drop", s.Used())
	}
}

// TestStoreStaleRelease checks releasing a stale handle leaves a re-created
// mirror with the same id alone.
func TestStoreStaleRelease(t *testing.T) {
	s := New(backend.NewCPU(1), 1<<20)
	s.Create(1, gpuproto.QuantQ8, 4, 2)
	old, _ := s.Get(1)
	s.Drop(1)
	if err := s.Create(1, gpuproto.QuantQ8, 4, 2); err != nil {
		t.Fatal(err)
	}
	old.Release()
	if _, ok := s.Get(1); !ok || s.Used() == 0 {
		t.Fatal("stale release dropped the new mirror")
	}
}

// TestStoreConcurrent runs Search, Put and Free on one mirror at once (use
// -race) and checks the accounting matches the backend afterwards.
func TestStoreConcurrent(t *testing.T) {
	s := New(backend.NewCPU(2), 1<<20)
	if err := s.Create(1, gpuproto.QuantQ8, 4, 2); err != nil {
		t.Fatal(err)
	}
	m, _ := s.Get(1)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				slot := uint32(g*100 + i%50)
				p := &gpuproto.MirrorPut{Slots: []uint32{slot}, Live: []bool{true}, Vecs: []byte{1, 2, 3, 4}, Ranges: []float32{1}}
				if i%7 == 0 {
					p.Vecs = p.Vecs[:2] // rejected
				}
				_ = m.Put(p)
				_ = m.Free([]uint32{slot})
				if _, _, err := m.Search([][]byte{{1, 2, 3, 4}}, []float32{1}, 3); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if s.Used() != m.Bytes() {
		t.Fatalf("used %d, backend holds %d", s.Used(), m.Bytes())
	}
}
