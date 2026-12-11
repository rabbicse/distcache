// Tests of the typed operations: each one, with each option, must become
// exactly the command a RESP client would send, and malformed ones must be
// refused.

package pbwire

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// msg builds a message from fields.
type msg []byte

func (m msg) b(num int, s string) msg  { return AppendBytesField(m, num, []byte(s)) }
func (m msg) v(num int, v uint64) msg  { return AppendVarintField(m, num, v) }
func (m msg) sub(num int, sub msg) msg { return AppendBytesField(m, num, sub) }
func zigzag(v int64) uint64            { return uint64(v<<1) ^ uint64(v>>63) }
func kv(key, value string) msg         { return msg(nil).b(1, key).b(2, value) }
func joinArgs(args [][]byte) string    { return string(bytes.Join(args, []byte(" "))) }
func keyMsg(key string) msg            { return msg(nil).b(1, key) }
func keysMsg(keys ...string) (m msg) {
	for _, k := range keys {
		m = m.b(1, k)
	}
	return m
}

func TestAppendOp_Translation(t *testing.T) {
	cases := []struct {
		name string
		op   Op
		body msg
		want string
	}{
		{"get", OpGet, keyMsg("k"), "GET k"},
		{"get binary key", OpGet, keyMsg("a b\x00"), "GET a b\x00"},
		{"set", OpSet, msg(nil).b(1, "k").b(2, "v"), "SET k v"},
		{"set empty value", OpSet, keyMsg("k"), "SET k "},
		{"set fields in any order", OpSet, msg(nil).b(2, "v").b(1, "k"), "SET k v"},
		{"set ttl", OpSet, msg(nil).b(1, "k").b(2, "v").v(3, 1500), "SET k v PX 1500"},
		{"set ttl max", OpSet, msg(nil).b(1, "k").b(2, "v").v(3, 1<<64-1), "SET k v PX 18446744073709551615"},
		{"set always", OpSet, msg(nil).b(1, "k").b(2, "v").v(4, 0), "SET k v"},
		{"set if not exists", OpSet, msg(nil).b(1, "k").b(2, "v").v(4, 1), "SET k v NX"},
		{"set if exists", OpSet, msg(nil).b(1, "k").b(2, "v").v(4, 2), "SET k v XX"},
		{"set compression default", OpSet, msg(nil).b(1, "k").b(2, "v").v(5, 0), "SET k v"},
		{"set compression on", OpSet, msg(nil).b(1, "k").b(2, "v").v(5, 1), "SET k v COMPRESS"},
		{"set compression off", OpSet, msg(nil).b(1, "k").b(2, "v").v(5, 2), "SET k v NOCOMPRESS"},
		{"set return old", OpSet, msg(nil).b(1, "k").b(2, "v").v(6, 1), "SET k v GET"},
		{"set return old false", OpSet, msg(nil).b(1, "k").b(2, "v").v(6, 0), "SET k v"},
		{"set keep ttl", OpSet, msg(nil).b(1, "k").b(2, "v").v(7, 1), "SET k v KEEPTTL"},
		{"set everything", OpSet, msg(nil).b(1, "k").b(2, "v").v(3, 10).v(4, 2).v(5, 2).v(6, 1).v(7, 1),
			"SET k v PX 10 XX GET KEEPTTL NOCOMPRESS"},
		{"set last value wins", OpSet, msg(nil).b(1, "a").b(2, "v").b(1, "k").v(3, 5).v(3, 7), "SET k v PX 7"},
		{"del", OpDel, keysMsg("a", "b", "c"), "DEL a b c"},
		{"del empty key", OpDel, keysMsg(""), "DEL "},
		{"del no keys", OpDel, nil, "DEL"},
		{"mget", OpMGet, keysMsg("a", "b"), "MGET a b"},
		{"exists", OpExists, keysMsg("a", "a"), "EXISTS a a"},
		{"mset", OpMSet, msg(nil).sub(1, kv("a", "1")).sub(1, kv("b", "")), "MSET a 1 b "},
		{"mset no pairs", OpMSet, nil, "MSET"},
		{"incr", OpIncr, keyMsg("n"), "INCR n"},
		{"incrby", OpIncrBy, msg(nil).b(1, "n").v(2, zigzag(5)), "INCRBY n 5"},
		{"incrby negative", OpIncrBy, msg(nil).b(1, "n").v(2, zigzag(-3)), "INCRBY n -3"},
		{"incrby zero", OpIncrBy, keyMsg("n"), "INCRBY n 0"},
		{"incrby min", OpIncrBy, msg(nil).b(1, "n").v(2, zigzag(-1<<63)), "INCRBY n -9223372036854775808"},
		{"expire", OpExpire, msg(nil).b(1, "k").v(2, 2000), "PEXPIRE k 2000"},
		{"expire zero", OpExpire, keyMsg("k"), "PEXPIRE k 0"},
		{"ttl", OpTTL, keyMsg("k"), "PTTL k"},
	}
	var num [20]byte
	for _, tc := range cases {
		args, err := AppendOp(nil, tc.op, tc.body, &num)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got := joinArgs(args); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestAppendOp_Refusals(t *testing.T) {
	cases := []struct {
		name string
		op   Op
		body msg
		want string
	}{
		{"get without key", OpGet, nil, "Get without a key"},
		{"get empty key", OpGet, keyMsg(""), "Get without a key"},
		{"set without key", OpSet, msg(nil).b(2, "v"), "Set without a key"},
		{"incr without key", OpIncr, nil, "Incr without a key"},
		{"incrby without key", OpIncrBy, msg(nil).v(2, 2), "IncrBy without a key"},
		{"expire without key", OpExpire, msg(nil).v(2, 2), "Expire without a key"},
		{"ttl without key", OpTTL, nil, "Ttl without a key"},
		{"mset pair without key", OpMSet, msg(nil).sub(1, msg(nil).b(2, "v")), "MSet without a key"},
		{"unknown condition", OpSet, msg(nil).b(1, "k").v(4, 3), "unknown Set.condition 3"},
		{"unknown compression", OpSet, msg(nil).b(1, "k").v(5, 9), "unknown Set.compression 9"},
		{"unknown field", OpGet, keyMsg("k").b(2, "x"), "invalid protobuf request"},
		{"set unknown field", OpSet, keyMsg("k").v(8, 1), "invalid protobuf request"},
		{"key as varint", OpGet, msg(nil).v(1, 1), "invalid protobuf request"},
		{"ttl as bytes", OpSet, keyMsg("k").b(3, "10"), "invalid protobuf request"},
		{"keys as varint", OpDel, msg(nil).v(1, 1), "invalid protobuf request"},
		{"pair unknown field", OpMSet, msg(nil).sub(1, kv("a", "b").b(3, "c")), "invalid protobuf request"},
		{"pair truncated", OpMSet, msg(nil).sub(1, msg{0x0A, 5, 'a'}), "invalid protobuf request"},
		{"truncated key", OpGet, msg{0x0A, 5, 'a'}, "invalid protobuf request"},
		{"truncated varint", OpSet, msg{0x18, 0x80}, "invalid protobuf request"},
		{"fixed64 wire type", OpSet, msg{0x19, 1, 2, 3, 4, 5, 6, 7, 8}, "invalid protobuf request"},
		{"two-byte tag", OpGet, msg{0x82, 0x01, 0}, "invalid protobuf request"},
		{"unknown op", Op(12), keyMsg("k"), "invalid protobuf request"},
	}
	var num [20]byte
	for _, tc := range cases {
		_, err := AppendOp(nil, tc.op, tc.body, &num)
		var pe *resp.ProtocolError
		if !errors.As(err, &pe) || !strings.Contains(pe.Msg, tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

// Translation must cost nothing beyond the argument slice the caller reuses.
func TestAppendOp_NoAllocations(t *testing.T) {
	body := msg(nil).b(1, "key").b(2, "value").v(3, 60_000).v(4, 1).v(6, 1)
	args := make([][]byte, 0, 16)
	var num [20]byte
	allocs := testing.AllocsPerRun(100, func() {
		var err error
		if args, err = AppendOp(args[:0], OpSet, body, &num); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("%v allocations per Set", allocs)
	}
}

func TestRequestReader_TypedOps(t *testing.T) {
	var in, want []byte
	in = AppendOpRequest(in, OpSet, msg(nil).b(1, "k").b(2, "v").v(3, 100))
	want = resp.AppendCommandStrings(want, "SET", "k", "v", "PX", "100")
	in = AppendRequestStrings(in, "PING")
	want = resp.AppendCommandStrings(want, "PING")
	in = AppendOpRequest(in, OpMGet, keysMsg("k", "x"))
	want = resp.AppendCommandStrings(want, "MGET", "k", "x")
	in = AppendOpRequest(in, OpIncrBy, msg(nil).b(1, "n").v(2, zigzag(-2)))
	want = resp.AppendCommandStrings(want, "INCRBY", "n", "-2")
	got, err := io.ReadAll(NewRequestReader(bytes.NewReader(in), open))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestRequestReader_TypedRefusals(t *testing.T) {
	frame := func(m msg) []byte { return append(appendUvarint(nil, uint64(len(m))), m...) }
	get := keyMsg("k")
	cases := map[string]struct {
		in     []byte
		limits func() Limits
		want   string
	}{
		"args then op":  {frame(msg(nil).b(1, "GET").sub(2, get)), open, "both args and an operation"},
		"op then args":  {frame(msg(nil).sub(2, get).b(1, "GET")), open, "both args and an operation"},
		"two ops":       {frame(msg(nil).sub(2, get).sub(7, get)), open, "more than one operation"},
		"same op twice": {frame(msg(nil).sub(2, get).sub(2, get)), open, "more than one operation"},
		"op as varint":  {frame(msg(nil).v(2, 1)), open, "invalid protobuf request"},
		"unknown op":    {frame(msg(nil).sub(12, get)), open, "invalid protobuf request"},
		"op field 0":    {frame(msg(nil).sub(0, get)), open, "invalid protobuf request"},
		"missing key":   {AppendOpRequest(nil, OpGet, nil), open, "Get without a key"},
		"unknown enum":  {AppendOpRequest(nil, OpSet, keyMsg("k").v(4, 5)), open, "unknown Set.condition 5"},
		"key over the bulk limit": {AppendOpRequest(nil, OpGet, keyMsg(strings.Repeat("k", 100))),
			func() Limits { l := open(); l.MaxArg = 99; return l }, "invalid bulk length"},
		"too many keys": {AppendOpRequest(nil, OpDel, keysMsg("a", "b")),
			func() Limits { l := open(); l.MaxArgs = 2; return l }, "invalid multibulk length"},
		"unauthenticated key count": {AppendOpRequest(nil, OpMGet, keysMsg(strings.Fields("a b c d e f g h i j")...)),
			anon, "unauthenticated multibulk length"},
		"unauthenticated value size": {AppendOpRequest(nil, OpSet, keyMsg("k").b(2, strings.Repeat("v", 16*1024+1))),
			anon, "unauthenticated bulk length"},
	}
	for name, tc := range cases {
		_, err := io.ReadAll(NewRequestReader(bytes.NewReader(tc.in), tc.limits))
		var pe *resp.ProtocolError
		if !errors.As(err, &pe) || !strings.Contains(pe.Msg, tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}

// FuzzAppendOp feeds arbitrary operation messages to the translation. It must
// not panic, must refuse with a ProtocolError, and what it accepts must name a
// command.
func FuzzAppendOp(f *testing.F) {
	f.Add(byte(OpSet), []byte(msg(nil).b(1, "k").b(2, "v").v(3, 10).v(4, 1).v(5, 2).v(6, 1).v(7, 1)))
	f.Add(byte(OpMSet), []byte(msg(nil).sub(1, kv("a", "1"))))
	f.Add(byte(OpIncrBy), []byte(msg(nil).b(1, "n").v(2, zigzag(-7))))
	f.Add(byte(OpDel), []byte(keysMsg("a", "")))
	f.Add(byte(OpGet), []byte{0x0A, 0xff})
	f.Fuzz(func(t *testing.T, op byte, body []byte) {
		var num [20]byte
		args, err := AppendOp(nil, Op(op), body, &num)
		if err != nil {
			var pe *resp.ProtocolError
			if !errors.As(err, &pe) {
				t.Fatalf("refusal is not a ProtocolError: %v", err)
			}
			return
		}
		if len(args) == 0 || len(args[0]) == 0 {
			t.Fatalf("no command for op %d", op)
		}
	})
}
