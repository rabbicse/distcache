// Tests for the slow-log and client-list parsers.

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

// clientLines are two lines in the format of the server's CLIENT LIST: the
// first named and idle, the second unnamed and blocked in BLPOP.
const clientLines = "id=3 addr=127.0.0.1:50001 laddr=127.0.0.1:6379 fd=8 name=app age=12 idle=4 flags=N db=0 sub=0 psub=0 ssub=0 multi=-1 qbuf=0 qbuf-free=0 argv-mem=0 multi-mem=0 tot-mem=1024 rbs=16384 rbp=0 obl=0 oll=0 omem=0 events=r cmd=get user=default redir=-1 resp=2 lib-name= lib-ver=\n" +
	"id=4 addr=127.0.0.1:50002 laddr=127.0.0.1:6379 fd=8 name= age=30 idle=0 flags=b db=2 sub=0 psub=0 ssub=0 multi=-1 qbuf=0 qbuf-free=0 argv-mem=0 multi-mem=0 tot-mem=0 rbs=16384 rbp=0 obl=0 oll=0 omem=0 events=r cmd=blpop user=default redir=-1 resp=2 lib-name= lib-ver=\n"

// TestParseClientList checks both lines, an empty name, and tolerance of junk.
func TestParseClientList(t *testing.T) {
	want := []Client{
		{ID: 3, Addr: "127.0.0.1:50001", Name: "app", Age: 12, Idle: 4, Cmd: "get", Flags: "N", Mem: 1024},
		{ID: 4, Addr: "127.0.0.1:50002", DB: 2, Age: 30, Cmd: "blpop", Flags: "b"},
	}
	if got := ParseClientList(clientLines); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	got := ParseClientList("junk id=x name=n\n\n")
	if len(got) != 1 || got[0].ID != 0 || got[0].Name != "n" {
		t.Errorf("junk line: %+v", got)
	}
	// Over RESP3 the reply is a verbatim string whose text starts with its
	// format, "txt:"; the first row keeps its id.
	if got := ParseClientList("txt:" + clientLines); !reflect.DeepEqual(got, want) {
		t.Errorf("verbatim: got %+v, want %+v", got, want)
	}
}

// TestVerbatimText checks the format prefix is cut only when present.
func TestVerbatimText(t *testing.T) {
	for in, want := range map[string]string{"txt:a b": "a b", "mkd:#": "#", "id=1": "id=1", "ab:": "ab:", "": ""} {
		if got := string(VerbatimText([]byte(in))); got != want {
			t.Errorf("VerbatimText(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestFilterSortClients checks the filter, a descending sort, and that an
// unknown sort column falls back to id ascending.
func TestFilterSortClients(t *testing.T) {
	cs := ParseClientList(clientLines)
	if got := FilterClients(cs, "BLPOP"); len(got) != 1 || got[0].ID != 4 {
		t.Errorf("filter blpop: %+v", got)
	}
	if got := FilterClients(cs, ""); len(got) != 2 {
		t.Errorf("empty filter: %+v", got)
	}
	SortClients(cs, "idle", true)
	if cs[0].ID != 3 {
		t.Errorf("idle desc: %+v", cs)
	}
	SortClients(cs, "../x", false)
	if cs[0].ID != 3 || cs[1].ID != 4 {
		t.Errorf("unknown sort: %+v", cs)
	}
	SortClients(cs, "id", true)
	if cs[0].ID != 4 {
		t.Errorf("id desc: %+v", cs)
	}
}
