// --bigkeys, --memkeys and --keystats: walk the keyspace with SCAN,
// measure every key (element count or MEMORY USAGE) with pipelined
// requests, and print redis-cli's progress lines and summaries.

package cli

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// keyType describes how one data type is measured and named.
type keyType struct {
	name    string // as TYPE reports it
	sizeCmd string // element count command
	unit    string // what the count counts
}

// keyTypes lists the data types in the order redis-cli prints them.
var keyTypes = []keyType{
	{"list", "LLEN", "items"},
	{"hash", "HLEN", "fields"},
	{"stream", "XLEN", "entries"},
	{"string", "STRLEN", "bytes"},
	{"set", "SCARD", "members"},
	{"zset", "ZCARD", "members"},
}

// keyTypeByName finds a type's description.
func keyTypeByName(name string) (keyType, bool) {
	for _, t := range keyTypes {
		if t.name == name {
			return t, true
		}
	}
	return keyType{}, false
}

// sampledKey is one measured key.
type sampledKey struct {
	name   []byte
	kind   string
	length int64 // element count (STRLEN for strings)
	memory int64 // MEMORY USAGE, when measured
}

// keyWalker scans the keyspace and measures each batch of keys.
type keyWalker struct {
	c        *CLI
	total    int64 // DBSIZE when the walk started
	sampled  int64
	scans    int
	withLen  bool
	withMem  bool
	samples  int
	onSample func(pct float64, k sampledKey)
}

// walk runs SCAN to the end, calling onSample for every key.
func (w *keyWalker) walk(cursor string) error {
	v, err := w.c.conn.Do("DBSIZE")
	if err != nil {
		return err
	}
	w.total = v.Int
	for {
		next, keys, err := w.c.scanPage(cursor)
		if err != nil {
			return err
		}
		pct := 0.0
		if w.total > 0 {
			pct = 100 * float64(w.sampled) / float64(w.total)
		}
		batch, err := w.measure(keys)
		if err != nil {
			return err
		}
		for _, k := range batch {
			w.onSample(pct, k)
		}
		w.sampled += int64(len(keys))
		w.scans++
		if next == "0" {
			return nil
		}
		cursor = next
		if w.c.opts.Interval > 0 && w.scans%100 == 0 {
			time.Sleep(w.c.opts.Interval)
		}
	}
}

// measure pipelines TYPE for the batch, then the size requests.
func (w *keyWalker) measure(keys []resp.Value) ([]sampledKey, error) {
	out := make([]sampledKey, len(keys))
	types, err := w.pipeline(len(keys), func(i int) []string { return []string{"TYPE", string(keys[i].Str)} })
	if err != nil {
		return nil, err
	}
	for i, k := range keys {
		out[i] = sampledKey{name: k.Str, kind: string(types[i].Str)}
	}
	if w.withLen {
		lens, err := w.pipeline(len(keys), func(i int) []string {
			t, ok := keyTypeByName(out[i].kind)
			if !ok {
				return []string{"EXISTS", string(keys[i].Str)}
			}
			return []string{t.sizeCmd, string(keys[i].Str)}
		})
		if err != nil {
			return nil, err
		}
		for i := range out {
			out[i].length = lens[i].Int
		}
	}
	if w.withMem {
		mems, err := w.pipeline(len(keys), func(i int) []string {
			args := []string{"MEMORY", "USAGE", string(keys[i].Str)}
			if w.samples > 0 {
				args = append(args, "SAMPLES", strconv.Itoa(w.samples))
			}
			return args
		})
		if err != nil {
			return nil, err
		}
		for i := range out {
			out[i].memory = mems[i].Int
		}
	}
	return out, nil
}

// pipeline sends n commands built by cmd and reads the n replies.
func (w *keyWalker) pipeline(n int, cmd func(i int) []string) ([]resp.Value, error) {
	conn := w.c.conn
	for i := range n {
		args := cmd(i)
		b := make([][]byte, len(args))
		for j, a := range args {
			b[j] = []byte(a)
		}
		if _, err := conn.Writer().Write(resp.AppendCommand(nil, b...)); err != nil {
			return nil, err
		}
	}
	if err := conn.Writer().Flush(); err != nil {
		return nil, err
	}
	out := make([]resp.Value, n)
	for i := range n {
		v, err := conn.Read()
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// typeStats accumulates the per-type figures.
type typeStats struct {
	count     int64
	totalSize int64 // sum of the measured size (length or memory)
	totalLen  int64 // sum of lengths (keystats)
	totalMem  int64 // sum of memory (keystats)
	biggest   sampledKey
	maxSize   int64
	longest   sampledKey
	maxLen    int64
}

// findBigKeys runs --bigkeys or --memkeys.
func (c *CLI) findBigKeys() int {
	out := c.env.Stdout
	memory := c.opts.MemKeys
	_, _ = fmt.Fprint(out, "\n# Scanning the entire keyspace to find biggest keys as well as\n"+
		"# average sizes per key type.  You can use -i 0.1 to sleep 0.1 sec\n"+
		"# per 100 SCAN commands (not usually needed).\n\n")
	stats := map[string]*typeStats{}
	for _, t := range keyTypes {
		stats[t.name] = &typeStats{}
	}
	var keyBytes int64
	w := &keyWalker{c: c, withLen: !memory, withMem: memory, samples: c.opts.MemKeysSamples}
	w.onSample = func(pct float64, k sampledKey) {
		keyBytes += int64(len(k.name))
		st, ok := stats[k.kind]
		if !ok {
			return
		}
		size, unit := k.length, unitFor(k.kind, memory)
		if memory {
			size = k.memory
		}
		st.count++
		st.totalSize += size
		if size > st.maxSize {
			st.maxSize, st.biggest = size, k
			_, _ = fmt.Fprintf(out, "[%05.2f%%] Biggest %-6s found so far %s with %d %s\n", pct, k.kind, Repr(k.name), size, unit)
		}
	}
	if err := w.walk("0"); err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
		return 1
	}
	_, _ = fmt.Fprint(out, "\n-------- summary -------\n\n")
	_, _ = fmt.Fprintf(out, "Sampled %d keys in the keyspace!\n", w.sampled)
	_, _ = fmt.Fprintf(out, "Total key length in bytes is %d (avg len %.2f)\n\n", keyBytes, ratio(keyBytes, w.sampled))
	for _, t := range keyTypes {
		if st := stats[t.name]; st.maxSize > 0 {
			_, _ = fmt.Fprintf(out, "Biggest %6s found %s has %d %s\n", t.name, Repr(st.biggest.name), st.maxSize, unitFor(t.name, memory))
		}
	}
	_, _ = fmt.Fprintln(out)
	for _, t := range keyTypes {
		st := stats[t.name]
		_, _ = fmt.Fprintf(out, "%d %ss with %d %s (%05.2f%% of keys, avg size %.2f)\n",
			st.count, t.name, st.totalSize, unitFor(t.name, memory), 100*ratio(st.count, w.sampled), ratio(st.totalSize, st.count))
	}
	return 0
}

// unitFor names what a type's size counts.
func unitFor(kind string, memory bool) string {
	if memory {
		return "bytes"
	}
	t, _ := keyTypeByName(kind)
	return t.unit
}

// ratio divides, returning 0 for a zero denominator.
func ratio(a, b int64) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

// keyStats runs --keystats: memory and length per key, the largest keys,
// size distributions and a per-type table.
func (c *CLI) keyStats() int {
	out := c.env.Stdout
	_, _ = fmt.Fprint(out, "\n# Scanning the entire keyspace to find the biggest keys and distribution information.\n"+
		"# Use -i 0.1 to sleep 0.1 sec per 100 SCAN commands (not usually needed).\n"+
		"# Use --cursor <n> to start the scan at the cursor <n> (usually after a Ctrl-C).\n"+
		"# Use --top <n> to display <n> top key sizes (default is 10).\n"+
		"# Ctrl-C to stop the scan.\n\n")
	stats := map[string]*typeStats{}
	for _, t := range keyTypes {
		stats[t.name] = &typeStats{}
	}
	var all []sampledKey
	w := &keyWalker{c: c, withLen: true, withMem: true, samples: c.opts.MemKeysSamples}
	w.onSample = func(_ float64, k sampledKey) {
		all = append(all, k)
		st, ok := stats[k.kind]
		if !ok {
			return
		}
		st.count++
		st.totalLen += k.length
		st.totalMem += k.memory
		if k.memory > st.maxSize {
			st.maxSize, st.biggest = k.memory, k
		}
		if k.length > st.maxLen {
			st.maxLen, st.longest = k.length, k
		}
	}
	if err := w.walk(strconv.FormatUint(c.opts.Cursor, 10)); err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
		return 1
	}
	var totalMem, totalKeyLen int64
	sizes := make([]int64, len(all))
	nameLens := make([]int64, len(all))
	for i, k := range all {
		totalMem += k.memory
		totalKeyLen += int64(len(k.name))
		sizes[i], nameLens[i] = k.memory, int64(len(k.name))
	}
	_, _ = fmt.Fprintf(out, "%.2f%% keys scanned\n", 100.0)
	_, _ = fmt.Fprintf(out, "Keys sampled: %d\n", len(all))
	_, _ = fmt.Fprintf(out, "Keys size:    %s\n\n", bytesToHuman(totalMem))

	top := append([]sampledKey(nil), all...)
	sort.SliceStable(top, func(i, j int) bool { return top[i].memory > top[j].memory })
	if len(top) > c.opts.Top {
		top = top[:c.opts.Top]
	}
	_, _ = fmt.Fprintf(out, "--- Top %d key sizes ---\n", c.opts.Top)
	for i, k := range top {
		_, _ = fmt.Fprintf(out, "%3d %8s %-10s %s\n", i+1, bytesToHuman(k.memory), k.kind, Repr(k.name))
	}
	_, _ = fmt.Fprint(out, "\n--- Top size per type ---\n")
	for _, t := range keyTypes {
		if st := stats[t.name]; st.count > 0 {
			_, _ = fmt.Fprintf(out, "%-10s %s is %s\n", t.name, st.biggest.name, bytesToHuman(st.maxSize))
		}
	}
	_, _ = fmt.Fprint(out, "\n--- Top length and cardinality per type ---\n")
	for _, t := range keyTypes {
		if st := stats[t.name]; st.count > 0 {
			if t.name == "string" {
				_, _ = fmt.Fprintf(out, "%-10s %s has %s\n", t.name, st.longest.name, bytesToHuman(st.maxLen))
			} else {
				_, _ = fmt.Fprintf(out, "%-10s %s has %d %s\n", t.name, st.longest.name, st.maxLen, t.unit)
			}
		}
	}

	_, _ = fmt.Fprint(out, "\nKey size Percentile Total keys\n-------- ---------- -----------\n")
	writePercentiles(out, sizes, 8)
	mean, stddev := meanStdDev(sizes)
	_, _ = fmt.Fprintf(out, "Note: 0.01%% size precision, Mean: %s, StdDeviation: %s\n", bytesToHuman(int64(mean)), bytesToHuman(int64(stddev)))

	_, _ = fmt.Fprint(out, "\nKey name length Percentile Total keys\n--------------- ---------- -----------\n")
	writePercentiles(out, nameLens, 15)
	_, _ = fmt.Fprintf(out, "Total key length is %s (%s avg)\n", bytesToHuman(totalKeyLen), bytesToHuman(int64(ratio(totalKeyLen, int64(len(all))))))

	_, _ = fmt.Fprint(out, "\nType        Total keys  Keys % Tot size Avg size  Total length/card Avg ln/card\n"+
		"--------- ------------ ------- -------- -------- ------------------ -----------\n")
	for _, t := range keyTypes {
		st := stats[t.name]
		if st.count == 0 {
			continue
		}
		length, avgLen := fmt.Sprintf("%d %s", st.totalLen, t.unit), fmt.Sprintf("%.2f", ratio(st.totalLen, st.count))
		if t.name == "string" {
			length, avgLen = bytesToHuman(st.totalLen), bytesToHuman(int64(ratio(st.totalLen, st.count)))
		}
		_, _ = fmt.Fprintf(out, "%-9s %12d %6.2f%% %8s %8s %18s %11s\n", t.name, st.count, 100*ratio(st.count, int64(len(all))),
			bytesToHuman(st.totalMem), bytesToHuman(int64(ratio(st.totalMem, st.count))), length, avgLen)
	}
	return 0
}

// writePercentiles prints a distribution as rows of value, percentile and
// keys at or below the value. Rows are taken at the 0, 50, 75, 87.5 ...
// percentiles (halving the remainder each time), skipping repeated values;
// the maximum is printed at 100%.
func writePercentiles(w io.Writer, values []int64, width int) {
	if len(values) == 0 {
		return
	}
	sorted := append([]int64(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	n := len(sorted)
	maxValue := sorted[n-1]
	atOrBelow := func(v int64) int { return sort.Search(n, func(i int) bool { return sorted[i] > v }) }
	last := int64(-1)
	for p, step := 0.0, 50.0; ; p, step = p+step, step/2 {
		idx := int(math.Ceil(p / 100 * float64(n)))
		if idx > 0 {
			idx--
		}
		v := sorted[min(idx, n-1)]
		if v == maxValue {
			_, _ = fmt.Fprintf(w, "%*s %9.4f%% %11d\n", width, bytesToHuman(v), 100.0, n)
			return
		}
		if v != last {
			_, _ = fmt.Fprintf(w, "%*s %9.4f%% %11d\n", width, bytesToHuman(v), p, atOrBelow(v))
			last = v
		}
		if step < 1e-9 {
			_, _ = fmt.Fprintf(w, "%*s %9.4f%% %11d\n", width, bytesToHuman(maxValue), 100.0, n)
			return
		}
	}
}

// meanStdDev returns the mean and population standard deviation.
func meanStdDev(values []int64) (float64, float64) {
	if len(values) == 0 {
		return 0, 0
	}
	var sum float64
	for _, v := range values {
		sum += float64(v)
	}
	mean := sum / float64(len(values))
	var sq float64
	for _, v := range values {
		d := float64(v) - mean
		sq += d * d
	}
	return mean, math.Sqrt(sq / float64(len(values)))
}

// bytesToHuman formats a byte count as redis-cli does: 512B, 1.28K,
// 870.73K, 1.02M ...
func bytesToHuman(n int64) string {
	units := []string{"K", "M", "G", "T", "P"}
	if n < 1024 {
		return strconv.FormatInt(n, 10) + "B"
	}
	f := float64(n)
	for _, u := range units {
		f /= 1024
		if f < 1024 || u == "P" {
			return strings.TrimSpace(fmt.Sprintf("%.2f%s", f, u))
		}
	}
	return ""
}
