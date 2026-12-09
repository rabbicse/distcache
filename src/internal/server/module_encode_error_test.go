// Tests that a module value whose encoding fails surfaces as an error in
// DUMP, MIGRATE and DEBUG DIGEST rather than as a truncated payload.
package server_test

import (
	"io"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/storage"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// liarValue is a module value whose WriteEncoded writes more bytes than
// EncodedSize declares.
type liarValue struct{}

const liarTag byte = 0x3C

var liarType = &storage.ModuleType{
	Tag: liarTag, Name: "zz-liar",
	Decode: func(io.Reader, int64) (storage.ModuleValue, error) { return nil, io.ErrUnexpectedEOF },
}

func init() { storage.RegisterModuleType(liarType) }

func (liarValue) ModuleType() *storage.ModuleType  { return liarType }
func (liarValue) MemUsage() int64                  { return 8 }
func (liarValue) CloneModule() storage.ModuleValue { return liarValue{} }
func (liarValue) EncodedSize() int64               { return 10 }
func (liarValue) WriteEncoded(w io.Writer) error {
	_, err := w.Write(make([]byte, 6000)) // past the bufio buffer: written through
	return err
}

// startLiar starts a server with the command "mkliar key" that stores a
// liarValue.
func startLiar(t *testing.T) (*server.Server, string) {
	s, addr := testutil.StartServer(t, nil)
	s.RegisterTestCommand("mkliar", func(c *server.Ctx) {
		c.DB.Add(c.Arg(1), liarValue{})
		c.Dirty(1)
		c.W.WriteSimple("OK")
	})
	return s, addr
}

func TestDumpOfUnencodableModuleValueIsAnError(t *testing.T) {
	_, addr := startLiar(t)
	c := testutil.MustDial(t, addr)
	if got := c.DoS("MKLIAR", "k"); got != "+OK" {
		t.Fatalf("mkliar: %s", got)
	}
	dump := c.DoS("DUMP", "k")
	if !strings.HasPrefix(dump, "-") {
		t.Fatalf("DUMP replied %q, want an error", dump)
	}
	if strings.Contains(dump, "snapshot") {
		t.Fatalf("DUMP error mentions a snapshot: %s", dump)
	}
	if got := c.DoS("DEBUG", "DIGEST"); !strings.HasPrefix(got, "-") {
		t.Fatalf("DEBUG DIGEST replied %q, want an error", got)
	}
	if got := c.DoS("DEBUG", "OBJECT", "k"); !strings.HasPrefix(got, "-") {
		t.Fatalf("DEBUG OBJECT replied %q, want an error", got)
	}
}

func TestMigrateOfUnencodableModuleValueIsAnError(t *testing.T) {
	_, addr := startLiar(t)
	_, dst := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("MKLIAR", "k")
	host, port, _ := strings.Cut(dst, ":")
	got := c.DoS("MIGRATE", host, port, "k", "0", "1000")
	if !strings.HasPrefix(got, "-") {
		t.Fatalf("MIGRATE replied %q, want an error", got)
	}
	d := testutil.MustDial(t, dst)
	if got := d.DoS("EXISTS", "k"); got != ":0" {
		t.Fatalf("target got the key: %s", got)
	}
}
