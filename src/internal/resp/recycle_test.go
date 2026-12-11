// Tests for Reader.Recycle: handed-back memory is reused for a later request,
// and nothing else is ever overwritten.
package resp

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// pipelineReader returns a reader over the requests in cmds, all buffered.
func pipelineReader(cmds ...[]string) *Reader {
	var in []byte
	for _, c := range cmds {
		in = AppendCommandStrings(in, c...)
	}
	return NewReader(bytes.NewReader(in), 0)
}

// mustRead returns the next request of r.
func mustRead(t *testing.T, r *Reader) [][]byte {
	t.Helper()
	args, err := r.ReadCommand()
	if err != nil {
		t.Fatal(err)
	}
	return args
}

func TestRecycle_LaterRequestsParseCorrectly(t *testing.T) {
	long := strings.Repeat("v", 100)
	cmds := [][]string{
		{"GET", "key:1"},
		{"GET", "key:22222"}, // longer than the recycled bytes
		{"GET", "k"},         // shorter
		{"EXISTS", "a", "b", "c", "d"},
		{"GET", long},
		{"SET", "k", long},
		{"GET", ""},
		{"", ""},
		{"PING"},
	}
	r := pipelineReader(append(cmds, cmds...)...)
	for i := range 2 * len(cmds) {
		args := mustRead(t, r)
		if got, want := fmt.Sprintf("%q", args), fmt.Sprintf("%q", cmds[i%len(cmds)]); got != want {
			t.Fatalf("request %d: got %s, want %s", i, got, want)
		}
		for j, a := range args {
			if len(a) != cap(a) {
				t.Fatalf("request %d arg %d: len %d, cap %d", i, j, len(a), cap(a))
			}
		}
		r.Recycle(args)
	}
}

// A request that was not recycled keeps its bytes, whatever is recycled
// before and after it.
func TestRecycle_KeptRequestsAreNotOverwritten(t *testing.T) {
	r := pipelineReader([]string{"GET", "aaaa"}, []string{"SET", "kept", "value"},
		[]string{"GET", "bbbb"}, []string{"SET", "also", "kept!"}, []string{"GET", "cccc"}, []string{"GET", "dddd"})
	r.Recycle(mustRead(t, r))
	first := mustRead(t, r)
	r.Recycle(mustRead(t, r))
	second := mustRead(t, r)
	r.Recycle(mustRead(t, r))
	mustRead(t, r)
	if got := fmt.Sprintf("%q %q", first, second); got != `["SET" "kept" "value"] ["SET" "also" "kept!"]` {
		t.Fatalf("kept requests changed: %s", got)
	}
}

// Recycling a request other than the last one read must not hand the last
// one's bytes out again.
func TestRecycle_OlderRequestDoesNotFreeTheLast(t *testing.T) {
	r := pipelineReader([]string{"GET", "aaaa"}, []string{"GET", "bbbb"}, []string{"GET", "cccc"})
	old := mustRead(t, r)
	kept := mustRead(t, r)
	r.Recycle(old)
	mustRead(t, r)
	if got := fmt.Sprintf("%q", kept); got != `["GET" "bbbb"]` {
		t.Fatalf("kept request changed: %s", got)
	}
}

func TestRecycle_SmallRequestsStopAllocating(t *testing.T) {
	cmd := AppendCommandStrings(nil, "GET", "key:000000012345")
	r := NewReader(&cyclicReader{buf: bytes.Repeat(cmd, 64)}, 16*1024)
	allocs := testing.AllocsPerRun(1000, func() {
		args, err := r.ReadCommand()
		if err != nil {
			t.Fatal(err)
		}
		r.Recycle(args)
	})
	if allocs != 0 {
		t.Errorf("got %v allocations per request, want 0", allocs)
	}
}
