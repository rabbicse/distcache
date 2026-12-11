package vectorset

// dotQ8Generic is the dot product of two int8 vectors of equal length, in
// plain Go. The assembly versions must return exactly the same value.
func dotQ8Generic(x, y []int8) int32 {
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
