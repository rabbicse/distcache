// Server-level benchmarks of value compression: SET and GET of 1, 4 and 16
// KiB values (JSON-like and random) through the in-process command path,
// with compression off, on with LZ4 and on with DEFLATE. The "stored-ratio"
// metric is original over stored bytes from INFO.
//
//	go test ./src/internal/server -run '^$' -bench 'Compression' -benchmem
package server_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// compressionBenchModes are the server settings compared.
var compressionBenchModes = []struct {
	name string
	set  func(c *config.Config)
}{
	{"off", func(*config.Config) {}},
	{"lz4", func(c *config.Config) {
		_ = c.Set("value-compression", "yes", true)
		_ = c.Set("value-compression-min-size", "0", true)
	}},
	{"deflate", func(c *config.Config) {
		_ = c.Set("value-compression", "yes", true)
		_ = c.Set("value-compression-min-size", "0", true)
		_ = c.Set("value-compression-algorithm", "deflate", true)
	}},
}

// compressionBenchValues are the values written.
func compressionBenchValues() []struct{ name, value string } {
	var out []struct{ name, value string }
	for _, n := range []int{1 << 10, 4 << 10, 16 << 10} {
		out = append(out,
			struct{ name, value string }{fmt.Sprintf("json-%dk", n>>10), jsonValue(n)},
			struct{ name, value string }{fmt.Sprintf("random-%dk", n>>10), randomValue(n, uint64(n))})
	}
	return out
}

// benchCompressionServer starts a server in mode and returns a session on it.
func benchCompressionServer(b *testing.B, set func(c *config.Config)) *server.Session {
	b.Helper()
	s, _ := testutil.StartServer(b, set)
	ss := s.NewSession()
	b.Cleanup(ss.Close)
	return ss
}

func BenchmarkCompressionSet(b *testing.B) {
	for _, mode := range compressionBenchModes {
		for _, v := range compressionBenchValues() {
			b.Run(mode.name+"/"+v.name, func(b *testing.B) {
				ss := benchCompressionServer(b, mode.set)
				b.SetBytes(int64(len(v.value)))
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					if _, err := ss.Exec("SET", "k"+strconv.Itoa(i%1000), v.value); err != nil {
						b.Fatal(err)
					}
				}
				reportStoredRatio(b, ss)
			})
		}
	}
}

func BenchmarkCompressionGet(b *testing.B) {
	for _, mode := range compressionBenchModes {
		for _, v := range compressionBenchValues() {
			b.Run(mode.name+"/"+v.name, func(b *testing.B) {
				ss := benchCompressionServer(b, mode.set)
				for i := range 1000 {
					if _, err := ss.Exec("SET", "k"+strconv.Itoa(i), v.value); err != nil {
						b.Fatal(err)
					}
				}
				b.SetBytes(int64(len(v.value)))
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					if _, err := ss.Exec("GET", "k"+strconv.Itoa(i%1000)); err != nil {
						b.Fatal(err)
					}
				}
				reportStoredRatio(b, ss)
			})
		}
	}
}

// reportStoredRatio reports compressed_bytes_original over
// compressed_bytes_stored, or 1 when nothing is compressed.
func reportStoredRatio(b *testing.B, ss *server.Session) {
	b.Helper()
	v, err := ss.Exec("INFO", "memory")
	if err != nil {
		b.Fatal(err)
	}
	var orig, stored float64
	for _, line := range strings.Split(string(v.Str), "\r\n") {
		if s, ok := strings.CutPrefix(line, "compressed_bytes_original:"); ok {
			orig, _ = strconv.ParseFloat(s, 64)
		}
		if s, ok := strings.CutPrefix(line, "compressed_bytes_stored:"); ok {
			stored, _ = strconv.ParseFloat(s, 64)
		}
	}
	ratio := 1.0
	if stored > 0 {
		ratio = orig / stored
	}
	b.ReportMetric(ratio, "stored-ratio")
}
