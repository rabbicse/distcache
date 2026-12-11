package vectorset

// hasAVX2 is whether the CPU and the operating system support AVX2.
var hasAVX2 = detectAVX2()

// cpuid runs the CPUID instruction.
func cpuid(leaf, subleaf uint32) (eax, ebx, ecx, edx uint32)

// xgetbv returns the low half of extended control register 0, which says
// which register state the operating system saves.
func xgetbv() uint32

// dotQ8AVX2 is the dot product of the first n bytes of x and y. n must be a
// positive multiple of 32 and both vectors at least n long.
//
//go:noescape
func dotQ8AVX2(x, y *int8, n int) int32

func detectAVX2() bool {
	if maxLeaf, _, _, _ := cpuid(0, 0); maxLeaf < 7 {
		return false
	}
	const osxsave, avx = 1 << 27, 1 << 28
	if _, _, c, _ := cpuid(1, 0); c&(osxsave|avx) != osxsave|avx {
		return false
	}
	const xmmAndYmm = 1<<1 | 1<<2
	if xgetbv()&xmmAndYmm != xmmAndYmm {
		return false
	}
	_, b, _, _ := cpuid(7, 0)
	return b&(1<<5) != 0
}

// dotQ8 is the dot product of two int8 vectors of equal length.
func dotQ8(x, y []int8) int32 {
	n := len(x)
	y = y[:n]
	if !hasAVX2 || n < 32 {
		return dotQ8Generic(x, y)
	}
	whole := n &^ 31
	return dotQ8AVX2(&x[0], &y[0], whole) + dotQ8Generic(x[whole:], y[whole:])
}
