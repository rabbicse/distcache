// Value payloads: what the bytes of a -d sized value look like. The default
// repeats "x" like redis-benchmark; json and random exist to measure value
// compression, which turns "xxx..." into almost nothing and leaves random
// bytes alone, while JSON-like text sits in between like real cached data.
//
// With compression on the server (value-compression yes, or the set-compress
// test, which sends SET ... COMPRESS), compare for example:
//
//	distcache-bench -t set,get -d 4096 -payload json -r 100000
//	distcache-bench -t set-compress,get -d 4096 -payload json -r 100000

package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

// payloadKinds are the accepted -payload values.
var payloadKinds = []string{"x", "json", "random"}

// payload returns a value of n bytes of the given kind.
func payload(kind string, n int) (string, error) {
	n = max(n, 0)
	switch kind {
	case "", "x":
		return strings.Repeat("x", n), nil
	case "json":
		var b strings.Builder
		for i := 0; b.Len() < n; i++ {
			fmt.Fprintf(&b, `{"id":%d,"user":"user-%d","email":"user%d@example.com","active":%t,"score":%d,"tags":["alpha","beta"]},`,
				i, i, i*7, i%3 == 0, i*37%1000)
		}
		return b.String()[:n], nil
	case "random":
		r := rand.New(rand.NewPCG(uint64(n), 42))
		b := make([]byte, n)
		for i := range b {
			// Printable bytes, so the value is safe to inspect; still
			// incompressible enough that no compressor saves an eighth.
			b[i] = byte(33 + r.IntN(94))
		}
		return string(b), nil
	}
	return "", fmt.Errorf("unknown -payload %q (one of %s)", kind, strings.Join(payloadKinds, ", "))
}
