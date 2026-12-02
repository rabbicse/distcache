// Tests for the line-editor state machine, fed with the byte sequences a
// terminal sends. Expected screen output for hints, reverse search and
// redraws comes from redis-cli 8.4.8 sessions recorded in a pseudo-terminal
// (80 columns) with `script`; see src/internal/cli/testdata.

package term

import (
	"strings"
	"testing"
)

// feed sends every byte of input and returns the concatenated output and
// the last result.
func feed(e *Editor, input string) (string, Result) {
	var out strings.Builder
	var last Result
	for i := 0; i < len(input); i++ {
		last = e.Feed(input[i])
		out.Write(last.Output)
		if last.Done || last.EOF || last.Interrupted {
			break
		}
	}
	return out.String(), last
}

func TestEditorTypeAndEnter(t *testing.T) {
	e := &Editor{}
	if got := string(e.Start("> ")); got != "> " {
		t.Fatalf("start output %q", got)
	}
	out, res := feed(e, "ping\r")
	if !res.Done || res.Line != "ping" {
		t.Fatalf("got %+v", res)
	}
	// No hints: characters appended at the end are echoed directly.
	if out != "ping\r\n" {
		t.Errorf("output %q", out)
	}
}

func TestEditorLineFeedAlsoEnds(t *testing.T) {
	e := &Editor{}
	e.Start("> ")
	if _, res := feed(e, "get k\n"); !res.Done || res.Line != "get k" {
		t.Fatalf("got %+v", res)
	}
}

// hintFor mimics the CLI's hint for SELECT and GET.
func hintFor(line string) string {
	switch line {
	case "select ":
		return "index"
	case "select 2":
		return " index"
	}
	return ""
}

// TestEditorHintRendering matches the redraws redis-cli wrote while
// "select 2" was typed at the 127.0.0.1:7499> prompt.
func TestEditorHintRendering(t *testing.T) {
	e := &Editor{Width: 80, Hint: hintFor}
	e.Start("127.0.0.1:7499> ")
	out, _ := feed(e, "select ")
	want := "\r\x1b[0K127.0.0.1:7499> select \x1b[0;90;49mindex\x1b[0m\r\x1b[23C"
	if !strings.HasSuffix(out, want) {
		t.Errorf("after 'select ':\n got %q\nwant suffix %q", out, want)
	}
	out, res := feed(e, "2\r")
	want = "\r\x1b[0K127.0.0.1:7499> select 2\x1b[0;90;49m index\x1b[0m\r\x1b[24C" +
		"\r\x1b[0K127.0.0.1:7499> select 2\r\x1b[24C\r\n"
	if out != want || res.Line != "select 2" {
		t.Errorf("after '2\\r':\n got %q\nwant %q", out, want)
	}
}

// TestEditorHintTruncated: the hint is cut at the terminal's right edge,
// as captured for "set " on an 80-column terminal.
func TestEditorHintTruncated(t *testing.T) {
	full := "key value [NX|XX|IFEQ ifeq-value|IFNE ifne-value|IFDEQ ifdeq-digest|IFDNE ifdne-digest] [GET]"
	e := &Editor{Width: 80, Hint: func(string) string { return full }}
	e.Start("127.0.0.1:7499> ")
	out, _ := feed(e, "set ")
	want := "\r\x1b[0K127.0.0.1:7499> set \x1b[0;90;49mkey value [NX|XX|IFEQ ifeq-value|IFNE ifne-value|IFDEQ ifdeq\x1b[0m\r\x1b[20C"
	if !strings.HasSuffix(out, want) {
		t.Errorf("got %q\nwant suffix %q", out, want)
	}
}

func TestEditorCursorKeys(t *testing.T) {
	tests := []struct {
		name, input, line string
		cursor            int
	}{
		{"left and insert", "get abc\x1b[D\x1b[DX", "get aXbc", 6},
		{"right", "abc\x1b[D\x1b[D\x1b[C", "abc", 2},
		{"ss3 arrows", "abc\x1bOD\x1bODZ", "aZbc", 2},
		{"ctrl-a", "abc\x01X", "Xabc", 1},
		{"ctrl-e", "abc\x01\x05X", "abcX", 4},
		{"home end", "abc\x1b[HX\x1b[FY", "XabcY", 5},
		{"home end tilde", "abc\x1b[1~X\x1b[4~Y", "XabcY", 5},
		{"ctrl-b ctrl-f", "abc\x02\x02\x06X", "abXc", 3},
		{"backspace", "abc\x7f", "ab", 2},
		{"ctrl-h", "abc\x08", "ab", 2},
		{"backspace at start", "abc\x01\x7f", "abc", 0},
		{"delete key", "abc\x01\x1b[3~", "bc", 0},
		{"ctrl-d deletes", "abc\x01\x04", "bc", 0},
		{"ctrl-k", "hello world\x01\x1b[C\x1b[C\x0b", "he", 2},
		{"ctrl-u", "hello world\x15", "", 0},
		{"ctrl-w", "get aXbc\x17", "get ", 4},
		{"ctrl-w trailing spaces", "set key  \x17", "set ", 4},
		{"ctrl-t", "ab\x02\x14", "ba", 1},
		{"left at start", "\x1b[Da", "a", 1},
		{"unknown sequence ignored", "a\x1b[5~b", "ab", 2},
		{"other control keys ignored", "a\x0fb", "ab", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &Editor{}
			e.Start("> ")
			_, res := feed(e, tt.input)
			if res.Done {
				t.Fatal("line ended early")
			}
			if e.Line() != tt.line || e.Cursor() != tt.cursor {
				t.Errorf("line %q cursor %d, want %q cursor %d", e.Line(), e.Cursor(), tt.line, tt.cursor)
			}
		})
	}
}

// TestEditorCursorRendering matches redis-cli's redraw after two Left
// presses on "get abc": the cursor column moves from 23 to 21.
func TestEditorCursorRendering(t *testing.T) {
	e := &Editor{Width: 80, Hint: func(string) string { return "" }}
	e.Start("127.0.0.1:7499> ")
	feed(e, "get abc")
	out, _ := feed(e, "\x1b[D\x1b[D")
	want := "\r\x1b[0K127.0.0.1:7499> get abc\r\x1b[22C\r\x1b[0K127.0.0.1:7499> get abc\r\x1b[21C"
	if out != want {
		t.Errorf("got %q\nwant %q", out, want)
	}
}

func TestEditorUTF8(t *testing.T) {
	e := &Editor{}
	e.Start("> ")
	_, res := feed(e, "set k \xc3\xa9t\xc3\xa9 \xe6\x97\xa5\xe6\x9c\xac\x1b[D\x7f\r")
	if !res.Done || res.Line != "set k été 本" {
		t.Fatalf("got %+v", res)
	}
	// A partial sequence produces no output and no change.
	e.Start("> ")
	if r := e.Feed(0xe6); len(r.Output) != 0 || e.Line() != "" {
		t.Errorf("partial rune: %+v line %q", r, e.Line())
	}
	e.Feed(0x97)
	e.Feed(0xa5)
	if e.Line() != "日" || e.Cursor() != 1 {
		t.Errorf("line %q cursor %d", e.Line(), e.Cursor())
	}
}

func TestEditorCtrlCAndCtrlD(t *testing.T) {
	e := &Editor{}
	e.Start("> ")
	out, res := feed(e, "abc\x03")
	if !res.Interrupted || e.Line() != "" {
		t.Fatalf("ctrl-c: %+v line %q", res, e.Line())
	}
	if !strings.HasSuffix(out, "> abc\r\x1b[5C^C\r\n") {
		t.Errorf("ctrl-c output %q", out)
	}
	e.Start("> ")
	out, res = feed(e, "\x04")
	if !res.EOF || out != "\r\n" {
		t.Errorf("ctrl-d on empty line: %+v %q", res, out)
	}
}

func TestEditorCtrlL(t *testing.T) {
	e := &Editor{}
	e.Start("> ")
	out, _ := feed(e, "ab\x0c")
	if !strings.HasPrefix(strings.TrimPrefix(out, "ab"), "\x1b[H\x1b[2J\r\x1b[0K> ab") {
		t.Errorf("got %q", out)
	}
}

func TestEditorHistory(t *testing.T) {
	h := NewHistory("")
	h.Add("first")
	h.Add("second")
	e := &Editor{History: h}
	e.Start("> ")
	feed(e, "draft")
	feed(e, "\x1b[A")
	if e.Line() != "second" {
		t.Fatalf("up: %q", e.Line())
	}
	feed(e, "\x10") // Ctrl-P
	if e.Line() != "first" {
		t.Fatalf("ctrl-p: %q", e.Line())
	}
	feed(e, "\x1b[A") // no older entry: stays
	if e.Line() != "first" {
		t.Fatalf("up past oldest: %q", e.Line())
	}
	feed(e, "\x1b[B\x0e") // Down, Ctrl-N
	if e.Line() != "draft" {
		t.Fatalf("back to draft: %q", e.Line())
	}
	feed(e, "\x1b[B")
	if e.Line() != "draft" {
		t.Fatalf("down past newest: %q", e.Line())
	}
	feed(e, "\x1b[A!")
	_, res := feed(e, "\r")
	if res.Line != "second!" {
		t.Fatalf("edited entry: %q", res.Line)
	}
}

// TestEditorReverseSearch matches redis-cli's Ctrl-R screen: the query in
// bold inside the match, the cursor after it, and Enter running the match.
func TestEditorReverseSearch(t *testing.T) {
	h := NewHistory("")
	h.Add("echo hello")
	h.Add("ping")
	e := &Editor{Width: 80, History: h, Hint: func(string) string { return "" }}
	e.Start("127.0.0.1:7499> ")
	out, _ := feed(e, "\x12")
	if out != "\r\x1b[0K(reverse-i-search): \r\x1b[20C" {
		t.Errorf("ctrl-r: %q", out)
	}
	out, _ = feed(e, "e")
	if out != "\r\x1b[0K(reverse-i-search): \x1b[0m\x1b[1me\x1b[0mcho hello\r\x1b[21C" {
		t.Errorf("'e': %q", out)
	}
	out, _ = feed(e, "c")
	if out != "\r\x1b[0K(reverse-i-search): \x1b[0m\x1b[1mec\x1b[0mho hello\r\x1b[22C" {
		t.Errorf("'ec': %q", out)
	}
	out, res := feed(e, "\r")
	if !res.Done || res.Line != "echo hello" {
		t.Fatalf("enter: %+v", res)
	}
	if out != "\r\x1b[0K127.0.0.1:7499> echo hello\r\x1b[26C\r\n" {
		t.Errorf("enter output: %q", out)
	}
}

func TestEditorReverseSearchOlderAndCancel(t *testing.T) {
	h := NewHistory("")
	h.Add("get a1")
	h.Add("get a2")
	h.Add("ping")
	e := &Editor{History: h}
	e.Start("> ")
	feed(e, "orig\x12get")
	feed(e, "\x12") // next older match
	feed(e, "\x1b[C")
	if e.Line() != "get a1" {
		t.Fatalf("older match then arrow: %q", e.Line())
	}
	e.Start("> ")
	feed(e, "orig\x12get\x07") // Ctrl-G cancels
	if e.Line() != "orig" {
		t.Fatalf("cancel: %q", e.Line())
	}
	e.Start("> ")
	feed(e, "orig\x12zzz\x7f\x7f\x7fpi\x01") // Ctrl-A accepts and moves
	if e.Line() != "ping" || e.Cursor() != 0 {
		t.Fatalf("accept with ctrl-a: %q %d", e.Line(), e.Cursor())
	}
}

// TestEditorCompletion follows redis-cli: Tab shows the first candidate
// (upper-case command names), further Tabs cycle, a new key accepts.
func TestEditorCompletion(t *testing.T) {
	complete := func(line string) []string {
		if strings.EqualFold(line, "hge") {
			return []string{"HGET", "HGETALL", "HGETDEL"}
		}
		return nil
	}
	e := &Editor{Width: 80, Complete: complete, Hint: func(string) string { return "" }}
	e.Start("127.0.0.1:7499> ")
	feed(e, "hge")
	out, _ := feed(e, "\t")
	if out != "\r\x1b[0K127.0.0.1:7499> HGET\r\x1b[20C" {
		t.Errorf("first tab: %q", out)
	}
	out, _ = feed(e, "\t")
	if out != "\r\x1b[0K127.0.0.1:7499> HGETALL\r\x1b[23C" {
		t.Errorf("second tab: %q", out)
	}
	feed(e, " k")
	if e.Line() != "HGETALL k" {
		t.Errorf("accepted: %q", e.Line())
	}

	e.Start("> ")
	feed(e, "hge\t\t\t\t") // past the last candidate: the original line
	feed(e, "x")
	if e.Line() != "hgex" {
		t.Errorf("wrapped to original: %q", e.Line())
	}
	e.Start("> ")
	feed(e, "hge\t\x1b")
	feed(e, "q") // a lone Escape cancels; the next key is ignored as Alt-q
	if e.Line() != "hge" {
		t.Errorf("escape: %q", e.Line())
	}
	e.Start("> ")
	feed(e, "hge\t\x1b[D")
	if e.Line() != "HGET" || e.Cursor() != 3 {
		t.Errorf("arrow accepts: %q %d", e.Line(), e.Cursor())
	}
	e.Start("> ")
	if out, _ := feed(e, "zz\t"); !strings.HasSuffix(out, "\x07") {
		t.Errorf("no completion should beep: %q", out)
	}
}

func TestEditorMask(t *testing.T) {
	e := &Editor{Mask: true}
	out := string(e.Start("Please input password: "))
	o, res := feed(e, "pw\r")
	out += o
	if out != "Please input password: **\r\n" || res.Line != "pw" {
		t.Errorf("got %q %+v", out, res)
	}
}

// TestEditorHorizontalScroll: a line wider than the terminal scrolls so
// the cursor stays on screen.
func TestEditorHorizontalScroll(t *testing.T) {
	e := &Editor{Width: 20, Hint: func(string) string { return "" }}
	e.Start("> ")
	out, _ := feed(e, strings.Repeat("a", 30))
	last := out[strings.LastIndex(out, "\r\x1b[0K"):]
	want := "\r\x1b[0K> " + strings.Repeat("a", 17) + "\r\x1b[19C"
	if last != want {
		t.Errorf("got %q\nwant %q", last, want)
	}
	if e.Line() != strings.Repeat("a", 30) {
		t.Errorf("line %q", e.Line())
	}
}

func TestHistoryLoadSave(t *testing.T) {
	path := t.TempDir() + "/hist"
	h := NewHistory(path)
	h.Limit = 3
	for _, l := range []string{"a", "b", "b", "", "auth secret", "c", "d"} {
		h.Add(l)
	}
	h.Private = func(l string) bool { return strings.HasPrefix(l, "auth ") }
	if h.Len() != 3 || h.At(1) != "d" || h.At(3) != "auth secret" {
		t.Fatalf("entries: len %d newest %q", h.Len(), h.At(1))
	}
	if err := h.Save(); err != nil {
		t.Fatal(err)
	}
	g := NewHistory(path)
	if err := g.Load(); err != nil {
		t.Fatal(err)
	}
	if g.Len() != 2 || g.At(1) != "d" || g.At(2) != "c" {
		t.Fatalf("reloaded %d entries", g.Len())
	}
	devNull := NewHistory("/dev/null")
	devNull.Add("x")
	if err := devNull.Save(); err != nil {
		t.Fatal(err)
	}
	if err := NewHistory(path + ".missing").Load(); err != nil {
		t.Fatalf("missing file: %v", err)
	}
}

func TestDisplayWidthSkipsEscapes(t *testing.T) {
	if got := displayWidth("\x1b[1mab\x1b[0mé"); got != 3 {
		t.Errorf("got %d", got)
	}
}
