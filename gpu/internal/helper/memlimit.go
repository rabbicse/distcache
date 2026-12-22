// This file parses the --gpu-mem-limit flag into a byte budget for the store.

package helper

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// memUnits are the size suffixes --gpu-mem-limit accepts, as in redis.conf:
// k, m, g are powers of 1000 and kb, mb, gb powers of 1024.
var memUnits = []struct {
	suffix string
	mul    uint64
}{
	{"kb", 1 << 10}, {"mb", 1 << 20}, {"gb", 1 << 30}, {"tb", 1 << 40},
	{"k", 1e3}, {"m", 1e6}, {"g", 1e9}, {"t", 1e12}, {"b", 1},
}

// ParseMemLimit turns a --gpu-mem-limit value into bytes, given the device's
// total and free memory. Empty means the default: no limit (0) on a device
// that reports no memory, such as the CPU backend, else 90% of free memory.
// A value is bytes with an optional suffix (512mb, 3gb) or a percentage of
// free memory (80%); 0 means no limit.
func ParseMemLimit(s string, memTotal, memFree uint64) (uint64, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		if memTotal == 0 {
			return 0, nil
		}
		return memFree * 9 / 10, nil
	}
	if pct, ok := strings.CutSuffix(s, "%"); ok {
		p, err := strconv.ParseUint(pct, 10, 8)
		if err != nil || p == 0 || p > 100 {
			return 0, fmt.Errorf("gpu-mem-limit %q: percentage must be 1 to 100", s)
		}
		if memTotal == 0 {
			return 0, fmt.Errorf("gpu-mem-limit %q: this backend reports no device memory; give bytes", s)
		}
		return memFree * p / 100, nil
	}
	num, mul := s, uint64(1)
	for _, u := range memUnits {
		if n, ok := strings.CutSuffix(s, u.suffix); ok {
			num, mul = n, u.mul
			break
		}
	}
	v, err := strconv.ParseUint(num, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("gpu-mem-limit %q: want bytes like 512mb or a percentage like 80%%", s)
	}
	if v > math.MaxUint64/mul {
		return 0, fmt.Errorf("gpu-mem-limit %q: too large", s)
	}
	return v * mul, nil
}
