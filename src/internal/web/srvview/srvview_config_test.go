// Tests for the config grouping and the INFO replication parser.

package srvview

import (
	"reflect"
	"testing"
)

// TestGroupConfig checks grouping by name prefix, sorting, the filter and the
// Why text of read-only rows.
func TestGroupConfig(t *testing.T) {
	pairs := [][2]string{
		{"slowlog-max-len", "128"}, {"port", "6379"}, {"slowlog-log-slower-than", "10000"}, {"dir", "/data"},
	}
	mutable := func(n string) bool { return n != "port" }
	protected := func(n string) bool { return n == "dir" }
	g := GroupConfig(pairs, "", mutable, protected)
	var prefixes []string
	for _, x := range g {
		prefixes = append(prefixes, x.Prefix)
	}
	if want := []string{"dir", "port", "slowlog"}; !reflect.DeepEqual(prefixes, want) {
		t.Fatalf("prefixes = %v, want %v", prefixes, want)
	}
	slow := g[2].Rows
	if len(slow) != 2 || slow[0].Name != "slowlog-log-slower-than" || slow[1].Name != "slowlog-max-len" || slow[0].ReadOnly {
		t.Errorf("slowlog rows: %+v", slow)
	}
	if r := g[1].Rows[0]; !r.ReadOnly || r.Why != "set at startup only" {
		t.Errorf("port row: %+v", r)
	}
	if r := g[0].Rows[0]; !r.ReadOnly || r.Why != "protected: CONFIG SET from the console is refused unless enable-protected-configs is yes" {
		t.Errorf("dir row: %+v", r)
	}
	f := GroupConfig(pairs, "SLOWER", mutable, protected)
	if len(f) != 1 || len(f[0].Rows) != 1 || f[0].Rows[0].Name != "slowlog-log-slower-than" {
		t.Errorf("q=SLOWER: %+v", f)
	}
	if f := GroupConfig(pairs, "/data", mutable, protected); len(f) != 1 || f[0].Rows[0].Name != "dir" {
		t.Errorf("q matches value: %+v", f)
	}
}

// replMaster is INFO replication of a master with two replicas.
const replMaster = "# Replication\r\nrole:master\r\nconnected_slaves:2\r\n" +
	"slave0:ip=10.0.0.2,port=6380,state=online,offset=900,lag=1\r\n" +
	"slave1:ip=10.0.0.3,port=6381,state=wait_bgsave,offset=0,lag=0\r\n" +
	"master_failover_state:no-failover\r\nmaster_replid:abc\r\nmaster_repl_offset:1000\r\nsecond_repl_offset:-1\r\n" +
	"repl_backlog_active:1\r\nrepl_backlog_size:1048576\r\nrepl_backlog_first_byte_offset:1\r\nrepl_backlog_histlen:1000\r\n"

// replReplica is INFO replication of a replica.
const replReplica = "# Replication\r\nrole:slave\r\nmaster_host:10.0.0.1\r\nmaster_port:6379\r\nmaster_link_status:up\r\n" +
	"connected_slaves:0\r\nmaster_repl_offset:42\r\nrepl_backlog_active:0\r\nrepl_backlog_size:1048576\r\n" +
	"repl_backlog_first_byte_offset:0\r\nrepl_backlog_histlen:0\r\n"

// TestParseReplication checks a master block with two replicas and a replica block.
func TestParseReplication(t *testing.T) {
	m := ParseReplication(replMaster)
	want := Replication{
		Role: "master", Offset: 1000,
		Replicas: []Replica{
			{Name: "slave0", IP: "10.0.0.2", Port: 6380, State: "online", Offset: 900, Lag: 1},
			{Name: "slave1", IP: "10.0.0.3", Port: 6381, State: "wait_bgsave"},
		},
		Backlog: Backlog{Active: true, Size: 1048576, FirstByte: 1, HistLen: 1000},
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("master: %+v", m)
	}
	r := ParseReplication(replReplica)
	if r.Role != "slave" || r.MasterHost != "10.0.0.1" || r.MasterPort != "6379" || r.LinkStatus != "up" || r.Offset != 42 || r.Backlog.Active || len(r.Replicas) != 0 {
		t.Errorf("replica: %+v", r)
	}
}
