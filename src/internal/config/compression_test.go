// Tests for the value compression settings and the write gate they feed.
package config

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/compress"
)

func TestValueCompression_Defaults(t *testing.T) {
	c := Default()
	if c.ValueCompression.Load() || c.ValueCompressionStored.Load() || c.ValueCompressionGate.Load() {
		t.Fatal("compression is on by default")
	}
	if c.ValueCompressionMinSize.Load() != 4096 || c.ValueCompressionAlgorithm() != compress.LZ4 || c.ValueCompressionKeys() != nil {
		t.Fatalf("defaults: min %d algo %s keys %q", c.ValueCompressionMinSize.Load(), c.ValueCompressionAlgorithm(), c.ValueCompressionKeys())
	}
	want := [][2]string{
		{"value-compression", "no"}, {"value-compression-algorithm", "lz4"},
		{"value-compression-keys", ""}, {"value-compression-min-size", "4096"},
	}
	got := c.Get("value-compression*")
	if len(got) != len(want) {
		t.Fatalf("CONFIG GET: %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("CONFIG GET[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestValueCompression_SetAndGate(t *testing.T) {
	c := Default()
	if err := c.Set("value-compression", "yes", false); err != nil {
		t.Fatal(err)
	}
	if !c.ValueCompressionStored.Load() || !c.ValueCompressionGate.Load() {
		t.Fatal("value-compression yes did not open the gate")
	}
	if err := c.Set("value-compression", "no", false); err != nil {
		t.Fatal(err)
	}
	if c.ValueCompressionGate.Load() {
		t.Fatal("gate open with everything off")
	}

	if err := c.Set("value-compression-keys", "  user:* doc:{a,b}  img:? ", false); err != nil {
		t.Fatal(err)
	}
	if got := c.Get("value-compression-keys")[0][1]; got != "user:* doc:{a,b} img:?" {
		t.Errorf("keys = %q", got)
	}
	if !c.ValueCompressionStored.Load() || !c.ValueCompressionGate.Load() {
		t.Fatal("key patterns did not open the gate")
	}
	for key, want := range map[string]bool{"user:1": true, "img:x": true, "img:xy": false, "other": false, "doc:{a,b}": true} {
		if got := c.ValueCompressionKeyMatches(key); got != want {
			t.Errorf("match %q = %v", key, got)
		}
	}
	if err := c.Set("value-compression-keys", "", false); err != nil {
		t.Fatal(err)
	}
	if c.ValueCompressionGate.Load() || c.ValueCompressionKeyMatches("user:1") {
		t.Fatal("clearing the patterns left them active")
	}

	// A connection in CLIENT COMPRESSION ON opens the gate but not Stored.
	c.AddCompressionClient(1)
	c.AddCompressionClient(1)
	if !c.ValueCompressionGate.Load() || c.ValueCompressionStored.Load() {
		t.Fatal("client count")
	}
	c.AddCompressionClient(-1)
	if !c.ValueCompressionGate.Load() {
		t.Fatal("one client left, gate closed")
	}
	c.AddCompressionClient(-1)
	if c.ValueCompressionGate.Load() {
		t.Fatal("no client left, gate open")
	}

	for name, val := range map[string]string{
		"value-compression": "maybe", "value-compression-min-size": "-1",
		"value-compression-algorithm": "zstd",
	} {
		if err := c.Set(name, val, false); err == nil {
			t.Errorf("%s %s accepted", name, val)
		}
	}
	if err := c.Set("value-compression-min-size", "1kb", false); err != nil || c.ValueCompressionMinSize.Load() != 1024 {
		t.Errorf("min size 1kb: %v %d", err, c.ValueCompressionMinSize.Load())
	}
	if err := c.Set("value-compression-algorithm", "DEFLATE", false); err != nil || c.ValueCompressionAlgorithm() != compress.Deflate {
		t.Errorf("algorithm deflate: %v %s", err, c.ValueCompressionAlgorithm())
	}
}

func TestValueCompression_FileArgsAndRewrite(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "distcache.conf",
		"value-compression yes\nvalue-compression-min-size 2kb\nvalue-compression-keys \"a:* b:*\"\nvalue-compression-algorithm deflate\n")
	c := Default()
	if err := c.ParseArgs([]string{path, "--value-compression-min-size", "512"}); err != nil {
		t.Fatal(err)
	}
	if !c.ValueCompression.Load() || c.ValueCompressionMinSize.Load() != 512 || c.ValueCompressionAlgorithm() != compress.Deflate {
		t.Fatalf("loaded: %v %d %s", c.ValueCompression.Load(), c.ValueCompressionMinSize.Load(), c.ValueCompressionAlgorithm())
	}
	if got := c.ValueCompressionKeys(); len(got) != 2 || got[0] != "a:*" || got[1] != "b:*" {
		t.Fatalf("keys %q", got)
	}
	if !c.ValueCompressionGate.Load() {
		t.Fatal("gate closed after loading a file that turns compression on")
	}
	if err := c.Set("value-compression-keys", "x:* y:*", false); err != nil {
		t.Fatal(err)
	}
	if err := c.Rewrite(); err != nil {
		t.Fatal(err)
	}
	fresh := Default()
	if err := fresh.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if got := fresh.ValueCompressionKeys(); len(got) != 2 || got[0] != "x:*" || got[1] != "y:*" {
		t.Errorf("keys after rewrite: %q", got)
	}
	if fresh.ValueCompressionMinSize.Load() != 512 || fresh.ValueCompressionAlgorithm() != compress.Deflate || !fresh.ValueCompression.Load() {
		t.Errorf("after rewrite: min %d algo %s on %v", fresh.ValueCompressionMinSize.Load(), fresh.ValueCompressionAlgorithm(), fresh.ValueCompression.Load())
	}
}
