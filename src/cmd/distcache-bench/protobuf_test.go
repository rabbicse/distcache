package main

import (
	"io"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startProtobufServer starts a server with the protobuf port on and returns
// both addresses.
func startProtobufServer(t *testing.T) (respAddr, pbAddr string, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	_, respAddr = testutil.StartServer(t, func(c *config.Config) { c.ProtobufPort = port })
	return respAddr, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), port
}

func TestRun_Protobuf(t *testing.T) {
	respAddr, addr, _ := startProtobufServer(t)
	res, err := Run(Config{Addr: addr, Protobuf: true, Clients: 4, Requests: 2000, Pipeline: 8, DataSize: 1024})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var names []string
	for _, r := range res {
		names = append(names, r.Test)
		if r.Requests != 2000 || r.OpsPerSec <= 0 {
			t.Errorf("%s: got requests=%d ops=%v", r.Test, r.Requests, r.OpsPerSec)
		}
	}
	if got := strings.Join(names, ","); got != "ping,set,get,incr" {
		t.Errorf("default tests: %s", got)
	}
	c := testutil.MustDial(t, respAddr)
	if got := c.DoS("STRLEN", fixedKey); got != ":1024" {
		t.Errorf("STRLEN: %s", got)
	}
	if got := c.DoS("GET", "counter:"+fixedKey); got != `"2000"` {
		t.Errorf("INCR ran %s times, want 2000", got)
	}
}

func TestRun_ProtobufRefusesOtherTests(t *testing.T) {
	_, err := Run(Config{Addr: "127.0.0.1:1", Protobuf: true, Tests: []string{"lpush"}})
	if err == nil || !strings.Contains(err.Error(), "--protobuf") {
		t.Fatalf("got %v", err)
	}
}

func TestRealMain_ProtobufFlag(t *testing.T) {
	_, _, port := startProtobufServer(t)
	var out strings.Builder
	err := realMain([]string{"--protobuf", "-p", strconv.Itoa(port), "-n", "100", "-c", "2", "--csv"}, &out, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out.String(), "\n"); got != 4 {
		t.Fatalf("got %q", out.String())
	}
	for _, mode := range []string{"--null-replica", "--replica-apply"} {
		if err := realMain([]string{"--protobuf", mode, "1"}, io.Discard, io.Discard); err == nil {
			t.Errorf("%s with --protobuf: no error", mode)
		}
	}
}
