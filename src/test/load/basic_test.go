//go:build load

package load

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"strconv"
	"strings"
	"testing"
)

const (
	mixedKeys     = 100_000
	mixedValueLen = 128
	largeValueLen = 100 * 1024
)

// mixedValue builds a mixedValueLen-byte value that names its key index, so a
// GET can verify it belongs to the key it was read from.
func mixedValue(idx int, ver uint64) string {
	var b strings.Builder
	b.Grow(mixedValueLen)
	b.WriteString(strconv.Itoa(idx))
	b.WriteByte(':')
	b.WriteString(strconv.FormatUint(ver, 10))
	b.WriteByte(':')
	for b.Len() < mixedValueLen {
		b.WriteByte('x')
	}
	return b.String()
}

// checkMixed verifies that got is a value mixedValue could have produced for
// key index idx.
func checkMixed(idx int, got []byte) error {
	parts := strings.SplitN(string(got), ":", 3)
	if len(got) != mixedValueLen || len(parts) != 3 || parts[0] != strconv.Itoa(idx) || strings.Trim(parts[2], "x") != "" {
		return fmt.Errorf("key %d holds a value nobody wrote: %.40q (len %d)", idx, got, len(got))
	}
	return nil
}

// TestMixedReadWrite: 80% GET / 20% SET over 100k keys with 128-byte values.
func TestMixedReadWrite(t *testing.T) {
	s := newScenario(t, "mixed")
	defer s.finish()
	key := func(i int) string { return s.prefix + "k:" + strconv.Itoa(i) }

	// Preload so reads mostly hit; batches keep this fast.
	for lo := 0; lo < mixedKeys; lo += 500 {
		for i := lo; i < lo+500; i++ {
			if err := s.ctl.send("SET", key(i), mixedValue(i, 0)); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.ctl.flush(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 500; i++ {
			if v, err := s.ctl.read(); err != nil || wantOK(v) != nil {
				t.Fatalf("preload: %v %q", err, v.Str)
			}
		}
	}

	s.run(runOpts{clients: cfg.clients}, func(w *worker) (int, error) {
		idx := w.rng.IntN(mixedKeys)
		if w.rng.IntN(100) < 20 {
			w.seq++
			return 1, w.c.ok("SET", key(idx), mixedValue(idx, uint64(w.id)<<32|w.seq))
		}
		v, err := w.c.do("GET", key(idx))
		if err != nil {
			return 0, err
		}
		if v.Null {
			return 1, nil // never written is acceptable (cannot happen after preload)
		}
		return 1, checkMixed(idx, v.Str)
	})
}

// TestHotKey: every client INCRs one key; the final value must equal the
// number of successful INCRs and each client must see strictly rising values.
func TestHotKey(t *testing.T) {
	s := newScenario(t, "hotkey")
	defer s.finish()
	key := s.key("hot")
	s.run(runOpts{clients: cfg.clients}, func(w *worker) (int, error) {
		v, err := w.c.do("INCR", key)
		if err != nil {
			return 0, err
		}
		n, err := wantInt(v)
		if err != nil {
			return 0, err
		}
		if n <= int64(w.seq) {
			return 0, fmt.Errorf("INCR returned %d after already seeing %d", n, w.seq)
		}
		w.seq = uint64(n)
		return 1, nil
	})
	v, err := s.ctl.do("GET", key)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(v.Str), strconv.FormatInt(s.ops.Load(), 10); got != want {
		t.Errorf("final counter = %s, want %s (successful INCRs)", got, want)
	}
}

// TestPipelined: batches of LOAD_PIPELINE commands alternate SET and GET on a
// per-client key; replies must come back in order and each GET must return the
// value written by the SET just before it.
func TestPipelined(t *testing.T) {
	s := newScenario(t, "pipelined")
	defer s.finish()
	pairs := max(cfg.pipeline/2, 1)
	s.run(runOpts{clients: cfg.clients}, func(w *worker) (int, error) {
		key := s.key("pipe", strconv.Itoa(w.id))
		w.seq++
		val := func(i int) string { return fmt.Sprintf("v:%d:%d:%d", w.id, w.seq, i) }
		for i := 0; i < pairs; i++ {
			if err := w.c.send("SET", key, val(i)); err != nil {
				return 0, err
			}
			if err := w.c.send("GET", key); err != nil {
				return 0, err
			}
		}
		if err := w.c.flush(); err != nil {
			return 0, err
		}
		for i := 0; i < pairs; i++ {
			v, err := w.c.read()
			if err != nil {
				return 0, err
			}
			if err := wantOK(v); err != nil {
				return 0, fmt.Errorf("pair %d SET reply out of order: %w", i, err)
			}
			if v, err = w.c.read(); err != nil {
				return 0, err
			}
			if !sameBytes(v.Str, val(i)) || v.Null {
				return 0, fmt.Errorf("pair %d GET = %q, want %q", i, v.Str, val(i))
			}
		}
		return 2 * pairs, nil
	})
}

// TestLargeValues: 100 KB SET/GET round trips verified by CRC-32 and length.
func TestLargeValues(t *testing.T) {
	s := newScenario(t, "large")
	defer s.finish()
	s.run(runOpts{clients: cfg.clients}, func(w *worker) (int, error) {
		if w.buf == nil {
			w.buf = make([]byte, largeValueLen)
			for i := 0; i+8 <= len(w.buf); i += 8 {
				binary.LittleEndian.PutUint64(w.buf[i:], w.rng.Uint64())
			}
		}
		// Vary the payload per iteration so stale data cannot pass the check.
		w.seq++
		binary.LittleEndian.PutUint64(w.buf, w.seq)
		binary.LittleEndian.PutUint64(w.buf[len(w.buf)/2:], w.seq*7919)
		sum := crc32.ChecksumIEEE(w.buf)
		key := s.key("large", strconv.Itoa(w.id))
		if err := w.c.ok("SET", key, string(w.buf)); err != nil {
			return 0, err
		}
		v, err := w.c.do("GET", key)
		if err != nil {
			return 0, err
		}
		if len(v.Str) != len(w.buf) || crc32.ChecksumIEEE(v.Str) != sum {
			return 0, fmt.Errorf("GET returned %d bytes with crc %08x, want %d bytes crc %08x",
				len(v.Str), crc32.ChecksumIEEE(v.Str), len(w.buf), sum)
		}
		return 2, nil
	})
}
