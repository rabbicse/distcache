// Help and hints built from DistCache's own COMMAND DOCS, checked against
// what redis-cli 8.4.8 showed with redis-server 8.4.8's (testdata/help.golden
// and hintCases).
package cli

import (
	"bytes"
	"strings"
	"testing"
)

// serverHelpIndex loads the help index from an in-process DistCache's
// COMMAND DOCS, as interactive mode does at startup, over RESP2 or RESP3.
func serverHelpIndex(t *testing.T, resp3 bool) *HelpIndex {
	t.Helper()
	_, c := startServer(t, nil)
	if resp3 {
		if v := c.DoS("HELLO", "3"); v[0] != '%' {
			t.Fatalf("HELLO 3: %s", v)
		}
	}
	v, err := c.Do("COMMAND", "DOCS")
	if err != nil {
		t.Fatal(err)
	}
	h := ParseCommandDocs(v)
	if h.Len() < 200 {
		t.Fatalf("only %d commands documented", h.Len())
	}
	return h
}

// TestHintAgainstServer checks the argument hints against DistCache are the
// ones redis-cli 8.4.8 drew against Redis: while "SET key value" is being
// typed the hint shows the value (still being typed) and the SET options,
// and so on.
func TestHintAgainstServer(t *testing.T) {
	for _, resp3 := range []bool{false, true} {
		h := serverHelpIndex(t, resp3)
		if got, want := h.Hint("SET key value"), " value [NX|XX|IFEQ ifeq-value|IFNE ifne-value|IFDEQ ifdeq-digest|IFDNE ifdne-digest] [GET] [EX seconds|PX milliseconds|EXAT unix-time-seconds|PXAT unix-time-milliseconds|KEEPTTL]"; got != want {
			t.Errorf("resp3=%v Hint(SET key value)\n got %q\nwant %q", resp3, got, want)
		}
		for _, tt := range hintCases() {
			if got := h.Hint(tt.line); got != tt.want {
				t.Errorf("resp3=%v Hint(%q)\n got %q\nwant %q", resp3, tt.line, got, tt.want)
			}
		}
	}
}

// TestHelpAgainstServer checks "help <command>" against DistCache prints
// what redis-cli 8.4.8 printed against Redis: syntax, summary, since and
// group.
func TestHelpAgainstServer(t *testing.T) {
	h := serverHelpIndex(t, false)
	for _, c := range loadHelpGolden(t) {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			h.WriteHelp(&buf, strings.Fields(c.name))
			// As in TestHelpGolden: no C "(null)" syntax for a command
			// without arguments.
			want := strings.ReplaceAll(string(c.out), " \x1b[90m(null)\x1b[0m", "")
			if buf.String() != want {
				t.Errorf("\n got %q\nwant %q", buf.String(), want)
			}
		})
	}
}
