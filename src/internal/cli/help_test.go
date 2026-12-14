// Golden tests for help, hints and completion.
//
// How the goldens were captured: testdata/capture_help.sh ran inside the
// redis:8.4.8 image against redis-server 8.4.8. For each case it saved the
// raw RESP2 reply of COMMAND DOCS <commands> and what redis-cli 8.4.8
// printed for "help <case>" in interactive mode with stdin piped (so no
// prompt). The expected hints are the grey texts redis-cli drew in a
// pseudo-terminal session (`script`, 80 columns) while the same lines were
// typed; see TestHint.
package cli

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"os"
	"strconv"
	"strings"
	"testing"
)

// helpGolden is one case of testdata/help.golden.
type helpGolden struct {
	name string
	docs []byte
	out  []byte
}

// loadHelpGolden parses testdata/help.golden.
func loadHelpGolden(t *testing.T) []helpGolden {
	t.Helper()
	f, err := os.Open("testdata/help.golden")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() // read-only
	var cases []helpGolden
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4<<20), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		if name, ok := strings.CutPrefix(line, "### "); ok {
			if name != "end" {
				cases = append(cases, helpGolden{name: name})
			}
			continue
		}
		key, val, ok := strings.Cut(line, ": ")
		if !ok || len(cases) == 0 {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(val)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		switch key {
		case "docs":
			cases[len(cases)-1].docs = data
		case "out":
			cases[len(cases)-1].out = data
		}
	}
	return cases
}

func TestHelpGolden(t *testing.T) {
	cases := loadHelpGolden(t)
	if len(cases) < 10 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := ParseCommandDocs(decodeReply(t, c.docs))
			var buf bytes.Buffer
			h.WriteHelp(&buf, strings.Fields(c.name))
			// Deliberate difference: redis-cli prints a C "(null)" as the
			// syntax of a command without arguments; we print nothing.
			want := strings.ReplaceAll(string(c.out), " \x1b[90m(null)\x1b[0m", "")
			if buf.String() != want {
				t.Errorf("\n got %q\nwant %q", buf.String(), want)
			}
		})
	}
}

// docsIndex merges the COMMAND DOCS replies of every golden case.
func docsIndex(t *testing.T) *HelpIndex {
	t.Helper()
	var elems []byte
	n := 0
	for _, c := range loadHelpGolden(t) {
		v := decodeReply(t, c.docs)
		n += len(v.Elems)
		// Re-encoding is not needed: the docs replies are flat arrays, so
		// their bodies can be concatenated under one new header.
		body := c.docs[bytes.Index(c.docs, []byte("\r\n"))+2:]
		elems = append(elems, body...)
	}
	header := []byte("*" + strconv.Itoa(n) + "\r\n")
	return ParseCommandDocs(decodeReply(t, append(header, elems...)))
}

// TestHint checks the hints against what redis-cli 8.4.8 drew for the
// same input (before truncation to the terminal width).
func TestHint(t *testing.T) {
	h := docsIndex(t)
	for _, tt := range hintCases() {
		if got := h.Hint(tt.line); got != tt.want {
			t.Errorf("Hint(%q)\n got %q\nwant %q", tt.line, got, tt.want)
		}
	}
}

// hintCases are typed lines and the hints redis-cli 8.4.8 drew for them
// against redis-server 8.4.8.
func hintCases() []struct{ line, want string } {
	setArgs := "key value [NX|XX|IFEQ ifeq-value|IFNE ifne-value|IFDEQ ifdeq-digest|IFDNE ifdne-digest] [GET] [EX seconds|PX milliseconds|EXAT unix-time-seconds|PXAT unix-time-milliseconds|KEEPTTL]"
	return []struct{ line, want string }{
		{"set", ""},
		{"set ", setArgs},
		{"set k", " " + setArgs},
		{"set k ", strings.TrimPrefix(setArgs, "key ")},
		{"set k v", " " + strings.TrimPrefix(setArgs, "key ")},
		{"select ", "index"},
		{"select 2", " index"},
		{"get ", "key"},
		{"get nope", " key"},
		{"lrange ", "key start stop"},
		{"lrange mylist ", "start stop"},
		{"lrange mylist 0 ", "stop"},
		{"lrange mylist 0 -1", " stop"},
		{"blpop ", "key [key ...] timeout"},
		{"blpop nolist ", "[key ...] timeout"},
		{"blpop nolist 0", " [key ...] timeout"},
		{"auth ", "[username] password"},
		{"auth secret", " [username] password"},
		{"subscribe ", "channel [channel ...]"},
		{"subscribe ch", " channel [channel ...]"},
		{"echo hello", " message"},
		{"hgetall myhash", " key"},
		{"config get ", "parameter [parameter ...]"},
		{"nosuchcommand ", ""},
		{`get "unbalanced`, ""},
	}
}

func TestComplete(t *testing.T) {
	h := docsIndex(t)
	if got := h.Complete("pfc"); len(got) != 1 || got[0] != "PFCOUNT" {
		t.Errorf("pfc: %q", got)
	}
	if got := h.Complete("PF"); len(got) != 5 {
		t.Errorf("PF: %q", got)
	}
	if got := h.Complete("config g"); len(got) != 1 || got[0] != "CONFIG GET" {
		t.Errorf("config g: %q", got)
	}
	// redis-cli offers help topics (groups first) after "help ".
	got := h.Complete("help ")
	if len(got) == 0 || got[0] != "help @connection" {
		t.Errorf("help: %q", got)
	}
	if got := h.Complete("help hgeta"); len(got) != 1 || got[0] != "help HGETALL" {
		t.Errorf("help hgeta: %q", got)
	}
	if got := h.Complete("zz"); got != nil {
		t.Errorf("zz: %q", got)
	}
}

func TestHelpOverview(t *testing.T) {
	var buf bytes.Buffer
	(&HelpIndex{}).WriteHelp(&buf, nil)
	if !strings.HasPrefix(buf.String(), "distcache-cli "+Version+"\nTo get help about DistCache commands type:\n") {
		t.Errorf("got %q", buf.String())
	}
	buf.Reset()
	(&HelpIndex{}).WriteHelp(&buf, []string{"nosuchcommand"})
	if buf.String() != "\r\n" {
		t.Errorf("unknown command: %q", buf.String())
	}
}

func TestIsPrivateCommand(t *testing.T) {
	tests := []struct {
		line string
		want bool
	}{
		{"auth secret", true},
		{"AUTH user secret", true},
		{"hello 3 AUTH u p", true},
		{"hello 3", false},
		{"acl setuser bob on >pw", true},
		{"acl list", false},
		{"config set requirepass x", true},
		{"config set maxmemory 1mb", false},
		{"migrate h 1 k 0 5 AUTH pw", true},
		{"3 auth x", true},
		{"get auth", false},
	}
	for _, tt := range tests {
		if got := isPrivateCommand(tt.line); got != tt.want {
			t.Errorf("isPrivateCommand(%q) = %v", tt.line, got)
		}
	}
}
