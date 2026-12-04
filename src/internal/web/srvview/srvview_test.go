// Tests for the slow-log reply parser.

package srvview

import (
	"reflect"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// bulk builds a bulk-string value.
func bulk(s string) resp.Value { return resp.Value{Type: '$', Str: []byte(s)} }

// num builds an integer value.
func num(n int64) resp.Value { return resp.Value{Type: ':', Int: n} }

// arr builds an array value.
func arr(e ...resp.Value) resp.Value { return resp.Value{Type: '*', Elems: e} }

// TestParseSlowlog checks the fields of two entries (one with a non-UTF-8
// argument and an empty client name) and that a four-element entry is skipped.
func TestParseSlowlog(t *testing.T) {
	reply := arr(
		arr(num(7), num(1700000000), num(850), arr(bulk("SET"), bulk("k"), bulk("\xff")), bulk("127.0.0.1:5000"), bulk("")),
		arr(num(6), num(1699999990), num(12345), arr(bulk("GET"), bulk("k")), bulk("10.0.0.2:6000"), bulk("worker")),
		arr(num(5), num(1), num(2), arr(bulk("PING"))),
	)
	want := []SlowEntry{
		{ID: 7, Unix: 1700000000, Micros: 850, Args: []string{"SET", "k", "\xff"}, Addr: "127.0.0.1:5000"},
		{ID: 6, Unix: 1699999990, Micros: 12345, Args: []string{"GET", "k"}, Addr: "10.0.0.2:6000", Name: "worker"},
	}
	if got := ParseSlowlog(reply); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := ParseSlowlog(resp.Value{Type: '-', Str: []byte("ERR")}); len(got) != 0 {
		t.Fatalf("error reply: got %+v, want none", got)
	}
}
