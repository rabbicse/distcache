// Microbenchmarks that mirror the two pipelined loads of distcache-bench on
// which commands, not the network, decide the result: HSET on many keys and
// SADD on one key. They dispatch an already parsed command, so parsing and
// socket writes are not measured.
package server_test

import (
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// loadKeys is the size of the key and member space of both loads.
const loadKeys = 100_000

// shuffled returns the next index of a fixed pseudo-random walk over
// [0, loadKeys).
func shuffled(i int) int { return int(uint32(i)*2654435761>>7) % loadKeys }

// BenchmarkLoadHSet is HSET myhash:key:N element:key:N with N random out of
// 100,000, as `distcache-bench -t hset -r 100000 -spread` sends: every hash
// holds one field, and after the preload every command updates it.
func BenchmarkLoadHSet(b *testing.B) {
	s, _ := testutil.StartServer(b, nil)
	keys := make([][]byte, loadKeys)
	fields := make([][]byte, loadKeys)
	for i := range keys {
		keys[i] = []byte("myhash:key:" + strconv.Itoa(i))
		fields[i] = []byte("element:key:" + strconv.Itoa(i))
	}
	argv := [][]byte{[]byte("HSET"), nil, nil, []byte("xxx")}
	run := s.DispatchFunc(argv)
	for i := range keys {
		argv[1], argv[2] = keys[i], fields[i]
		run()
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		n := shuffled(i)
		argv[1], argv[2] = keys[n], fields[n]
		run()
	}
}

// BenchmarkLoadSAdd is SADD myset element:N with N random out of 100,000:
// one large set, in which every member is already present after the preload.
func BenchmarkLoadSAdd(b *testing.B) {
	s, _ := testutil.StartServer(b, nil)
	members := make([][]byte, loadKeys)
	for i := range members {
		members[i] = []byte("element:" + strconv.Itoa(i))
	}
	argv := [][]byte{[]byte("SADD"), []byte("myset"), nil}
	run := s.DispatchFunc(argv)
	for _, m := range members {
		argv[2] = m
		run()
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		argv[2] = members[shuffled(i)]
		run()
	}
}

// BenchmarkProcessCommandHSet updates one field of one hash, so everything is
// in cache and only the command's own work shows.
func BenchmarkProcessCommandHSet(b *testing.B) {
	s, _ := testutil.StartServer(b, nil)
	run := s.DispatchFunc([][]byte{[]byte("HSET"), []byte("myhash:key:42"), []byte("element:key:42"), []byte("xxx")})
	run()
	b.ReportAllocs()
	for b.Loop() {
		run()
	}
}

// BenchmarkProcessCommandHSetNewKey creates a one-field hash and deletes it
// again: the allocations of HSET on a key that does not exist yet.
func BenchmarkProcessCommandHSetNewKey(b *testing.B) {
	s, _ := testutil.StartServer(b, nil)
	hset := s.DispatchFunc([][]byte{[]byte("HSET"), []byte("myhash:key:42"), []byte("element:key:42"), []byte("xxx")})
	del := s.DispatchFunc([][]byte{[]byte("DEL"), []byte("myhash:key:42")})
	b.ReportAllocs()
	for b.Loop() {
		hset()
		del()
	}
}

// BenchmarkProcessCommandSAdd is BenchmarkProcessCommandHSet for SADD of a
// member the set already has.
func BenchmarkProcessCommandSAdd(b *testing.B) {
	s, _ := testutil.StartServer(b, nil)
	run := s.DispatchFunc([][]byte{[]byte("SADD"), []byte("myset"), []byte("element:42")})
	run()
	b.ReportAllocs()
	for b.Loop() {
		run()
	}
}

// BenchmarkLoadSAddNew adds a member the set does not have yet, the other
// half of the one-key SADD load (it draws from a million members). The set is
// deleted every 100,000 additions so that its size stays bounded.
func BenchmarkLoadSAddNew(b *testing.B) {
	s, _ := testutil.StartServer(b, nil)
	members := make([][]byte, loadKeys)
	for i := range members {
		members[i] = []byte("element:" + strconv.Itoa(i))
	}
	argv := [][]byte{[]byte("SADD"), []byte("myset"), nil}
	run := s.DispatchFunc(argv)
	del := s.DispatchFunc([][]byte{[]byte("DEL"), []byte("myset")})
	b.ReportAllocs()
	n := 0
	for b.Loop() {
		if n == loadKeys {
			b.StopTimer()
			del()
			n = 0
			b.StartTimer()
		}
		argv[2] = members[n]
		n++
		run()
	}
}
