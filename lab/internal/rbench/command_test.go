// Tests of the "load kv" wrapper against fake RESP servers, with a shell
// command standing in for redis-benchmark. No Docker is needed.
package rbench_test

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/rabbicse/distcache/lab/internal/labtest"
	"github.com/rabbicse/distcache/lab/internal/loadproto"
	"github.com/rabbicse/distcache/lab/internal/rbench"
)

// fakeCSV is what the stand-in for redis-benchmark prints.
const fakeCSV = `"test","rps","avg_latency_ms","min_latency_ms","p50_latency_ms","p95_latency_ms","p99_latency_ms","max_latency_ms"
"SET","1000.00","0.400","0.100","0.383","0.700","0.951","2.000"
`

// replPair starts a primary at offset 300 and a replica gaining 100 per
// INFO replication.
func replPair(t *testing.T) (primary, replica *labtest.RESPServer) {
	t.Helper()
	primary = labtest.NewRESPServer(t, func([]string) string {
		return labtest.Bulk("# Replication\r\nmaster_repl_offset:300\r\n")
	})
	var mu sync.Mutex
	off := 0
	replica = labtest.NewRESPServer(t, func([]string) string {
		mu.Lock()
		defer mu.Unlock()
		off += 100
		return labtest.Bulk("# Replication\r\nslave_repl_offset:" + strconv.Itoa(off) + "\r\n")
	})
	return primary, replica
}

func TestCommand_PassesCSVThenCatchUp(t *testing.T) {
	primary, replica := replPair(t)
	var out, errOut bytes.Buffer
	args := rbench.WrapArgs(primary.Addr, []string{replica.Addr}, []string{"sh", "-c", "printf '%s' '" + fakeCSV + "'"})
	if !slices.Equal(args[:3], []string{"distcache-lab", "load", "kv"}) {
		t.Fatalf("WrapArgs = %q", args)
	}
	if code := rbench.Command(args[3:], &out, &errOut); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, errOut.String())
	}
	var msgs []loadproto.Message
	csv, err := rbench.SplitOutput(out.String(), func(m loadproto.Message) error {
		msgs = append(msgs, m)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := rbench.ParseCSV(strings.NewReader(csv))
	if err != nil || len(rows) != 1 || rows[0].Test != "SET" {
		t.Fatalf("rows %+v, %v from %q", rows, err, csv)
	}
	if len(msgs) != 1 || msgs[0].Phase != loadproto.PhaseCatchUp || msgs[0].CatchUpMs <= 0 {
		t.Fatalf("messages %+v, want one catch-up result", msgs)
	}
	if n := len(replica.Commands()); n != 3 {
		t.Errorf("replica read %d times, want 3", n)
	}
}

func TestCommand_BenchFails(t *testing.T) {
	primary, replica := replPair(t)
	var out, errOut bytes.Buffer
	args := rbench.WrapArgs(primary.Addr, []string{replica.Addr}, []string{"sh", "-c", "exit 3"})
	if code := rbench.Command(args[3:], &out, &errOut); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if len(replica.Commands()) != 0 {
		t.Error("the catch-up was measured after a failed benchmark")
	}
}

func TestCommand_BadArgs(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := rbench.Command([]string{"--primary", "p:1"}, &out, &errOut); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
}
