// Golden tests for the reply formatters against real redis-cli output.
//
// How the goldens were captured: testdata/capture_format.sh ran inside the
// official redis:8.4.8 Docker image (redis-cli 8.4.8) against a
// redis-server 8.4.8 on a scratch port. For every case it recorded the raw
// reply bytes of the command in RESP2 and in RESP3 (read straight off a
// socket after HELLO 3 for the latter), then redis-cli's stdout, stderr
// and exit code for "-2/-3" combined with --no-raw, --raw, --csv, --json
// and --quoted-json. All bytes are base64 in testdata/format.golden.
//
// The test decodes each captured reply with resp.Reader, formats it with
// our Formatter and compares with what redis-cli printed. Because the reply
// bytes come from the same run, the comparison does not depend on how
// DistCache answers the command.
package cli

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// goldenCase is one command of testdata/format.golden.
type goldenCase struct {
	name  string
	cmd   string
	reply map[string][]byte // "resp2"/"resp3" -> raw reply bytes
	out   map[string][]byte // mode flags ("-3 --csv") -> stdout
	err   map[string][]byte // mode flags -> stderr
}

// loadGolden parses testdata/format.golden.
func loadGolden(t *testing.T, path string) []*goldenCase {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() // read-only
	var cases []*goldenCase
	var cur *goldenCase
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if name, ok := strings.CutPrefix(line, "### "); ok {
			cur = &goldenCase{name: name, reply: map[string][]byte{}, out: map[string][]byte{}, err: map[string][]byte{}}
			cases = append(cases, cur)
			continue
		}
		key, val, ok := strings.Cut(line, ": ")
		if cur == nil || !ok {
			continue
		}
		if key == "cmd" {
			cur.cmd = val
			continue
		}
		data, err := base64.StdEncoding.DecodeString(val)
		if err != nil {
			continue // rc lines and other plain text
		}
		switch {
		case key == "resp2" || key == "resp3":
			cur.reply[key] = data
		case strings.HasPrefix(key, "out "):
			cur.out[strings.TrimPrefix(key, "out ")] = data
		case strings.HasPrefix(key, "err "):
			cur.err[strings.TrimPrefix(key, "err ")] = data
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return cases
}

// modeFromFlags maps the capture's flag strings to an output mode.
func modeFromFlags(flags string) OutputMode {
	switch {
	case strings.HasSuffix(flags, "--raw") && !strings.HasSuffix(flags, "--no-raw"):
		return OutputRaw
	case strings.HasSuffix(flags, "--csv"):
		return OutputCSV
	case strings.HasSuffix(flags, "--quoted-json"):
		return OutputQuotedJSON
	case strings.HasSuffix(flags, "--json"):
		return OutputJSON
	}
	return OutputStandard
}

// decodeReply parses one RESP reply.
func decodeReply(t *testing.T, b []byte) resp.Value {
	t.Helper()
	r := resp.NewReader(bytes.NewReader(b), 0)
	v, err := r.ReadValue()
	if err != nil {
		t.Fatalf("decode %q: %v", b, err)
	}
	return v
}

// knownDivergences lists golden outputs we deliberately do not reproduce.
var knownDivergences = map[string]string{
	// redis-cli 8.4.8 prints "Unknown reply type: 13" and exits 1 on a
	// RESP3 big number; we print the number.
	"lua-bignum -3": "big numbers are printed instead of aborting",
}

func TestFormatGolden(t *testing.T) {
	cases := loadGolden(t, "testdata/format.golden")
	if len(cases) < 30 {
		t.Fatalf("only %d golden cases loaded", len(cases))
	}
	compared := 0
	defer func() {
		if compared < 300 {
			t.Errorf("only %d outputs compared", compared)
		}
	}()
	for _, c := range cases {
		if c.name == "end" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			for flags, want := range c.out {
				proto := "resp2"
				if strings.HasPrefix(flags, "-3") {
					proto = "resp3"
				}
				if _, skip := knownDivergences[c.name+" "+flags[:2]]; skip {
					continue
				}
				if len(c.err[flags]) > 0 {
					t.Errorf("%s: unexpected stderr in golden: %q", flags, c.err[flags])
					continue
				}
				v := decodeReply(t, c.reply[proto])
				got := NewFormatter(modeFromFlags(flags)).Format(v)
				compared++
				if got != string(want) {
					t.Errorf("%s (%s)\n got: %q\nwant: %q", flags, c.cmd, got, want)
				}
			}
		})
	}
}

// TestFormatBigNumber pins our deliberate rendering of RESP3 big numbers.
func TestFormatBigNumber(t *testing.T) {
	v := decodeReply(t, []byte("(12345678901234567890\r\n"))
	tests := []struct {
		mode OutputMode
		want string
	}{
		{OutputStandard, "(big number) 12345678901234567890\n"},
		{OutputRaw, "12345678901234567890\n"},
		{OutputCSV, "12345678901234567890\n"},
		{OutputJSON, "12345678901234567890\n"},
	}
	for _, tt := range tests {
		if got := NewFormatter(tt.mode).Format(v); got != tt.want {
			t.Errorf("mode %d: got %q, want %q", tt.mode, got, tt.want)
		}
	}
}

// TestFormatRawDelimiters checks -d (between elements) and -D (after each
// reply), captured as `redis-cli --raw -d , -D '|' -r 2 lrange l 0 -1`,
// which printed "a,b,c|a,b,c|".
func TestFormatRawDelimiters(t *testing.T) {
	f := NewFormatter(OutputRaw)
	f.BulkDelimiter, f.ReplyDelimiter = ",", "|"
	v := decodeReply(t, []byte("*3\r\n$1\r\na\r\n$1\r\nb\r\n$1\r\nc\r\n"))
	if got := f.Format(v) + f.Format(v); got != "a,b,c|a,b,c|" {
		t.Errorf("got %q", got)
	}
}

// TestFormatMapEmptyValue: captured with `redis-cli -3 --no-raw` and
// `--raw` on a Lua map whose value is an empty array.
func TestFormatMapEmptyValue(t *testing.T) {
	v := decodeReply(t, []byte("%1\r\n$1\r\nk\r\n*0\r\n"))
	if got := NewFormatter(OutputStandard).Format(v); got != "1# \"k\" => (empty array)\n" {
		t.Errorf("standard: got %q", got)
	}
	if got := NewFormatter(OutputRaw).Format(v); got != "k \n" {
		t.Errorf("raw: got %q", got)
	}
}

// TestFormatJSONEscapes: captured with --json and --quoted-json on the Lua
// string 'sl/ash ff\f q"'.
func TestFormatJSONEscapes(t *testing.T) {
	v := decodeReply(t, []byte("$13\r\nsl/ash ff\f q\"\r\n"))
	if got := NewFormatter(OutputJSON).Format(v); got != `"sl/ash ff\f q\""`+"\n" {
		t.Errorf("json: got %q", got)
	}
	if got := NewFormatter(OutputQuotedJSON).Format(v); got != `"sl/ash ff\\x0c q\\""`+"\n" {
		t.Errorf("quoted-json: got %q", got)
	}
}

func TestPrintsRaw(t *testing.T) {
	tests := []struct {
		args []string
		want bool
	}{
		{[]string{"INFO"}, true},
		{[]string{"info", "server"}, true},
		{[]string{"client", "LIST"}, true},
		{[]string{"client", "getname"}, false},
		{[]string{"memory", "doctor"}, true},
		{[]string{"latency", "doctor"}, false}, // needs exactly 3 args
		{[]string{"latency", "graph", "command"}, true},
		{[]string{"get", "info"}, false},
	}
	for _, tt := range tests {
		if got := printsRaw(tt.args); got != tt.want {
			t.Errorf("printsRaw(%q) = %v, want %v", tt.args, got, tt.want)
		}
	}
}
