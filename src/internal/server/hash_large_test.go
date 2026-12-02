// Differential test for hashes on both sides of the size where a hash
// switches from scanning to an index: random but reproducible commands,
// compared with Redis 8.4 when a redis-server is available.
package server_test

import (
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// hashSteps returns seeded random hash commands on a few keys whose field
// counts wander between a handful and a few hundred. Replies whose order
// Redis does not define are compared sorted.
func hashSteps(seed uint64) []testutil.Step {
	rnd := rand.New(rand.NewPCG(seed, 2))
	key := func() string { return "h" + strconv.Itoa(rnd.IntN(3)) }
	field := func() string { return "f" + strconv.Itoa(rnd.IntN(300)) }
	value := func() string {
		if rnd.IntN(4) == 0 {
			return strconv.Itoa(rnd.IntN(100))
		}
		return "v" + strconv.Itoa(rnd.IntN(1000))
	}
	var steps []testutil.Step
	add := func(cmd ...string) { steps = append(steps, testutil.Step{Cmd: cmd}) }
	addSorted := func(cmd ...string) { steps = append(steps, testutil.Step{Cmd: cmd, Sorted: true}) }
	for phase, ops := range []int{2500, 2500} {
		for range ops {
			switch op := rnd.IntN(16); {
			case op < 4 && phase == 0, op < 2:
				cmd := []string{"HSET", key()}
				for range 1 + rnd.IntN(8) {
					cmd = append(cmd, field(), value())
				}
				add(cmd...)
			case op < 4:
				add("HDEL", key(), field(), field(), field(), field())
			case op == 4:
				add("HGET", key(), field())
			case op == 5:
				add("HMGET", key(), field(), field(), field())
			case op == 6:
				add("HEXISTS", key(), field())
			case op == 7:
				add("HLEN", key())
			case op == 8:
				add("HSTRLEN", key(), field())
			case op == 9:
				add("HSETNX", key(), field(), value())
			case op == 10:
				add("HINCRBY", key(), field(), strconv.Itoa(rnd.IntN(10)))
			case op == 11:
				addSorted("HGETALL", key())
			case op == 12:
				addSorted("HKEYS", key())
			case op == 13:
				// A time long past deletes the field at once; one far ahead
				// gives a TTL whose expiry time is fixed.
				at := "4102444800000"
				if rnd.IntN(3) == 0 {
					at = "1000"
				}
				add("HPEXPIREAT", key(), at, "FIELDS", "2", field(), field())
			case op == 14:
				add("HPEXPIRETIME", key(), "FIELDS", "2", field(), field())
			default:
				add("HPERSIST", key(), "FIELDS", "1", field())
			}
		}
		for k := range 3 {
			add("HLEN", "h"+strconv.Itoa(k))
			addSorted("HGETALL", "h"+strconv.Itoa(k))
		}
	}
	return steps
}

// TestHashLargeDifferential compares hashes of every size with Redis.
func TestHashLargeDifferential(t *testing.T) {
	testutil.Differential(t, hashSteps(11), testutil.KnownDivergences)
}
