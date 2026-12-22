package gpuproto

// This file holds pure-Go reference copies of the vector set distance
// functions. The GPU helper is a separate module that cannot import the
// server's internal packages, so it uses these to produce distances that are
// bit-identical to the CPU index. The operation order and the explicit float32
// conversions must stay exactly as in src/internal/ds/vectorset/hnsw.go.

// dotQ8 is the dot product of two int8 vectors of equal length. It is integer
// arithmetic, so any summation order gives the same result.
func dotQ8(x, y []int8) int32 {
	var d0, d1 int32
	n := len(x)
	y = y[:n]
	i := 0
	for ; i+7 < n; i += 8 {
		d0 += int32(x[i])*int32(y[i]) + int32(x[i+1])*int32(y[i+1]) + int32(x[i+2])*int32(y[i+2]) + int32(x[i+3])*int32(y[i+3])
		d1 += int32(x[i+4])*int32(y[i+4]) + int32(x[i+5])*int32(y[i+5]) + int32(x[i+6])*int32(y[i+6]) + int32(x[i+7])*int32(y[i+7])
	}
	for ; i < n; i++ {
		d0 += int32(x[i]) * int32(y[i])
	}
	return d0 + d1
}

// DistF32 is the cosine distance of two unit-length float32 vectors, as
// computed by the CPU index.
func DistF32(x, y []float32) float32 {
	var d0, d1 float32
	n := len(x)
	y = y[:n]
	i := 0
	for ; i+7 < n; i += 8 {
		d0 += float32(float32(float32(x[i]*y[i])+float32(x[i+1]*y[i+1]))+float32(x[i+2]*y[i+2])) + float32(x[i+3]*y[i+3])
		d1 += float32(float32(float32(x[i+4]*y[i+4])+float32(x[i+5]*y[i+5]))+float32(x[i+6]*y[i+6])) + float32(x[i+7]*y[i+7])
	}
	for ; i < n; i++ {
		d0 += float32(x[i] * y[i])
	}
	return 1 - (d0 + d1)
}

// DistQ8 is the distance of two Q8 vectors with ranges rx and ry, clamped to
// [0, 2]; a zero vector is at distance 1 from anything.
func DistQ8(x, y []int8, rx, ry float32) float32 {
	if rx == 0 || ry == 0 {
		return 1
	}
	scale := float32(rx/127) * float32(ry/127)
	d := 1 - float32(float32(dotQ8(x, y))*scale)
	if d < 0 {
		return 0
	}
	if d > 2 {
		return 2
	}
	return d
}
