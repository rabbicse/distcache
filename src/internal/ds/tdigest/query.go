// Queries: min and max, CDF, quantiles, ranks and the trimmed mean. The
// interpolation follows t-digest-c (td_cdf, td_quantile, td_quantiles,
// td_trimmed_mean) and the rank rules follow RedisBloom's rm_tdigest.c.

package tdigest

import "math"

// size returns the total weight. The mutex must be held.
func (d *Digest) size() int64 { return d.mergedWeight + d.unmergedWeight }

// Size returns the number of observations.
func (d *Digest) Size() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.size()
}

// Min returns the smallest observation, or NaN when there is none.
func (d *Digest) Min() float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.size() == 0 {
		return math.NaN()
	}
	return d.min
}

// Max returns the largest observation, or NaN when there is none.
func (d *Digest) Max() float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.size() == 0 {
		return math.NaN()
	}
	return d.max
}

// CDFs estimates, for each value, the fraction of observations below it plus
// half of those equal to it.
func (d *Digest) CDFs(values []float64) []float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]float64, len(values))
	for i, v := range values {
		out[i] = d.cdf(v)
	}
	return out
}

// cdf is td_cdf.
func (d *Digest) cdf(val float64) float64 {
	d.compress()
	n := d.merged
	switch {
	case n == 0:
		return math.NaN()
	case val < d.min:
		return 0
	case val > d.max:
		return 1
	case n == 1:
		width := d.max - d.min
		if val-d.min <= width {
			return 0.5
		}
		return (val - d.min) / width
	}
	total := float64(d.mergedWeight)
	// Left tail, between the minimum and the first centroid.
	if first := d.means[0]; val < first {
		width := first - d.min
		if !(width > 0) {
			return 0
		}
		if val == d.min {
			return 0.5 / total
		}
		return (1 + float64((val-d.min)/width*(float64(d.weights[0])/2-1))) / total
	}
	// Right tail, between the last centroid and the maximum.
	if last := d.means[n-1]; val > last {
		width := d.max - last
		if !(width > 0) {
			return 1
		}
		if val == d.max {
			return 1 - 0.5/total
		}
		return 1 - (1+float64((d.max-val)/width*(float64(d.weights[n-1])/2-1)))/total
	}
	soFar := 0.0
	for i := 0; i < n-1; i++ {
		mean, next := d.means[i], d.means[i+1]
		w, nextW := float64(d.weights[i]), float64(d.weights[i+1])
		switch {
		case mean == val:
			// All centroids exactly at val count as one.
			dw := 0.0
			for ; i < n && d.means[i] == val; i++ {
				dw += float64(d.weights[i])
			}
			return (soFar + float64(dw/2)) / float64(d.mergedWeight)
		case mean <= val && val < next:
			if !(next-mean > 0) {
				return (soFar + float64((w+nextW)/2)) / total
			}
			// A centroid of weight 1 sits exactly at its mean and takes no
			// part in the interpolation.
			var leftOut, rightOut float64
			if w == 1 {
				if nextW == 1 {
					return (soFar + 1) / total
				}
				leftOut = 0.5
			} else if nextW == 1 {
				rightOut = 0.5
			}
			dw := (w+nextW)/2 - leftOut - rightOut
			base := soFar + float64(w/2) + leftOut
			return (base + float64(dw*(val-mean)/(next-mean))) / total
		default:
			soFar += w
		}
	}
	return 1 - 0.5/total
}

// cursor is the scan position quantiles in ascending order share.
type cursor struct {
	weightSoFar float64
	node        int
}

// start returns a cursor at the first centroid. merged must be at least 1.
func (d *Digest) start() cursor { return cursor{weightSoFar: float64(d.weights[0]) / 2} }

// valueAt is td_internal_iterate_centroids_to_index: the value at the given
// weight offset, scanning forward from c. merged must be at least 2.
func (d *Digest) valueAt(index float64, c *cursor) float64 {
	n := d.merged
	total := float64(d.mergedWeight)
	leftW := float64(d.weights[0])
	// One observation is known to be at min, so a heavy first centroid
	// interpolates towards it.
	if leftW > 1 && index < leftW/2 {
		return d.min + float64((index-1)/(leftW/2-1)*(d.means[0]-d.min))
	}
	if index > float64(d.mergedWeight-1) {
		return d.max
	}
	rightW, rightMean := float64(d.weights[n-1]), d.means[n-1]
	if rightW > 1 && total-index <= rightW/2 {
		return d.max - float64((total-index-1)/(rightW/2-1)*(d.max-rightMean))
	}
	for ; c.node < n-1; c.node++ {
		w, nextW := float64(d.weights[c.node]), float64(d.weights[c.node+1])
		mean, next := d.means[c.node], d.means[c.node+1]
		dw := (w + nextW) / 2
		if c.weightSoFar+dw > index {
			var leftUnit, rightUnit float64
			if w == 1 {
				if index-c.weightSoFar < 0.5 {
					return mean
				}
				leftUnit = 0.5
			}
			if nextW == 1 {
				if c.weightSoFar+dw-index <= 0.5 {
					return next
				}
				rightUnit = 0.5
			}
			z1 := index - c.weightSoFar - leftUnit
			z2 := c.weightSoFar + dw - index - rightUnit
			return weightedAverage(mean, z2, next, z1)
		}
		c.weightSoFar += dw
	}
	z1 := index - total - float64(rightW/2)
	z2 := rightW/2 - z1
	return weightedAverage(rightMean, z1, d.max, z2)
}

// weightedAverage returns the weighted average of x1 and x2, clamped between
// them. The comparisons are written out to treat NaN as the C macros do.
func weightedAverage(x1, w1, x2, w2 float64) float64 {
	if !(x1 <= x2) {
		x1, w1, x2, w2 = x2, w2, x1, w1
	}
	x := (float64(x1*w1) + float64(x2*w2)) / (w1 + w2)
	if !(x < x2) {
		x = x2
	}
	if x1 > x {
		return x1
	}
	return x
}

// quantile is td_quantile: NaN for q outside [0, 1].
func (d *Digest) quantile(q float64) float64 {
	d.compress()
	switch {
	case d.merged == 0 || !(q >= 0 && q <= 1):
		return math.NaN()
	case d.merged == 1:
		return d.means[0]
	}
	index := q * float64(d.mergedWeight)
	if index < 1 {
		return d.min
	}
	c := d.start()
	return d.valueAt(index, &c)
}

// Quantiles estimates the value at each quantile, all in [0, 1]. As
// TDIGEST.QUANTILE does, every non-decreasing run of quantiles is answered by
// one scan (td_quantiles).
func (d *Digest) Quantiles(qs []float64) []float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.compress()
	out := make([]float64, len(qs))
	var c cursor
	for i, q := range qs {
		switch d.merged {
		case 0:
			out[i] = math.NaN()
		case 1:
			out[i] = d.means[0]
		default:
			if i == 0 || !(qs[i-1] <= q) {
				c = d.start()
			}
			out[i] = d.valueAt(q*float64(d.mergedWeight), &c)
		}
	}
	return out
}

// Ranks estimates, for each value, the number of observations smaller than it
// (larger, when reverse) plus half of those equal to it. It returns -2 for an
// empty digest, -1 for a value before the first observation and the size for
// one after the last.
func (d *Digest) Ranks(values []float64, reverse bool) []int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	size := float64(d.size())
	lo, hi := d.min, d.max
	out := make([]int64, len(values))
	for i, v := range values {
		var rank float64
		switch {
		case size == 0:
			rank = -2
		case v < lo:
			rank = -1
			if reverse {
				rank = size
			}
		case v > hi:
			rank = size
			if reverse {
				rank = -1
			}
		default:
			n := float64(d.cdf(v) * size)
			if reverse {
				rank = math.Round(size - math.Round(n))
			} else {
				rank = halfRoundDown(n)
			}
		}
		out[i] = cLongLong(rank)
	}
	return out
}

// halfRoundDown rounds to the nearest integer, halves towards zero.
func halfRoundDown(f float64) float64 {
	whole, frac := math.Modf(f)
	switch {
	case math.Abs(frac) <= 0.5:
		return whole
	case whole >= 0:
		return whole + 1
	default:
		return whole - 1
	}
}

// cLongLong converts f as the C cast does on x86-64, where NaN and values out
// of range give the smallest integer. A digest holding one observation yields
// NaN ranks.
func cLongLong(f float64) int64 {
	if f >= math.MinInt64 && f < math.MaxInt64 {
		return int64(f)
	}
	return math.MinInt64
}

// ByRanks estimates the value at each rank, counted from the smallest
// observation (the largest, when reverse). Ranks must not be negative. A rank
// of the size or more gives +Inf (-Inf when reverse); an empty digest gives
// NaN.
func (d *Digest) ByRanks(ranks []int64, reverse bool) []float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	size := float64(d.size())
	lo, hi := d.min, d.max
	out := make([]float64, len(ranks))
	for i, r := range ranks {
		rank := float64(r)
		switch {
		case size == 0:
			out[i] = math.NaN()
		case rank == 0:
			out[i] = lo
			if reverse {
				out[i] = hi
			}
		case rank >= size:
			out[i] = math.Inf(1)
			if reverse {
				out[i] = math.Inf(-1)
			}
		default:
			if reverse {
				rank = size - rank - 1
			}
			out[i] = d.quantile(rank / size)
		}
	}
	return out
}

// TrimmedMean estimates the mean of the observations between the quantiles lo
// and hi, both in [0, 1]. It returns NaN for an empty digest.
func (d *Digest) TrimmedMean(lo, hi float64) float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.compress()
	switch d.merged {
	case 0:
		return math.NaN()
	case 1:
		return d.means[0]
	}
	left := math.Floor(float64(d.mergedWeight) * lo)
	right := math.Ceil(float64(d.mergedWeight) * hi)
	var done, sum, count float64
	for i, mean := range d.means[:d.merged] {
		w := float64(d.weights[i])
		// The part of this centroid that falls between the two cuts.
		add := w - min(max(0, left-done), w)
		add = min(max(0, right-done), add)
		done += w
		sum += float64(mean * add)
		count += add
		if done >= right {
			break
		}
	}
	return sum / count
}
