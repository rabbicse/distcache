// Differential test for sorted sets big enough to span several levels of the
// set's tree: random but reproducible writes and queries, compared with
// Redis 8.4 when a redis-server is available.
package server_test

import (
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// largeZSetSteps returns seeded random sorted-set commands. The set "big"
// grows to tens of thousands of members with many tied scores, then shrinks
// through removals and pops; "lex" holds members with one score for the lex
// commands. Every reply is deterministic in Redis, so all are compared.
func largeZSetSteps(seed uint64) []testutil.Step {
	rnd := rand.New(rand.NewPCG(seed, 1))
	member := func() string { return "m" + strconv.Itoa(rnd.IntN(60_000)) }
	score := func() string {
		if rnd.IntN(20) == 0 {
			return strconv.FormatFloat(rnd.Float64()*1000-500, 'g', -1, 64)
		}
		return strconv.Itoa(rnd.IntN(2000) - 1000)
	}
	bound := func() string {
		switch rnd.IntN(8) {
		case 0:
			return "-inf"
		case 1:
			return "+inf"
		case 2:
			return "(" + strconv.Itoa(rnd.IntN(2000)-1000)
		}
		return strconv.Itoa(rnd.IntN(2000) - 1000)
	}
	lexBound := func() string {
		switch rnd.IntN(6) {
		case 0:
			return "-"
		case 1:
			return "+"
		case 2:
			return "(l" + strconv.Itoa(rnd.IntN(9000))
		}
		return "[l" + strconv.Itoa(rnd.IntN(9000))
	}
	var steps []testutil.Step
	add := func(cmd ...string) { steps = append(steps, testutil.Step{Cmd: cmd}) }
	for i := 0; i < 3000; i += 3 {
		cmd := []string{"ZADD", "lex"}
		for j := i; j < i+3; j++ {
			cmd = append(cmd, "0", "l"+strconv.Itoa(j*3))
		}
		add(cmd...)
	}
	for phase, ops := range []int{1500, 1500, 2500} {
		for range ops {
			switch op := rnd.IntN(20); {
			case op < 6 && phase < 2:
				cmd := []string{"ZADD", "big"}
				for range 1 + rnd.IntN(40) {
					cmd = append(cmd, score(), member())
				}
				add(cmd...)
			case op < 6:
				add("ZREM", "big", member(), member(), member())
			case op == 6:
				flags := [][]string{{"NX"}, {"XX"}, {"GT"}, {"LT"}, {"CH"}, {"XX", "CH"}, {"GT", "CH"}, {"INCR"}}[rnd.IntN(8)]
				add(append(append([]string{"ZADD", "big"}, flags...), score(), member())...)
			case op == 7:
				add("ZINCRBY", "big", score(), member())
			case op == 8:
				add("ZRANK", "big", member(), "WITHSCORE")
			case op == 9:
				add("ZREVRANK", "big", member())
			case op == 10:
				add("ZSCORE", "big", member())
			case op == 11:
				start := rnd.IntN(70_000) - 5000
				add("ZRANGE", "big", strconv.Itoa(start), strconv.Itoa(start+rnd.IntN(30)), "WITHSCORES")
			case op == 12:
				add("ZRANGE", "big", bound(), bound(), "BYSCORE", "LIMIT", strconv.Itoa(rnd.IntN(50)), strconv.Itoa(rnd.IntN(20)))
			case op == 13:
				add("ZRANGE", "big", bound(), bound(), "BYSCORE", "REV", "LIMIT", strconv.Itoa(rnd.IntN(50)), strconv.Itoa(rnd.IntN(20)), "WITHSCORES")
			case op == 14:
				add("ZCOUNT", "big", bound(), bound())
			case op == 15:
				add("ZLEXCOUNT", "lex", lexBound(), lexBound())
			case op == 16:
				add("ZRANGE", "lex", lexBound(), lexBound(), "BYLEX", "LIMIT", strconv.Itoa(rnd.IntN(20)), strconv.Itoa(rnd.IntN(20)))
			case op == 17 && phase == 2:
				if rnd.IntN(2) == 0 {
					add("ZPOPMIN", "big", strconv.Itoa(rnd.IntN(30)))
				} else {
					add("ZPOPMAX", "big", strconv.Itoa(rnd.IntN(30)))
				}
			case op == 18 && phase == 2:
				start := rnd.IntN(20_000)
				add("ZREMRANGEBYRANK", "big", strconv.Itoa(start), strconv.Itoa(start+rnd.IntN(200)))
			case op == 19 && phase == 2:
				lo := rnd.IntN(2000) - 1000
				add("ZREMRANGEBYSCORE", "big", strconv.Itoa(lo), strconv.Itoa(lo+rnd.IntN(5)))
			default:
				add("ZCARD", "big")
			}
		}
		add("ZCARD", "big")
		add("ZRANGE", "big", "0", "100", "WITHSCORES")
		add("ZRANGE", "big", "-100", "-1", "WITHSCORES")
	}
	return steps
}

// TestZSetLargeDifferential compares large sorted sets with Redis.
func TestZSetLargeDifferential(t *testing.T) {
	testutil.Differential(t, largeZSetSteps(42), testutil.KnownDivergences)
}
