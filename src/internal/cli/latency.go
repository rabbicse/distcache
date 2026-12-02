// --latency, --latency-history, --latency-dist (PING round trips sampled
// every 10 ms) and --intrinsic-latency (the machine's own scheduling
// latency, no server involved).

package cli

import (
	"fmt"
	"math"
	"time"
)

// latencySampleRate is the pause between two PINGs.
const latencySampleRate = 10 * time.Millisecond

// latencyStats accumulates round trips over one reporting period.
type latencyStats struct {
	min, max, total, count int64
}

// add records one sample.
func (s *latencyStats) add(v int64) {
	if s.count == 0 || v < s.min {
		s.min = v
	}
	if v > s.max {
		s.max = v
	}
	s.total += v
	s.count++
}

// avg returns the mean sample.
func (s *latencyStats) avg() float64 { return ratio(s.total, s.count) }

// ping measures one PING round trip.
func (c *CLI) ping() (time.Duration, error) {
	start := time.Now()
	v, err := c.conn.Do("PING")
	if err != nil {
		return 0, err
	}
	if v.Type == '-' {
		return 0, fmt.Errorf("%s", v.Str)
	}
	return time.Since(start), nil
}

// latency runs --latency and its variants.
func (c *CLI) latency() int {
	if c.opts.LatencyDist {
		return c.latencyDist()
	}
	out := c.env.Stdout
	tty := c.opts.Output == OutputStandard
	period := c.opts.Interval
	if period == 0 {
		period = time.Second
		if c.opts.LatencyHistory {
			period = 15 * time.Second
		}
	}
	var st latencyStats
	periodStart := time.Now()
	for {
		d, err := c.ping()
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "\nI/O error: %s\n", describeNetError(err))
			return 1
		}
		st.add(d.Milliseconds())
		switch {
		case tty:
			_, _ = fmt.Fprintf(out, "\x1b[0G\x1b[2Kmin: %d, max: %d, avg: %.2f (%d samples)", st.min, st.max, st.avg(), st.count)
		case c.opts.LatencyHistory:
			c.writeLatencyLine(st)
		}
		if elapsed := time.Since(periodStart); elapsed > period {
			if !c.opts.LatencyHistory {
				if !tty {
					// Without a terminal the result of one period is the
					// answer; redis-cli prints it once and exits.
					c.writeLatencyLine(st)
					return 0
				}
			} else {
				_, _ = fmt.Fprintf(out, " -- %.2f seconds range\n", elapsed.Seconds())
				st = latencyStats{}
				periodStart = time.Now()
			}
		}
		time.Sleep(latencySampleRate)
	}
}

// writeLatencyLine prints the figures in the non-terminal format of the
// output mode.
func (c *CLI) writeLatencyLine(st latencyStats) {
	switch c.opts.Output {
	case OutputCSV:
		_, _ = fmt.Fprintf(c.env.Stdout, "%d,%d,%.2f,%d\n", st.min, st.max, st.avg(), st.count)
	case OutputJSON, OutputQuotedJSON:
		_, _ = fmt.Fprintf(c.env.Stdout, "{\"min\": %d, \"max\": %d, \"avg\": %.2f, \"count\": %d}\n", st.min, st.max, st.avg(), st.count)
	default:
		_, _ = fmt.Fprintf(c.env.Stdout, "%d %d %.2f %d\n", st.min, st.max, st.avg(), st.count)
	}
}

// distBucket is one column of the --latency-dist spectrum.
type distBucket struct {
	upTo time.Duration // inclusive upper bound; 0 for the last bucket
	char byte
}

// distBuckets are the spectrum's columns: sub-millisecond, 1-9 ms,
// 10-50 ms, 100-500 ms, then seconds.
var distBuckets = func() []distBucket {
	var b []distBucket
	add := func(d time.Duration, c byte) { b = append(b, distBucket{d, c}) }
	add(10*time.Microsecond, '.')
	add(125*time.Microsecond, '-')
	add(250*time.Microsecond, '*')
	add(500*time.Microsecond, '#')
	for i := 1; i <= 9; i++ {
		add(time.Duration(i)*time.Millisecond, byte('0'+i))
	}
	for i, c := range "ABCDE" {
		add(time.Duration(i+1)*10*time.Millisecond, byte(c))
	}
	for i, c := range "FGHIJ" {
		add(time.Duration(i+1)*100*time.Millisecond, byte(c))
	}
	for i, s := range []int{1, 2, 4, 8, 16, 30, 60} {
		add(time.Duration(s)*time.Second, "KLMNOPQ"[i])
	}
	add(0, '?')
	return b
}()

// distPalette is the 256-colour ramp from no samples to all samples.
var distPalette = []int{0, 233, 234, 235, 237, 239, 241, 243, 245, 247, 144, 143, 142, 184, 226, 214, 208, 202, 196}

// latencyDist runs --latency-dist: a legend, then one coloured spectrum
// line per interval.
func (c *CLI) latencyDist() int {
	out := c.env.Stdout
	period := c.opts.Interval
	if period == 0 {
		period = time.Second
	}
	_, _ = fmt.Fprint(out, "---------------------------------------------\n"+
		". - * #          .01 .125 .25 .5 milliseconds\n"+
		"1,2,3,...,9      from 1 to 9     milliseconds\n"+
		"A,B,C,D,E        10,20,30,40,50  milliseconds\n"+
		"F,G,H,I,J        .1,.2,.3,.4,.5       seconds\n"+
		"K,L,M,N,O,P,Q,?  1,2,4,8,16,30,60,>60 seconds\n"+
		"From 0 to 100%: ")
	for _, col := range distPalette {
		_, _ = fmt.Fprintf(out, "\x1b[48;5;%dm ", col)
	}
	_, _ = fmt.Fprint(out, "\x1b[0m\n---------------------------------------------\n")
	counts := make([]int64, len(distBuckets))
	var total int64
	periodStart := time.Now()
	for {
		d, err := c.ping()
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "\nI/O error: %s\n", describeNetError(err))
			return 1
		}
		i := 0
		for i < len(distBuckets)-1 && d > distBuckets[i].upTo {
			i++
		}
		counts[i]++
		total++
		if time.Since(periodStart) > period {
			_, _ = fmt.Fprint(out, "\x1b[38;5;0m")
			for j, b := range distBuckets {
				_, _ = fmt.Fprintf(out, "\x1b[48;5;%dm%c", distColor(counts[j], total), b.char)
				counts[j] = 0
			}
			_, _ = fmt.Fprint(out, "\x1b[0m\n")
			total = 0
			periodStart = time.Now()
		}
		time.Sleep(latencySampleRate)
	}
}

// distColor maps a bucket's share of the samples to a palette colour; any
// non-empty bucket is at least the first step above black.
func distColor(count, total int64) int {
	if count == 0 || total == 0 {
		return distPalette[0]
	}
	idx := int(math.Round(float64(count) / float64(total) * float64(len(distPalette)-1)))
	return distPalette[max(idx, 1)]
}

// intrinsicLatency runs --intrinsic-latency: a tight loop that measures
// how long the process goes without running, reporting each new maximum.
func (c *CLI) intrinsicLatency(test time.Duration) int {
	out := c.env.Stdout
	var maxLatency, runs int64
	start := time.Now()
	prev := start
	for {
		now := time.Now()
		if lat := now.Sub(prev).Microseconds(); lat > maxLatency {
			maxLatency = lat
			_, _ = fmt.Fprintf(out, "Max latency so far: %d microseconds.\n", maxLatency)
		}
		runs++
		prev = now
		if now.Sub(start) >= test {
			break
		}
	}
	elapsedMicros := float64(time.Since(start).Microseconds())
	avg := elapsedMicros / float64(runs)
	_, _ = fmt.Fprintf(out, "\n%d total runs (avg latency: %.4f microseconds / %.2f nanoseconds per run).\n", runs, avg, avg*1000)
	_, _ = fmt.Fprintf(out, "Worst run took %.0fx longer than the average latency.\n", float64(maxLatency)/avg)
	return 0
}
