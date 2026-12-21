// Automatic sizing of the heap floor.
//
// With the setting at Auto the floor is not a fixed heap size but a fixed
// headroom above the live heap: the heap may grow by AutoBase bytes of garbage
// between collections. While the live heap is below that headroom GOGC is
// raised, so collections are expected to stay rare as the keyspace grows; once the live heap
// is larger, Go's default goal of twice the live heap is already more and the
// floor stops having an effect. The extra memory is therefore at most the
// headroom, reached while the live heap is about as large as it.
//
// The headroom is half of maxmemory when that is set, otherwise a sixteenth
// of the memory limit: the smallest of the machine's RAM, a cgroup memory
// limit and GOMEMLIMIT. It is capped at AutoMaxBase and never more than an
// eighth of the memory limit, so several servers on one small machine stay
// well inside it.

package gcfloor

import (
	"bufio"
	"bytes"
	"io/fs"
	"math"
	"os"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
)

// Auto is the floor setting that sizes the floor from maxmemory or the
// memory available (see AutoBase), raising it with the live heap.
const Auto = -1

// Bounds of the automatic headroom.
const (
	// AutoMinBase is the headroom when nothing better is known: the fixed
	// floor earlier releases used by default.
	AutoMinBase = 64 << 20
	// AutoMaxBase caps the headroom on large machines.
	AutoMaxBase = 2 << 30
	// limitShare is the share of the memory limit used without maxmemory.
	limitShare = 16
	// limitCapShare is the largest share of the memory limit ever used.
	limitCapShare = 8
	// unlimitedV1 is the smallest cgroup v1 limit taken to mean "no limit"
	// (the kernel reports one just under 2^63 when none is set).
	unlimitedV1 = 1 << 62
)

// AutoBase returns the headroom Auto keeps above the live heap, given
// maxmemory (0 when unset) and the memory limit (0 when unknown).
func AutoBase(maxmemory, limit int64) int64 {
	var base int64
	switch {
	case maxmemory > 0:
		base = maxmemory / 2
	case limit > 0:
		base = limit / limitShare
	default:
		return AutoMinBase
	}
	least := int64(AutoMinBase)
	if limit > 0 {
		base = min(base, limit/limitCapShare)
		least = min(least, limit/limitCapShare)
	}
	return max(min(base, AutoMaxBase), least)
}

// resolve returns the floor for a setting with live bytes of heap surviving:
// the setting itself unless it is Auto.
func resolve(setting, live, maxmemory, limit int64) int64 {
	if setting != Auto {
		return setting
	}
	return live + AutoBase(maxmemory, limit)
}

// MemoryLimit returns the memory the process may use: the smallest of the
// machine's RAM, a cgroup memory limit (Linux) and GOMEMLIMIT when set, or 0
// when none is known. It reads the system each time it is called.
func MemoryLimit() int64 {
	return smallestLimit(systemMemory(), cgroupLimit(os.DirFS("/")), debug.SetMemoryLimit(-1))
}

// smallestLimit returns the smallest of limits that is set: above 0 and
// below math.MaxInt64 (the value of an unset GOMEMLIMIT). It returns 0 when
// none is.
func smallestLimit(limits ...int64) int64 {
	var least int64
	for _, l := range limits {
		if l > 0 && l < math.MaxInt64 && (least == 0 || l < least) {
			least = l
		}
	}
	return least
}

// cgroupLimit returns the smallest cgroup memory limit on the path of the
// process's cgroup (v2 memory.max, v1 memory.limit_in_bytes) in fsys, a file
// system rooted at "/", or 0 when there is none. Files that are missing or
// unreadable are skipped, so a cgroup path from the host that is not mounted
// in a container falls back to the container's own root.
func cgroupLimit(fsys fs.FS) int64 {
	data, err := fs.ReadFile(fsys, "proc/self/cgroup")
	if err != nil {
		return 0
	}
	var least int64
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		// Each line is "hierarchy-id:controllers:path".
		fields := strings.SplitN(sc.Text(), ":", 3)
		if len(fields) != 3 {
			continue
		}
		var dir, file string
		switch {
		case fields[0] == "0" && fields[1] == "":
			dir, file = "sys/fs/cgroup", "memory.max"
		case containsController(fields[1], "memory"):
			dir, file = "sys/fs/cgroup/memory", "memory.limit_in_bytes"
		default:
			continue
		}
		for p := path.Clean("/" + strings.TrimSpace(fields[2])); ; p = path.Dir(p) {
			if l := readLimit(fsys, path.Join(dir, p, file)); l > 0 && (least == 0 || l < least) {
				least = l
			}
			if p == "/" {
				break
			}
		}
	}
	return least
}

// containsController reports whether the comma-separated list has name.
func containsController(list, name string) bool {
	for c := range strings.SplitSeq(list, ",") {
		if c == name {
			return true
		}
	}
	return false
}

// readLimit returns the byte limit in the named cgroup file, or 0 when the
// file is missing, says "max" or holds a value that means no limit.
func readLimit(fsys fs.FS, name string) int64 {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || n <= 0 || n >= unlimitedV1 {
		return 0
	}
	return n
}
