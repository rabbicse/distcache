// Tests for the VADD and VSIM commands vectorbench builds.

package main

import (
	"slices"
	"testing"
)

// strs turns command arguments back into strings, replacing the FP32 blob
// (argument 3) with its length.
func strs(args [][]byte) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = string(a)
		if i == 3 {
			out[i] = "<" + string(rune('0'+len(a)/4)) + " floats>"
		}
	}
	return out
}

func TestVaddArgs(t *testing.T) {
	b := &bench{cfg: config{prefix: "vb:", keys: 3, cas: true, quant: "bin", efConstruction: 200, m: 32, filterAttrs: true}}
	got := strs(b.vaddArgs(7, []float32{1, 2}, nil))
	want := []string{"VADD", "vb:1", "FP32", "<2 floats>", "7", "CAS", "BIN", "EF", "200",
		"SETATTR", `{"cat":7,"year":2007}`, "M", "32"}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	b.cfg = config{prefix: "p", keys: 1, quant: "q8"}
	if got := strs(b.vaddArgs(5, []float32{1}, nil)); !slices.Equal(got, []string{"VADD", "p0", "FP32", "<1 floats>", "5", "Q8"}) {
		t.Fatalf("defaults send only the quantization: %q", got)
	}
}

func TestVsimArgs(t *testing.T) {
	b := &bench{cfg: config{prefix: "vb:", keys: 2, count: 10, ef: 100, filter: ".cat == 3", filterEF: 500}}
	got := strs(b.vsimArgs(1, []float32{1, 2, 3}, nil))
	want := []string{"VSIM", "vb:1", "FP32", "<3 floats>", "COUNT", "10", "EF", "100", "FILTER", ".cat == 3", "FILTER-EF", "500"}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	b.cfg = config{prefix: "vb:", keys: 1, count: 5}
	if got := strs(b.vsimArgs(0, []float32{1}, nil)); len(got) != 6 {
		t.Fatalf("defaults: %q", got)
	}
}
