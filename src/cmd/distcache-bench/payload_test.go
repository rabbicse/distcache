// Tests for the -payload kinds and the set-compress test.
package main

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

func TestPayload_Kinds(t *testing.T) {
	for _, kind := range payloadKinds {
		v, err := payload(kind, 4096)
		if err != nil || len(v) != 4096 {
			t.Errorf("%s: %d bytes, %v", kind, len(v), err)
		}
	}
	if v, _ := payload("x", 5); v != "xxxxx" {
		t.Errorf("x payload %q", v)
	}
	if v, _ := payload("json", 40); !strings.HasPrefix(v, `{"id":0,`) {
		t.Errorf("json payload %q", v)
	}
	if v, _ := payload("random", 0); v != "" {
		t.Errorf("empty random payload %q", v)
	}
	if _, err := payload("zeros", 10); err == nil {
		t.Error("unknown kind accepted")
	}
}

func TestRun_SetCompressStoresCompressed(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	if _, err := Run(Config{Addr: addr, Clients: 2, Requests: 200, Tests: []string{"set-compress", "get"}, DataSize: 4096, Payload: "json"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	c := testutil.MustDial(t, addr)
	if got := c.DoS("OBJECT", "COMPRESSION", fixedKey); got != `"lz4"` {
		t.Errorf("OBJECT COMPRESSION: %s", got)
	}
	if got := c.DoS("STRLEN", fixedKey); got != ":4096" {
		t.Errorf("STRLEN: %s", got)
	}
	if _, err := Run(Config{Addr: addr, Requests: 1, Tests: []string{"set"}, Payload: "bogus"}); err == nil {
		t.Error("an unknown payload kind ran")
	}
}
