// Tests for the fvecs/ivecs reader and the dataset helpers.

package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fvecs encodes vectors in the fvecs layout.
func fvecs(vs ...[]float32) []byte {
	var b []byte
	for _, v := range vs {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(v)))
		b = appendFP32(b, v)
	}
	return b
}

// ivecs encodes vectors in the ivecs layout.
func ivecs(vs ...[]int32) []byte {
	var b []byte
	for _, v := range vs {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(v)))
		for _, x := range v {
			b = binary.LittleEndian.AppendUint32(b, uint32(x))
		}
	}
	return b
}

func TestReadVecs(t *testing.T) {
	data := fvecs([]float32{1, 2, 3}, []float32{4, 5, 6}, []float32{-1, 0.5, 7})
	got, dim, err := readVecs(bytes.NewReader(data), 0, math.Float32frombits)
	if err != nil {
		t.Fatal(err)
	}
	if dim != 3 || !slices.Equal(got, []float32{1, 2, 3, 4, 5, 6, -1, 0.5, 7}) {
		t.Fatalf("got dim %d %v", dim, got)
	}
	got, _, err = readVecs(bytes.NewReader(data), 2, math.Float32frombits)
	if err != nil || len(got) != 6 {
		t.Fatalf("limit 2: %v %v", got, err)
	}
}

func TestReadVecsErrors(t *testing.T) {
	good := fvecs([]float32{1, 2}, []float32{3, 4})
	badDim := binary.LittleEndian.AppendUint32(nil, 0xFFFFFFFF) // -1
	mismatch := fvecs([]float32{1, 2}, []float32{3, 4, 5})
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"empty", nil, "no vectors"},
		{"truncated header", good[:len(good)-12+2], "vector 1: truncated dimension header"},
		{"truncated body", good[:len(good)-3], "vector 1: truncated: got 5 of 8 bytes"},
		{"negative dimension", badDim, "invalid dimension -1"},
		{"huge dimension", binary.LittleEndian.AppendUint32(nil, 1<<20), "invalid dimension"},
		{"dimension changes", mismatch, "vector 1: dimension 3 differs from the first vector's 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := readVecs(bytes.NewReader(tc.data), 0, math.Float32frombits)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestReadVecFile(t *testing.T) {
	dir := t.TempDir()
	fv := filepath.Join(dir, "train.fvecs")
	if err := os.WriteFile(fv, fvecs([]float32{1, 2}, []float32{3, 4}, []float32{5, 6}), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := readFvecs(fv, 2)
	if err != nil {
		t.Fatal(err)
	}
	if f.dim != 2 || f.total != 3 || !slices.Equal(f.data, []float32{1, 2, 3, 4}) {
		t.Fatalf("got %+v", f)
	}

	iv := filepath.Join(dir, "gt.ivecs")
	if err := os.WriteFile(iv, ivecs([]int32{7, 1, 3}), 0o644); err != nil {
		t.Fatal(err)
	}
	g, err := readIvecs(iv, 0)
	if err != nil || g.dim != 3 || g.total != 1 || !slices.Equal(g.data, []int32{7, 1, 3}) {
		t.Fatalf("ivecs: %+v %v", g, err)
	}

	// A tail too short to be a vector is caught by the size check even when
	// the limit stops reading before it.
	bad := filepath.Join(dir, "bad.fvecs")
	if err := os.WriteFile(bad, append(fvecs([]float32{1, 2}, []float32{3, 4}), 1, 0), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readFvecs(bad, 1); err == nil || !strings.Contains(err.Error(), "truncated or corrupt") {
		t.Fatalf("err %v", err)
	}
	if _, err := readFvecs(filepath.Join(dir, "missing.fvecs"), 0); err == nil {
		t.Fatal("no error for a missing file")
	}
}

func TestExtraVector(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	d := &dataset{dim: 2, n: 1, base: []float32{1, 1, 2, 2}}
	v := make([]float32, 2)
	d.extraVector(1, r, v) // the unloaded train vector
	if !slices.Equal(v, []float32{2, 2}) {
		t.Fatalf("got %v", v)
	}
	d.extraVector(5, r, v) // past the file: a jittered copy of vector 0
	if v[0] == 0 || math.Abs(float64(v[0])-1) > 0.5 {
		t.Fatalf("jittered copy %v", v)
	}
	rd := &dataset{dim: 3, n: 0, base: make([]float32, 0), centres: newCentres(r, 2, 3)}
	rd.extraVector(0, r, make([]float32, 3)) // random data generates
}
