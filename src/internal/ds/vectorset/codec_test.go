// Tests of the encoded form: canonical round trips, hostile input, clone
// independence, digest, MemUsage, and the CloneModule benchmark.

package vectorset

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/rabbicse/distcache/src/internal/storage"
	"github.com/rabbicse/distcache/src/internal/storage/moduletest"
)

// shapes returns sets of several shapes for the encoding tests.
func shapes() map[string]*Set {
	r := rand.New(rand.NewPCG(10, 10))
	out := map[string]*Set{"empty": New(3, QuantQ8, DefaultM, 0)}
	one := New(5, QuantNone, 8, 9)
	one.Add("only", one.Project(randVec(r, 9)), DefaultBuildEF, nil)
	out["one-projected"] = one
	for _, q := range []Quant{QuantNone, QuantQ8, QuantBin} {
		s := New(70, q, 4, 0)
		fill(s, r, 200)
		for i := range 60 {
			s.Remove(fmt.Sprintf("e%d", i*3))
		}
		a := `{"k":"v"}`
		s.Add("e1", randVec(r, 70), 50, &a)
		s.SetAttr("e2", `{"n":2}`)
		out["churned-"+q.String()] = s
	}
	return out
}

func TestEncodingCanonical(t *testing.T) {
	for name, s := range shapes() {
		t.Run(name, func(t *testing.T) {
			moduletest.CheckEncoding(t, s)
			p, err := storage.EncodeModule(s)
			if err != nil {
				t.Fatal(err)
			}
			d, err := Decode(bytes.NewReader(p), int64(len(p)))
			if err != nil {
				t.Fatal(err)
			}
			checkInvariants(t, d)
			if d.Len() != s.Len() || d.Info().MaxNodeUID != s.Info().MaxNodeUID {
				t.Fatalf("decoded %+v from %+v", d.Info(), s.Info())
			}
			// The decoded set stays usable.
			r := rand.New(rand.NewPCG(11, 11))
			for i := range 30 {
				d.Add(fmt.Sprintf("new%d", i), randVec(r, d.Dim()), 100, nil)
			}
			checkInvariants(t, d)
		})
	}
}

func TestDecodeRejectsCorruptInput(t *testing.T) {
	s := shapes()["churned-int8"]
	p, _ := storage.EncodeModule(s)
	// Every truncation fails cleanly.
	for n := 0; n < len(p); n += 1 + n/50 {
		if _, err := Decode(bytes.NewReader(p[:n]), int64(n)); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("truncated to %d: %v", n, err)
		}
	}
	if _, err := Decode(bytes.NewReader(append(p, 0)), int64(len(p)+1)); err == nil {
		t.Fatal("trailing byte accepted")
	}
	// Random corruption never panics, and whatever decodes is valid.
	r := rand.New(rand.NewPCG(12, 12))
	accepted := 0
	for range 800 {
		q := bytes.Clone(p)
		for range 1 + r.IntN(3) {
			q[r.IntN(len(q))] ^= byte(1 << r.IntN(8))
		}
		d, err := Decode(bytes.NewReader(q), int64(len(q)))
		if err != nil {
			continue
		}
		accepted++
		checkInvariants(t, d)
		d.Search(randVec(r, d.Dim()), SearchOptions{Count: 5})
		for name := range d.names {
			d.Remove(name)
		}
		checkInvariants(t, d)
	}
	t.Logf("%d of 800 corrupted payloads decoded", accepted)
}

func TestDecodeHostileHeaders(t *testing.T) {
	le := binary.LittleEndian
	header := func(dim, count uint32, q byte, m uint32, entry, projIn uint32) []byte {
		b := []byte{encVersion}
		b = le.AppendUint32(b, dim)
		b = le.AppendUint32(b, count)
		b = append(b, q)
		b = le.AppendUint32(b, m)
		b = append(b, 0)
		b = le.AppendUint32(b, entry)
		b = le.AppendUint32(b, projIn)
		return le.AppendUint64(b, 0)
	}
	cases := map[string][]byte{
		"huge count":    header(65536, 1<<31, 0, 16, 0, 0),
		"zero dim":      header(0, 0, 0, 16, noEntry, 0),
		"big dim":       header(1<<20, 0, 0, 16, noEntry, 0),
		"bad quant":     header(4, 0, 9, 16, noEntry, 0),
		"small M":       header(4, 0, 0, 3, noEntry, 0),
		"proj below":    header(4, 0, 0, 16, noEntry, 3),
		"entry, empty":  header(4, 0, 0, 16, 0, 0),
		"version":       append([]byte{9}, header(4, 0, 0, 16, noEntry, 0)[1:]...),
		"one node link": append(header(1, 1, 1, 4, 0, 0), 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 8, 0, 0, 0, 8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0),
	}
	for name, p := range cases {
		if _, err := Decode(bytes.NewReader(p), int64(len(p))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := header(4, 0, 0, 16, noEntry, 0)
	if s, err := Decode(bytes.NewReader(ok), int64(len(ok))); err != nil || s.Len() != 0 {
		t.Fatalf("empty set: %v", err)
	}
}

func TestCloneIsIndependent(t *testing.T) {
	s := shapes()["churned-f32"]
	c := s.Clone()
	before, _ := storage.EncodeModule(c)
	r := rand.New(rand.NewPCG(13, 13))
	for i := range 100 {
		s.Add(fmt.Sprintf("x%d", i), randVec(r, s.Dim()), 100, nil)
		s.Remove(fmt.Sprintf("e%d", 3*i+1))
	}
	s.SetAttr("e2", "")
	after, _ := storage.EncodeModule(c)
	if !bytes.Equal(before, after) {
		t.Fatal("changing the original changed the clone")
	}
	checkInvariants(t, s)
	checkInvariants(t, c)
	// And the other way round.
	snap, _ := storage.EncodeModule(s)
	for i := range 50 {
		c.Add(fmt.Sprintf("y%d", i), randVec(r, c.Dim()), 100, nil)
	}
	if again, _ := storage.EncodeModule(s); !bytes.Equal(snap, again) {
		t.Fatal("changing the clone changed the original")
	}
	checkInvariants(t, c)
}

func TestDigestIgnoresGraph(t *testing.T) {
	r := rand.New(rand.NewPCG(14, 14))
	a, b := New(6, QuantQ8, DefaultM, 0), New(6, QuantQ8, DefaultM, 0)
	vecs := make([][]float32, 100)
	for i := range vecs {
		vecs[i] = randVec(r, 6)
	}
	attr := `{"x":1}`
	for i, v := range vecs {
		a.Add(fmt.Sprint(i), v, 100, &attr)
	}
	for i := len(vecs) - 1; i >= 0; i-- {
		b.Add(fmt.Sprint(i), vecs[i], 100, &attr)
	}
	var da, db bytes.Buffer
	if err := a.WriteDigest(&da); err != nil {
		t.Fatal(err)
	}
	if err := b.WriteDigest(&db); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(da.Bytes(), db.Bytes()) {
		t.Fatal("same content built in another order digests differently")
	}
	b.SetAttr("5", `{"x":2}`)
	db.Reset()
	if err := b.WriteDigest(&db); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(da.Bytes(), db.Bytes()) {
		t.Fatal("digest ignores attributes")
	}
}

func TestMemUsageTracksSize(t *testing.T) {
	r := rand.New(rand.NewPCG(15, 15))
	s := New(64, QuantNone, DefaultM, 0)
	empty := s.MemUsage()
	fill(s, r, 300)
	full := s.MemUsage()
	if full-empty < 300*64*4 {
		t.Fatalf("MemUsage grew only %d for 300 vectors of 256 bytes", full-empty)
	}
	for i := range 300 {
		s.Remove(fmt.Sprintf("e%d", i))
	}
	if s.MemUsage() >= full {
		t.Fatalf("MemUsage did not shrink after removing everything: %d", s.MemUsage())
	}
}

// BenchmarkCloneModule clones a set of 50,000 128-dimensional Q8 vectors,
// what a BGSAVE copy-on-write or COPY of a large key costs.
func BenchmarkCloneModule(b *testing.B) {
	r := rand.New(rand.NewPCG(16, 16))
	s := New(128, QuantQ8, DefaultM, 0)
	for i := range 50000 {
		s.Add(fmt.Sprintf("element:%d", i), randVec(r, 128), 50, nil)
	}
	b.ReportMetric(float64(s.MemUsage()), "mem-bytes")
	b.ResetTimer()
	for b.Loop() {
		_ = s.CloneModule()
	}
}

// BenchmarkSearch measures VSIM on the same kind of set.
func BenchmarkSearch(b *testing.B) {
	r := rand.New(rand.NewPCG(17, 17))
	s := New(128, QuantQ8, DefaultM, 0)
	for i := range 10000 {
		s.Add(fmt.Sprintf("element:%d", i), randVec(r, 128), 100, nil)
	}
	q := randVec(r, 128)
	b.ResetTimer()
	for b.Loop() {
		s.Search(q, SearchOptions{Count: 10})
	}
}
