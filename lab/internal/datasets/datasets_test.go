// Tests for the vecs files, the synthetic generator, the exact cosine truth
// and the truth command.

package datasets

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestVecs_RoundTrip(t *testing.T) {
	fv := [][]float32{{1, 2.5, -3}, {0, 0.25, 7}, {9, 8, 7}}
	var buf bytes.Buffer
	if err := WriteFvecs(&buf, fv); err != nil {
		t.Fatal(err)
	}
	all, err := ReadFvecs(bytes.NewReader(buf.Bytes()), 0)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(all, fv) {
		t.Fatalf("fvecs: got %v, want %v", all, fv)
	}
	two, err := ReadFvecs(bytes.NewReader(buf.Bytes()), 2)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(two, fv[:2]) {
		t.Fatalf("fvecs limit 2: got %v, want %v", two, fv[:2])
	}

	iv := [][]int32{{1, -2}, {3, 4}, {1 << 30, 0}}
	buf.Reset()
	if err := WriteIvecs(&buf, iv); err != nil {
		t.Fatal(err)
	}
	alli, err := ReadIvecs(bytes.NewReader(buf.Bytes()), 0)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(alli, iv) {
		t.Fatalf("ivecs: got %v, want %v", alli, iv)
	}
	twoi, err := ReadIvecs(bytes.NewReader(buf.Bytes()), 2)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(twoi, iv[:2]) {
		t.Fatalf("ivecs limit 2: got %v, want %v", twoi, iv[:2])
	}
}

func TestVecs_MixedDims(t *testing.T) {
	var buf bytes.Buffer
	for _, rec := range [][]int32{{1, 2}, {1, 2, 3}} {
		binary.Write(&buf, binary.LittleEndian, int32(len(rec)))
		binary.Write(&buf, binary.LittleEndian, rec)
	}
	_, err := ReadIvecs(bytes.NewReader(buf.Bytes()), 0)
	if err == nil || !strings.Contains(err.Error(), "record 1") {
		t.Fatalf("got %v, want an error naming record 1", err)
	}
	if err := WriteFvecs(&bytes.Buffer{}, [][]float32{{1}, {1, 2}}); err == nil || !strings.Contains(err.Error(), "record 1") {
		t.Fatalf("write: got %v, want an error naming record 1", err)
	}
}

func TestVecs_Truncated(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFvecs(&buf, [][]float32{{1, 2, 3}, {4, 5, 6}}); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	for _, cut := range []int{len(b) - 1, len(b) - 12, 16 + 2} {
		if _, err := ReadFvecs(bytes.NewReader(b[:cut]), 0); err == nil {
			t.Errorf("cut at %d: no error", cut)
		}
	}
}

func TestSynthetic_Deterministic(t *testing.T) {
	b1, q1 := Synthetic(7, 50, 8, 20)
	b2, q2 := Synthetic(7, 50, 8, 20)
	if !reflect.DeepEqual(b1, b2) || !reflect.DeepEqual(q1, q2) {
		t.Fatal("same seed gave different data")
	}
	b3, _ := Synthetic(8, 50, 8, 20)
	if reflect.DeepEqual(b1, b3) {
		t.Fatal("different seeds gave the same data")
	}
	if len(b1) != 50 || len(q1) != 20 {
		t.Fatalf("got %d base, %d queries; want 50, 20", len(b1), len(q1))
	}
	for _, v := range append(b1, q1...) {
		if len(v) != 8 {
			t.Fatalf("vector of %d dims, want 8", len(v))
		}
	}
}

// vectorbenchFirst reproduces, verbatim apart from returning the blobs, the
// generator in src/cmd/vectorbench/main.go for n base vectors.
func vectorbenchFirst(seed uint64, dim, n int) [][]byte {
	r := rand.New(rand.NewPCG(seed, seed))
	centres := make([][]float64, 200)
	for i := range centres {
		centres[i] = make([]float64, dim)
		for j := range centres[i] {
			centres[i][j] = r.NormFloat64()
		}
	}
	out := make([][]byte, n)
	for i := range out {
		c := centres[r.IntN(len(centres))]
		b := make([]byte, 4*len(c))
		for j, x := range c {
			binary.LittleEndian.PutUint32(b[4*j:], math.Float32bits(float32(x+0.6*r.NormFloat64())))
		}
		out[i] = b
	}
	return out
}

// pinnedSeed1Dims4 is the first base vector vectorbench generates for seed 1
// and 4 dimensions. Empty until computed once on the Linux test host; while
// empty only the comparison with the verbatim copy above runs.
var pinnedSeed1Dims4 []float32

func TestSynthetic_MatchesVectorbench(t *testing.T) {
	base, _ := Synthetic(1, 3, 4, 0)
	ref := vectorbenchFirst(1, 4, 3)
	for i, blob := range ref {
		for j := range 4 {
			want := math.Float32frombits(binary.LittleEndian.Uint32(blob[4*j:]))
			if base[i][j] != want {
				t.Fatalf("base[%d][%d] = %v, vectorbench gives %v", i, j, base[i][j], want)
			}
		}
	}
	if pinnedSeed1Dims4 != nil && !reflect.DeepEqual(base[0], pinnedSeed1Dims4) {
		t.Fatalf("base[0] = %v, pinned %v", base[0], pinnedSeed1Dims4)
	}
}

func TestTruth_SmallExact(t *testing.T) {
	base := [][]float32{{1, 0}, {0, 1}, {1, 1}, {-1, 0}}
	got := Truth(base, [][]float32{{1, 0.1}}, 3, 2)
	want := [][]int32{{0, 2, 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTruth_TieLowerIndex(t *testing.T) {
	base := [][]float32{{0, 1}, {1, 0}, {0.5, 0.5}, {1, 0}}
	got := Truth(base, [][]float32{{1, 0}}, 2, 1)
	want := [][]int32{{1, 3}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	got = Truth(base, [][]float32{{1, 0}}, 1, 1)
	if !reflect.DeepEqual(got, [][]int32{{1}}) {
		t.Fatalf("k=1: got %v, want [[1]]", got)
	}
}

func TestTruth_ScaleInvariant(t *testing.T) {
	base, queries := Synthetic(3, 300, 16, 20)
	before := Truth(base, queries, 10, 4)
	scaled := make([][]float32, len(base))
	copy(scaled, base)
	v := make([]float32, len(base[5]))
	for j, x := range base[5] {
		v[j] = 10 * x
	}
	scaled[5] = v
	after := Truth(scaled, queries, 10, 4)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("scaling base[5] changed the truth:\nbefore %v\nafter  %v", before, after)
	}
}

func TestAgreement(t *testing.T) {
	if got := Agreement([][]int32{{1, 2}}, [][]int32{{2, 3}}, 2); got != 0.5 {
		t.Fatalf("got %v, want 0.5", got)
	}
}

func TestAgreement_EmptyRowsNotCounted(t *testing.T) {
	a := [][]int32{{}, {1, 2}, nil}
	b := [][]int32{{9}, {1, 2}, {3}}
	if got := Agreement(a, b, 2); got != 1 {
		t.Fatalf("got %v, want 1 (empty rows left out of the divisor)", got)
	}
	if got := Agreement([][]int32{{}}, [][]int32{{1}}, 2); got != 0 {
		t.Fatalf("all rows empty: got %v, want 0", got)
	}
}

// writeIvecsFile writes v to path or fails the test.
func writeIvecsFile(t *testing.T, path string, v [][]int32) {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteIvecs(&buf, v); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTruthCommand_ShippedAgreementOnFullBase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "glove-100-angular")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	base, queries := Synthetic(5, 20, 4, 3)
	writeFvecsFile(t, filepath.Join(dir, BaseFile), base)
	writeFvecsFile(t, filepath.Join(dir, QueryFile), queries)
	truth := Truth(base, queries, AgreementK, 1)

	// Row 0 matches the truth, rows 1 and 2 share only half of their top 10.
	shipped := make([][]int32, len(truth))
	for i, row := range truth {
		shipped[i] = append([]int32(nil), row...)
	}
	for _, i := range []int{1, 2} {
		in := make(map[int32]bool)
		for _, v := range truth[i] {
			in[v] = true
		}
		var other []int32
		for v := int32(0); len(other) < 5; v++ {
			if !in[v] {
				other = append(other, v)
			}
		}
		copy(shipped[i][:5], other)
	}
	writeIvecsFile(t, filepath.Join(dir, GroundTruthFile), shipped)

	tf, err := RunTruth(TruthOptions{Dir: dir, N: 20, Queries: 3, K: AgreementK, Source: CPUTruth(1)})
	if err != nil {
		t.Fatal(err)
	}
	if want := (1 + 0.5 + 0.5) / 3; math.Abs(tf.ShippedAgreement-want) > 1e-9 {
		t.Fatalf("ShippedAgreement = %v, want %v", tf.ShippedAgreement, want)
	}
	m, err := ReadManifest(dir)
	if err != nil || m.Base != 20 {
		t.Fatalf("manifest %+v, err %v; want Base 20", m, err)
	}

	// With n below the base size the shipped truth does not apply.
	tf, err = RunTruth(TruthOptions{Dir: dir, N: 10, Queries: 3, K: AgreementK, Source: CPUTruth(1)})
	if err != nil {
		t.Fatal(err)
	}
	if tf.ShippedAgreement != 0 {
		t.Fatalf("partial base: ShippedAgreement = %v, want 0", tf.ShippedAgreement)
	}
}

func TestTruthCommand_KCappedAtN(t *testing.T) {
	dir := t.TempDir()
	base, queries := Synthetic(6, 20, 4, 2)
	writeFvecsFile(t, filepath.Join(dir, BaseFile), base)
	writeFvecsFile(t, filepath.Join(dir, QueryFile), queries)
	tf, err := RunTruth(TruthOptions{Dir: dir, N: 5, Queries: 2, K: 10, Source: CPUTruth(1)})
	if err != nil {
		t.Fatal(err)
	}
	if tf.K != 5 || tf.N != 5 || tf.File != TruthName(5, 10) || tf.File != "truth-cosine-n5-k10.ivecs" {
		t.Fatalf("truth file %+v, want K 5 and file truth-cosine-n5-k10.ivecs", tf)
	}
	if _, err := os.Stat(filepath.Join(dir, tf.File)); err != nil {
		t.Fatal(err)
	}
	m, err := ReadManifest(dir)
	if err != nil || m.Base != 0 {
		t.Fatalf("manifest %+v, err %v; want Base 0 for a partial base", m, err)
	}
}

func TestTruthCommand(t *testing.T) {
	dir := t.TempDir()
	base, queries := Synthetic(11, 500, 12, 1000)
	writeFvecsFile(t, filepath.Join(dir, BaseFile), base)
	writeFvecsFile(t, filepath.Join(dir, QueryFile), queries)

	tf, err := RunTruth(TruthOptions{Dir: dir, N: 500, Queries: 1000, K: 100, Source: CPUTruth(4)})
	if err != nil {
		t.Fatal(err)
	}
	if tf.File != "truth-cosine-n500-k100.ivecs" || tf.N != 500 || tf.Queries != 1000 || tf.K != 100 {
		t.Fatalf("truth file %+v", tf)
	}
	f, err := os.Open(filepath.Join(dir, tf.File))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := ReadIvecs(f, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1000 {
		t.Fatalf("%d rows, want 1000", len(rows))
	}
	for i, r := range rows {
		if len(r) != 100 {
			t.Fatalf("row %d has %d entries, want 100", i, len(r))
		}
	}
	if want := Truth(base, queries[:1], 100, 1)[0]; !reflect.DeepEqual(rows[0], want) {
		t.Fatalf("row 0 = %v, want %v", rows[0], want)
	}

	m, err := ReadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Truth) != 1 || m.Truth[0].File != tf.File {
		t.Fatalf("manifest truth %+v, want one entry for %s", m.Truth, tf.File)
	}

	// Running again replaces the entry instead of adding a second one.
	if _, err := RunTruth(TruthOptions{Dir: dir, N: 500, Queries: 1000, K: 100, Source: CPUTruth(2)}); err != nil {
		t.Fatal(err)
	}
	if m, err = ReadManifest(dir); err != nil || len(m.Truth) != 1 {
		t.Fatalf("after rerun: manifest truth %+v, err %v", m.Truth, err)
	}
}

// writeFvecsFile writes v to path or fails the test.
func writeFvecsFile(t *testing.T, path string, v [][]float32) {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteFvecs(&buf, v); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}
