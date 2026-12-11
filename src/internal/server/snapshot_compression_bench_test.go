// Benchmarks of saving and loading a snapshot with and without
// rdbcompression:
//
//	go test ./src/internal/server -run '^$' -bench BenchmarkSnapshot -benchtime 5x
package server

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

// benchKeys is the number of keys in the benchmark data set, about 100 MB of
// values.
const benchKeys = 100_000

// benchWords is the vocabulary of the free text in the benchmark values.
var benchWords = strings.Fields(`account active address amount api archive billing browser cache cart
	catalog checkout client country created currency customer dashboard default delivery device
	discount email enabled error event expired feature filter group history image index invoice
	item language limit location login message mobile monthly network notification offer order
	owner password payment pending plan premium price product profile project quantity region
	report request result review role search session settings shipping status stock storage
	subscription support system tag team theme timestamp token total tracking trial update upload
	usage user value variant version view visitor warehouse weekly`)

// benchValue returns a JSON document of about 1 KB: fixed field names around
// ids, hashes, numbers and free text that differ from key to key.
func benchValue(rng *rand.Rand, id int) []byte {
	words := func(n int) string {
		w := make([]string, n)
		for i := range w {
			w[i] = benchWords[rng.IntN(len(benchWords))]
		}
		return strings.Join(w, " ")
	}
	b := fmt.Appendf(nil, `{"id":%d,"uuid":"%016x%016x","email":"user%d@example.com","name":"%s",`+
		`"active":%t,"score":%d.%02d,"created_at":"2026-%02d-%02dT%02d:%02d:%02dZ","session":"%016x%016x%016x",`+
		`"preferences":{"language":"en","theme":"%s","notifications":%t},"orders":[`,
		id, rng.Uint64(), rng.Uint64(), id, words(2), rng.IntN(2) == 0, rng.IntN(1000), rng.IntN(100),
		1+rng.IntN(12), 1+rng.IntN(28), rng.IntN(24), rng.IntN(60), rng.IntN(60),
		rng.Uint64(), rng.Uint64(), rng.Uint64(), words(1), rng.IntN(2) == 0)
	for i := range 4 {
		if i > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, `{"order_id":%d,"total":%d.%02d,"currency":"EUR","status":"%s"}`,
			rng.IntN(1e9), rng.IntN(500), rng.IntN(100), words(1))
	}
	b = fmt.Appendf(b, `],"description":"`)
	for len(b) < 1020 {
		b = append(b, words(1)...)
		b = append(b, ' ')
	}
	return append(b, `"}`...)
}

// benchServer returns a server that never listens, with its files under dir.
func benchServer(dir string, compress bool) *Server {
	cfg := config.Default()
	cfg.Dir = dir
	cfg.Save = nil
	cfg.RDBCompression.Store(compress)
	return New(cfg, nil)
}

// benchDataSet returns a server holding benchKeys JSON values.
func benchDataSet(b *testing.B, compress bool) *Server {
	b.Helper()
	s := benchServer(b.TempDir(), compress)
	rng := rand.New(rand.NewPCG(1, 2))
	s.keyspace.LockAll(true)
	defer s.keyspace.UnlockAll(true)
	for i := range benchKeys {
		s.loadKey(0, fmt.Sprintf("user:%d", i), benchValue(rng, i), 0)
	}
	return s
}

// BenchmarkSnapshot_Save measures SAVE to a file, fsync included.
func BenchmarkSnapshot_Save(b *testing.B) {
	for _, compress := range []bool{false, true} {
		b.Run(fmt.Sprintf("compression=%t", compress), func(b *testing.B) {
			s := benchDataSet(b, compress)
			for b.Loop() {
				if err := s.saveSync(); err != nil {
					b.Fatal(err)
				}
			}
			st, err := os.Stat(s.snapshotPath())
			if err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(st.Size())/1e6, "file-MB")
		})
	}
}

// BenchmarkSnapshot_Load measures startup loading of the saved file into an
// empty server.
func BenchmarkSnapshot_Load(b *testing.B) {
	for _, compress := range []bool{false, true} {
		b.Run(fmt.Sprintf("compression=%t", compress), func(b *testing.B) {
			s := benchDataSet(b, compress)
			if err := s.saveSync(); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				b.StopTimer()
				empty := benchServer(s.cfg.Dir, false)
				b.StartTimer()
				if err := empty.loadData(); err != nil {
					b.Fatal(err)
				}
				if n := empty.keyspace.DBSize(0); n != benchKeys {
					b.Fatalf("loaded %d keys, want %d", n, benchKeys)
				}
			}
		})
	}
}
