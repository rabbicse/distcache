// Unit tests for the t-digest. Expected numbers come from RedisBloom 8.4.9's
// test suite (tests/flow/test_tdigest.py) and from walking its t-digest-c
// algorithm by hand.
package tdigest

import (
	"math"
	"reflect"
	"testing"
)

// build returns a digest with the given compression holding values.
func build(t testing.TB, compression int64, values ...float64) *Digest {
	t.Helper()
	d, err := New(compression)
	if err != nil {
		t.Fatalf("New(%d): %v", compression, err)
	}
	for _, v := range values {
		if err := d.Add(v); err != nil {
			t.Fatalf("Add(%v): %v", v, err)
		}
	}
	return d
}

// seq returns the integers from..to as floats.
func seq(from, to int) []float64 {
	var s []float64
	for i := from; i <= to; i++ {
		s = append(s, float64(i))
	}
	return s
}

func TestNewBounds(t *testing.T) {
	for _, c := range []int64{0, -1, math.MaxInt64, MaxCompression() + 1} {
		if _, err := New(c); err == nil {
			t.Errorf("New(%d) succeeded", c)
		}
	}
	d := build(t, MaxCompression())
	if d.MemUsage() > MaxBytes+8 {
		t.Errorf("MemUsage %d over the cap %d", d.MemUsage(), MaxBytes)
	}
}

func TestInfo(t *testing.T) {
	d := build(t, 100, seq(1, 100)...)
	want := Info{Compression: 100, Capacity: 610, UnmergedNodes: 100, UnmergedWeight: 100, MemoryUsage: 9768}
	if got := d.Info(); got != want {
		t.Fatalf("Info = %+v, want %+v", got, want)
	}
	d.Quantiles([]float64{0.5}) // reading compresses, as in t-digest-c
	got := d.Info()
	if got.UnmergedNodes != 0 || got.MergedWeight != 100 || got.UnmergedWeight != 0 || got.Compressions != 1 {
		t.Fatalf("after a read: %+v", got)
	}
	d.Reset()
	if got := d.Info(); got != (Info{Compression: 100, Capacity: 610, MemoryUsage: 9768}) {
		t.Fatalf("after Reset: %+v", got)
	}
}

func TestEmpty(t *testing.T) {
	d := build(t, 100)
	for name, v := range map[string]float64{
		"min": d.Min(), "max": d.Max(), "trimmed": d.TrimmedMean(0.2, 0.8),
		"quantile": d.Quantiles([]float64{0.5})[0], "cdf": d.CDFs([]float64{1})[0],
		"byrank": d.ByRanks([]int64{0}, false)[0],
	} {
		if !math.IsNaN(v) {
			t.Errorf("%s of an empty digest = %v, want NaN", name, v)
		}
	}
	for _, reverse := range []bool{false, true} {
		if got := d.Ranks([]float64{0, 1}, reverse); !reflect.DeepEqual(got, []int64{-2, -2}) {
			t.Errorf("ranks (reverse %v) = %v", reverse, got)
		}
	}
}

// TestSingleSample pins an upstream quirk: t-digest-c never merges a digest
// of total weight 1, so everything that reads merged centroids sees none.
func TestSingleSample(t *testing.T) {
	d := build(t, 100, 7)
	if d.Min() != 7 || d.Max() != 7 {
		t.Fatalf("min/max = %v %v", d.Min(), d.Max())
	}
	if v := d.Quantiles([]float64{0.5})[0]; !math.IsNaN(v) {
		t.Errorf("quantile = %v, want NaN", v)
	}
	if got := d.Info(); got.UnmergedNodes != 1 || got.Compressions != 0 {
		t.Errorf("info = %+v", got)
	}
	// (long long)NaN on x86-64.
	if got := d.Ranks([]float64{7, 6, 8}, false); !reflect.DeepEqual(got, []int64{math.MinInt64, -1, 1}) {
		t.Errorf("ranks = %v", got)
	}
	if got := d.ByRanks([]int64{0, 1}, false); got[0] != 7 || !math.IsInf(got[1], 1) {
		t.Errorf("byrank = %v", got)
	}
}

func TestRankGoldens(t *testing.T) {
	d := build(t, 1000, 1, 2, 2, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 5)
	in := []float64{0, 1, 2, 3, 4, 5, 6}
	if got, want := d.Ranks(in, false), []int64{-1, 0, 2, 4, 8, 12, 15}; !reflect.DeepEqual(got, want) {
		t.Errorf("rank = %v, want %v", got, want)
	}
	if got, want := d.Ranks(in, true), []int64{15, 14, 13, 10, 7, 2, -1}; !reflect.DeepEqual(got, want) {
		t.Errorf("revrank = %v, want %v", got, want)
	}
	s := build(t, 1000, 10, 20, 30, 40, 50, 60)
	if got, want := s.Ranks([]float64{0, 10, 20, 30, 40, 50, 60, 70}, false), []int64{-1, 0, 1, 2, 3, 4, 5, 6}; !reflect.DeepEqual(got, want) {
		t.Errorf("round down rank = %v, want %v", got, want)
	}
	u := build(t, 500, seq(0, 19)...)
	if got, want := u.Ranks([]float64{-1, 0, 19, 20, 18, 10, 1}, false), []int64{-1, 0, 19, 20, 18, 10, 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("rank 0..19 = %v, want %v", got, want)
	}
	if got, want := u.Ranks([]float64{20, 0, 19, 50, 18, 10, 1}, true), []int64{-1, 19, 0, -1, 1, 9, 18}; !reflect.DeepEqual(got, want) {
		t.Errorf("revrank 0..19 = %v, want %v", got, want)
	}
}

func TestByRankGoldens(t *testing.T) {
	d := build(t, 1000, 1, 2, 2, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 5)
	inf := math.Inf(1)
	ranks := []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	want := []float64{5, 5, 5, 5, 5, 4, 4, 4, 4, 3, 3, 3, 2, 2, 1, -inf}
	if got := d.ByRanks(ranks, true); !reflect.DeepEqual(got, want) {
		t.Errorf("byrevrank = %v, want %v", got, want)
	}
	down := []int64{15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0}
	want = []float64{inf, 5, 5, 5, 5, 5, 4, 4, 4, 4, 3, 3, 3, 2, 2, 1}
	if got := d.ByRanks(down, false); !reflect.DeepEqual(got, want) {
		t.Errorf("byrank = %v, want %v", got, want)
	}
}

func TestQuantilesAndCDF(t *testing.T) {
	d := build(t, 500)
	for i := 1; i < 10000; i++ {
		if err := d.Add(float64(i) * 0.01); err != nil {
			t.Fatal(err)
		}
	}
	got := d.Quantiles([]float64{0.95, 0.99, 0.01, 0.5, 0, 1})
	for i, want := range []float64{95, 99, 1, 50, 0.01, 99.99} {
		if math.Abs(got[i]-want) > 0.05 {
			t.Errorf("quantile %d = %v, want about %v", i, got[i], want)
		}
	}
	if got[4] != d.Min() || got[5] != d.Max() {
		t.Errorf("quantiles 0 and 1 = %v %v, want min and max", got[4], got[5])
	}
	c := build(t, 500, seq(1, 99)...)
	cdf := c.CDFs([]float64{1, 99, 0, 100, math.Inf(1), math.Inf(-1), 50})
	want := []float64{0.5 / 99, 98.5 / 99, 0, 1, 1, 0, 0.5}
	for i := range want {
		if math.Abs(cdf[i]-want[i]) > 1e-12 {
			t.Errorf("cdf %d = %v, want %v", i, cdf[i], want[i])
		}
	}
}

func TestTrimmedMeanGoldens(t *testing.T) {
	d := build(t, 500, 1, 1, 1, 1, 1, 1, 1, 1, 1, 5)
	for _, c := range []struct{ lo, hi, want float64 }{
		{0.10, 0.90, 1}, {0.095, 0.905, 1.4}, {0.05, 0.95, 1.4}, {0.01, 0.99, 1.4},
	} {
		if got := d.TrimmedMean(c.lo, c.hi); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("trimmed mean(%v, %v) = %v, want %v", c.lo, c.hi, got, c.want)
		}
	}
	u := build(t, 500, seq(0, 19)...)
	for _, c := range [][2]float64{{0.1, 0.9}, {0, 1}, {0.2, 0.8}} {
		if got := u.TrimmedMean(c[0], c[1]); math.Abs(got-9.5) > 1e-9 {
			t.Errorf("trimmed mean(%v) = %v, want 9.5", c, got)
		}
	}
}

func TestCompressionBoundsNodes(t *testing.T) {
	d := build(t, 100)
	for i := range 100000 {
		if err := d.Add(float64((i * 7919) % 100003)); err != nil {
			t.Fatal(err)
		}
	}
	in := d.Info()
	if in.MergedNodes+in.UnmergedNodes >= in.Capacity || in.Compressions == 0 {
		t.Fatalf("info = %+v", in)
	}
	if in.MergedWeight+in.UnmergedWeight != 100000 {
		t.Fatalf("weight = %+v", in)
	}
	if q := d.Quantiles([]float64{0.5})[0]; math.Abs(q-50000) > 1000 {
		t.Errorf("median = %v", q)
	}
}

// TestManyEqualValues covers the quicksort's worst case: a large digest of
// equal values must not take quadratic time.
func TestManyEqualValues(t *testing.T) {
	d := build(t, 100000)
	for range 700000 {
		if err := d.Add(1); err != nil {
			t.Fatal(err)
		}
	}
	if q := d.Quantiles([]float64{0.5})[0]; q != 1 {
		t.Errorf("median = %v", q)
	}
}

func TestMerge(t *testing.T) {
	a := build(t, 100, seq(1, 10)...)
	b := build(t, 200, seq(11, 20)...)
	dst := build(t, 100)
	for _, src := range []*Digest{a, b} {
		if err := dst.Merge(src); err != nil {
			t.Fatal(err)
		}
	}
	if dst.Size() != 20 || dst.Min() != 1 || dst.Max() != 20 {
		t.Fatalf("merged: size %d min %v max %v", dst.Size(), dst.Min(), dst.Max())
	}
	// Merging compresses the source, as td_merge does.
	if got := a.Info(); got.UnmergedNodes != 0 || got.MergedWeight != 10 {
		t.Errorf("source = %+v", got)
	}
}

// TestMergeOverflow doubles a digest until its weight no longer fits int64.
func TestMergeOverflow(t *testing.T) {
	d := build(t, 100, 1, 2, 3, 4)
	for i := range 80 {
		next := build(t, 100)
		err := next.Merge(d)
		if err == nil {
			err = next.Merge(d)
		}
		if err != nil {
			if err != ErrOverflow {
				t.Fatalf("round %d: %v", i, err)
			}
			if d.Size() <= 0 {
				t.Fatalf("size %d", d.Size())
			}
			// What commands built must still load.
			d.Quantiles([]float64{0.5})
			roundTrip(t, d)
			return
		}
		d = next
		roundTrip(t, d)
	}
	t.Fatal("no overflow after 80 doublings")
}
