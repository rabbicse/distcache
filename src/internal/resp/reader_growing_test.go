package resp

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"strconv"
	"testing"
)

// chunkReader returns its data in reads of at most the next size in sizes,
// repeating them.
type chunkReader struct {
	data  []byte
	sizes []int
	i     int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := min(c.sizes[c.i%len(c.sizes)], len(p), len(c.data))
	c.i++
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

// setStream encodes n SET commands with values of the given length.
func setStream(n, valueLen int) []byte {
	var b []byte
	for i := range n {
		b = AppendCommand(b, []byte("SET"), []byte("key:"+strconv.Itoa(i)), bytes.Repeat([]byte{'a' + byte(i%26)}, valueLen))
	}
	return b
}

// readSets reads the n commands of setStream and checks each of them.
func readSets(t *testing.T, r *Reader, n, valueLen int) {
	t.Helper()
	for i := range n {
		args, err := r.ReadCommand()
		if err != nil {
			t.Fatalf("command %d: %v", i, err)
		}
		if len(args) != 3 || string(args[1]) != "key:"+strconv.Itoa(i) ||
			!bytes.Equal(args[2], bytes.Repeat([]byte{'a' + byte(i%26)}, valueLen)) {
			t.Fatalf("command %d parsed wrong: %.80q", i, args)
		}
	}
}

func TestGrowingReaderStaysSmallForSmallRequests(t *testing.T) {
	// Each read delivers one short request, as an unpipelined client does.
	stream := setStream(1, 3)
	var all []byte
	for range 100 {
		all = append(all, stream...)
	}
	r := NewGrowingReader(&chunkReader{data: all, sizes: []int{len(stream)}}, 256, 4096)
	for range 100 {
		if _, err := r.ReadCommand(); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.BufferSize(); got != 256 {
		t.Fatalf("buffer size = %d, want 256", got)
	}
}

func TestGrowingReaderGrowsWhenAReadFillsIt(t *testing.T) {
	stream := setStream(200, 10)
	src := bytes.NewReader(stream)
	r := NewGrowingReader(src, 256, 4096)
	if got := r.BufferSize(); got != 256 {
		t.Fatalf("initial buffer size = %d, want 256", got)
	}
	readSets(t, r, 200, 10)
	if got := r.BufferSize(); got != 4096 {
		t.Fatalf("buffer size after a long pipeline = %d, want 4096", got)
	}
	if r.Underlying().Size() != 4096 {
		t.Fatalf("Underlying().Size() = %d, want 4096", r.Underlying().Size())
	}
	if got := r.Consumed(); got != int64(len(stream)) {
		t.Fatalf("Consumed = %d, want %d", got, len(stream))
	}
	if _, err := r.ReadCommand(); !errors.Is(err, io.EOF) {
		t.Fatalf("after the stream: %v, want EOF", err)
	}
}

func TestGrowingReaderKeepsBytesAcrossGrowth(t *testing.T) {
	// Requests around, below and far above both buffer sizes, delivered in
	// pieces of random size so growth happens at every kind of boundary.
	for _, valueLen := range []int{0, 1, 40, 200, 250, 256, 300, 5000, 100_000} {
		for seed := range uint64(5) {
			rnd := rand.New(rand.NewPCG(seed, uint64(valueLen)))
			sizes := make([]int, 64)
			for i := range sizes {
				sizes[i] = 1 + rnd.IntN(700)
				if rnd.IntN(2) == 0 {
					sizes[i] = 1 << 20 // fill whatever room there is
				}
			}
			const n = 40
			stream := setStream(n, valueLen)
			r := NewGrowingReader(&chunkReader{data: stream, sizes: sizes}, 256, 4096)
			readSets(t, r, n, valueLen)
			if got := r.Consumed(); got != int64(len(stream)) {
				t.Fatalf("valueLen %d seed %d: Consumed = %d, want %d", valueLen, seed, got, len(stream))
			}
		}
	}
}

func TestGrowingReaderBatchesRepeatsAfterGrowth(t *testing.T) {
	var stream []byte
	for range 100 {
		stream = AppendCommandStrings(stream, "INCR", "counter")
	}
	r := NewGrowingReader(bytes.NewReader(stream), 64, 4096)
	count := 0
	for count < 100 {
		args, err := r.ReadCommand()
		if err != nil {
			t.Fatal(err)
		}
		count++
		for {
			next, ok := r.NextRepeat(args[0], args[1], 2)
			if !ok {
				break
			}
			if string(next[1]) != "counter" {
				t.Fatalf("repeat parsed wrong: %q", next)
			}
			count++
		}
	}
	// With the 64-byte buffer no more than two requests are ever buffered.
	if got := r.BufferSize(); got != 4096 {
		t.Fatalf("buffer size = %d, want 4096", got)
	}
}

func TestNewReaderHasAFixedBuffer(t *testing.T) {
	r := NewReader(bytes.NewReader(setStream(200, 10)), 256)
	readSets(t, r, 200, 10)
	if got := r.BufferSize(); got != 256 {
		t.Fatalf("buffer size = %d, want 256", got)
	}
}

func TestNewWriterSizeGrowsForLargeReplies(t *testing.T) {
	var out bytes.Buffer
	w := NewWriterSize(&out, 2, 64)
	if cap(w.Bytes()) != 64 {
		t.Fatalf("initial capacity = %d, want 64", cap(w.Bytes()))
	}
	big := bytes.Repeat([]byte{'x'}, 3<<20)
	w.WriteBulk(big)
	w.WriteOK()
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	want := "$" + strconv.Itoa(len(big)) + "\r\n" + string(big) + "\r\n+OK\r\n"
	if out.String() != want {
		t.Fatalf("large reply was not written intact (%d bytes)", out.Len())
	}
	// A buffer that grew past 1 MiB is dropped for one of the initial size.
	if cap(w.Bytes()) != 64 {
		t.Fatalf("capacity after a large reply = %d, want 64", cap(w.Bytes()))
	}
}
