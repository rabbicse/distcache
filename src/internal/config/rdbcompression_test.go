// Tests of the rdbcompression parameter.
package config

import (
	"os"
	"strings"
	"testing"
)

func TestRDBCompression(t *testing.T) {
	c := Default()
	if c.RDBCompression.Load() {
		t.Error("default: got on, want off")
	}
	if got := c.Get("rdbcompression"); len(got) != 1 || got[0][1] != "no" {
		t.Errorf("Get default: %v", got)
	}
	if err := c.Set("rdbcompression", "yes", false); err != nil {
		t.Fatalf("CONFIG SET: %v", err)
	}
	if !c.RDBCompression.Load() {
		t.Error("after set yes: still off")
	}
	if err := c.Set("rdbcompression", "maybe", false); err == nil {
		t.Error("set maybe: got nil error")
	}

	path := writeFile(t, t.TempDir(), "distcache.conf", "rdbcompression yes\n")
	loaded := Default()
	if err := loaded.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if !loaded.RDBCompression.Load() {
		t.Error("config file: still off")
	}

	args := Default()
	if err := args.ParseArgs([]string{"--rdbcompression", "yes"}); err != nil {
		t.Fatal(err)
	}
	if !args.RDBCompression.Load() {
		t.Error("--rdbcompression yes: still off")
	}

	loaded.ConfigFile = path
	loaded.RDBCompression.Store(false)
	if err := loaded.Rewrite(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `rdbcompression "no"`) {
		t.Errorf("rewritten file lacks rdbcompression \"no\":\n%s", data)
	}
}
