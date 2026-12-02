// Package term provides the terminal support distcache-cli needs without
// outside packages: switching the terminal into raw mode on Linux, macOS
// and Windows, querying its width, and a line editor in the style of
// linenoise (the editor redis-cli uses).
//
// The editor in this file is a pure state machine. It is fed the bytes the
// terminal sends, one at a time, and answers with the bytes to write back
// and whether a line is complete. It never touches a file descriptor, so
// it can be tested with plain byte sequences.
package term

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Key codes the editor reacts to.
const (
	keyCtrlA     = 1
	keyCtrlB     = 2
	keyCtrlC     = 3
	keyCtrlD     = 4
	keyCtrlE     = 5
	keyCtrlF     = 6
	keyCtrlG     = 7
	keyCtrlH     = 8
	keyTab       = 9
	keyLineFeed  = 10
	keyCtrlK     = 11
	keyCtrlL     = 12
	keyEnter     = 13
	keyCtrlN     = 14
	keyCtrlP     = 16
	keyCtrlR     = 18
	keyCtrlT     = 20
	keyCtrlU     = 21
	keyCtrlW     = 23
	keyEscape    = 27
	keyBackspace = 127
)

// Terminal control sequences the editor writes.
const (
	seqClearScreen = "\x1b[H\x1b[2J"
	seqEraseLine   = "\x1b[0K"
	seqHintStart   = "\x1b[0;90;49m" // grey, as linenoise draws redis-cli hints
	seqReset       = "\x1b[0m"
	seqBold        = "\x1b[1m"
	bell           = "\x07"
	searchPrompt   = "(reverse-i-search): "
)

// Result is the editor's answer to one input byte.
type Result struct {
	// Output is what to write to the terminal.
	Output []byte
	// Done is set when Enter completed Line.
	Done bool
	// Line is the completed line when Done is set.
	Line string
	// EOF is set when Ctrl-D was pressed on an empty line.
	EOF bool
	// Interrupted is set when Ctrl-C cleared the line.
	Interrupted bool
}

// Editor edits one line at a time. Configure the exported fields, call
// Start for each new line and Feed every byte read from the terminal.
type Editor struct {
	// Width is the terminal width in columns; 0 means 80.
	Width int
	// History supplies Up/Down and Ctrl-R; nil disables both.
	History *History
	// Complete returns the completions of the whole line for Tab.
	Complete func(line string) []string
	// Hint returns grey text shown after the line; nil disables hints.
	Hint func(line string) string
	// Mask shows every character as '*' (password entry).
	Mask bool

	prompt string
	buf    []rune
	pos    int

	// Partial input: a UTF-8 sequence or an escape sequence in progress.
	pendingUTF8 []byte
	escape      []byte
	inEscape    bool

	// History browsing: index 0 is the line being edited, n the n-th
	// newest history entry. draft keeps the edited line while browsing.
	historyIndex int
	draft        []rune

	// Tab completion: the candidates, which one is shown (len means the
	// original line) and the line before completion started.
	completions   []string
	completionIdx int
	completing    bool
	original      []rune

	// Reverse search state.
	searching   bool
	query       []rune
	searchIndex int // history index of the current match, or -1
}

// Start begins a new line with prompt and returns the bytes to write.
func (e *Editor) Start(prompt string) []byte {
	e.prompt = prompt
	e.buf = e.buf[:0]
	e.pos = 0
	e.pendingUTF8 = e.pendingUTF8[:0]
	e.inEscape = false
	e.escape = e.escape[:0]
	e.historyIndex = 0
	e.draft = nil
	e.completing = false
	e.searching = false
	return []byte(prompt)
}

// Line returns the current contents of the line.
func (e *Editor) Line() string { return string(e.buf) }

// Cursor returns the cursor position in runes.
func (e *Editor) Cursor() int { return e.pos }

// Feed processes one input byte.
func (e *Editor) Feed(b byte) Result {
	if e.inEscape {
		return e.feedEscape(b)
	}
	if len(e.pendingUTF8) > 0 || b >= 0x80 {
		e.pendingUTF8 = append(e.pendingUTF8, b)
		if !utf8.FullRune(e.pendingUTF8) {
			return Result{}
		}
		r, _ := utf8.DecodeRune(e.pendingUTF8)
		e.pendingUTF8 = e.pendingUTF8[:0]
		return e.feedRune(r)
	}
	return e.feedRune(rune(b))
}

// feedRune processes one decoded key.
func (e *Editor) feedRune(r rune) Result {
	if e.completing {
		if res, handled := e.feedCompletion(r); handled {
			return res
		}
	}
	if e.searching {
		if res, handled := e.feedSearch(r); handled {
			return res
		}
	}
	switch r {
	case keyEnter, keyLineFeed:
		return e.finish()
	case keyCtrlC:
		e.pos = len(e.buf)
		out := e.render(false)
		out = append(out, "^C\r\n"...)
		e.buf, e.pos = e.buf[:0], 0
		return Result{Output: out, Interrupted: true}
	case keyCtrlD:
		if len(e.buf) == 0 {
			return Result{Output: []byte("\r\n"), EOF: true}
		}
		return e.deleteAt(e.pos)
	case keyTab:
		return e.startCompletion()
	case keyEscape:
		e.inEscape = true
		e.escape = e.escape[:0]
		return Result{}
	case keyBackspace, keyCtrlH:
		if e.pos == 0 {
			return Result{}
		}
		e.pos--
		return e.deleteAt(e.pos)
	case keyCtrlA:
		return e.moveTo(0)
	case keyCtrlE:
		return e.moveTo(len(e.buf))
	case keyCtrlB:
		return e.moveTo(e.pos - 1)
	case keyCtrlF:
		return e.moveTo(e.pos + 1)
	case keyCtrlP:
		return e.historyStep(1)
	case keyCtrlN:
		return e.historyStep(-1)
	case keyCtrlK:
		e.buf = e.buf[:e.pos]
		return e.refresh()
	case keyCtrlU:
		e.buf, e.pos = e.buf[:0], 0
		return e.refresh()
	case keyCtrlW:
		start := e.pos
		for start > 0 && e.buf[start-1] == ' ' {
			start--
		}
		for start > 0 && e.buf[start-1] != ' ' {
			start--
		}
		e.buf = append(e.buf[:start], e.buf[e.pos:]...)
		e.pos = start
		return e.refresh()
	case keyCtrlT:
		if e.pos > 0 && e.pos < len(e.buf) {
			e.buf[e.pos-1], e.buf[e.pos] = e.buf[e.pos], e.buf[e.pos-1]
			if e.pos < len(e.buf)-1 {
				e.pos++
			}
		}
		return e.refresh()
	case keyCtrlL:
		res := e.refresh()
		res.Output = append([]byte(seqClearScreen), res.Output...)
		return res
	case keyCtrlR:
		if e.History == nil {
			return Result{}
		}
		e.searching = true
		e.query = e.query[:0]
		e.searchIndex = -1
		e.original = append(e.original[:0], e.buf...)
		return Result{Output: e.renderSearch()}
	}
	if r < 0x20 {
		return Result{} // other control keys are ignored
	}
	return e.insert(r)
}

// insert adds r at the cursor.
func (e *Editor) insert(r rune) Result {
	e.buf = append(e.buf, 0)
	copy(e.buf[e.pos+1:], e.buf[e.pos:])
	e.buf[e.pos] = r
	e.pos++
	// Like linenoise, appending to a line that fits needs no full redraw
	// when there are no hints to update.
	if e.Hint == nil && e.pos == len(e.buf) && utf8.RuneLen(r) > 0 &&
		displayWidth(e.prompt)+len(e.buf) < e.width() {
		if e.Mask {
			return Result{Output: []byte("*")}
		}
		return Result{Output: []byte(string(r))}
	}
	return e.refresh()
}

// deleteAt removes the rune at i, if any.
func (e *Editor) deleteAt(i int) Result {
	if i < 0 || i >= len(e.buf) {
		return Result{}
	}
	e.buf = append(e.buf[:i], e.buf[i+1:]...)
	return e.refresh()
}

// moveTo moves the cursor to i when it is within the line.
func (e *Editor) moveTo(i int) Result {
	if i < 0 || i > len(e.buf) {
		return Result{}
	}
	e.pos = i
	return e.refresh()
}

// finish completes the line: a last redraw without the hint (only needed
// when hints are on), then a newline.
func (e *Editor) finish() Result {
	var out []byte
	if e.Hint != nil {
		out = e.render(false)
	}
	out = append(out, "\r\n"...)
	line := string(e.buf)
	e.historyIndex = 0
	return Result{Output: out, Done: true, Line: line}
}

// historyStep moves through history: +1 is older, -1 newer.
func (e *Editor) historyStep(delta int) Result {
	if e.History == nil {
		return Result{}
	}
	next := e.historyIndex + delta
	if next < 0 || next > e.History.Len() {
		return Result{}
	}
	if e.historyIndex == 0 {
		e.draft = append(e.draft[:0], e.buf...)
	}
	e.historyIndex = next
	if next == 0 {
		e.buf = append(e.buf[:0], e.draft...)
	} else {
		e.buf = append(e.buf[:0], []rune(e.History.At(next))...)
	}
	e.pos = len(e.buf)
	return e.refresh()
}

// feedEscape collects an escape sequence (ESC [ ... final, or ESC O x)
// and runs the key it names.
func (e *Editor) feedEscape(b byte) Result {
	e.escape = append(e.escape, b)
	if len(e.escape) == 1 {
		if b == '[' || b == 'O' {
			return Result{}
		}
		e.inEscape = false
		if e.completing {
			return e.cancelCompletion()
		}
		if e.searching {
			e.searching = false
			e.buf = append(e.buf[:0], e.original...)
			e.pos = len(e.buf)
			return e.refresh()
		}
		return Result{} // Alt-<key> and stray escapes are ignored
	}
	// Parameter bytes are digits and ';'; anything else ends the sequence.
	if (b >= '0' && b <= '9') || b == ';' {
		if len(e.escape) > 16 {
			e.inEscape = false
		}
		return Result{}
	}
	e.inEscape = false
	seq := string(e.escape)
	if e.completing {
		// An escape sequence after Tab keeps the completion shown.
		e.acceptCompletion()
	}
	if e.searching {
		e.acceptSearch()
	}
	switch seq {
	case "[A", "OA":
		return e.historyStep(1)
	case "[B", "OB":
		return e.historyStep(-1)
	case "[C", "OC":
		return e.moveTo(e.pos + 1)
	case "[D", "OD":
		return e.moveTo(e.pos - 1)
	case "[H", "OH", "[1~", "[7~":
		return e.moveTo(0)
	case "[F", "OF", "[4~", "[8~":
		return e.moveTo(len(e.buf))
	case "[3~":
		return e.deleteAt(e.pos)
	}
	return e.refresh()
}

// startCompletion handles the first Tab press.
func (e *Editor) startCompletion() Result {
	if e.Complete == nil {
		return Result{Output: []byte(bell)}
	}
	e.completions = e.Complete(string(e.buf))
	if len(e.completions) == 0 {
		return Result{Output: []byte(bell)}
	}
	e.completing = true
	e.completionIdx = 0
	e.original = append(e.original[:0], e.buf...)
	return Result{Output: e.renderCompletion()}
}

// feedCompletion handles a key while a completion is shown: Tab cycles
// (through the original line after the last candidate), Escape restores
// the original, any other key accepts the shown completion and is then
// processed normally.
func (e *Editor) feedCompletion(r rune) (Result, bool) {
	switch r {
	case keyTab:
		e.completionIdx = (e.completionIdx + 1) % (len(e.completions) + 1)
		out := e.renderCompletion()
		if e.completionIdx == len(e.completions) {
			out = append(out, bell...)
		}
		return Result{Output: out}, true
	case keyEscape:
		// Escape may also start an arrow-key sequence; feedEscape decides.
		e.inEscape = true
		e.escape = e.escape[:0]
		return Result{}, true
	}
	e.acceptCompletion()
	return Result{}, false
}

// acceptCompletion makes the shown candidate the line being edited.
func (e *Editor) acceptCompletion() {
	e.completing = false
	if e.completionIdx < len(e.completions) {
		e.buf = append(e.buf[:0], []rune(e.completions[e.completionIdx])...)
	} else {
		e.buf = append(e.buf[:0], e.original...)
	}
	e.pos = len(e.buf)
}

// cancelCompletion restores the line from before Tab.
func (e *Editor) cancelCompletion() Result {
	e.completing = false
	e.buf = append(e.buf[:0], e.original...)
	e.pos = len(e.buf)
	return e.refresh()
}

// renderCompletion draws the current candidate in place of the line.
func (e *Editor) renderCompletion() []byte {
	saved, savedPos := e.buf, e.pos
	shown := e.original
	if e.completionIdx < len(e.completions) {
		shown = []rune(e.completions[e.completionIdx])
	}
	e.buf, e.pos = shown, len(shown)
	out := e.render(true)
	e.buf, e.pos = saved, savedPos
	return out
}

// feedSearch handles a key during Ctrl-R reverse search. Printable keys
// extend the query, Ctrl-R finds the next older match, Backspace shortens
// the query, Ctrl-G or Escape cancels, Enter accepts and submits, and any
// other key accepts the match and is processed normally.
func (e *Editor) feedSearch(r rune) (Result, bool) {
	switch {
	case r == keyCtrlR:
		e.search(e.searchIndex + 1)
		return Result{Output: e.renderSearch()}, true
	case r == keyBackspace || r == keyCtrlH:
		if len(e.query) > 0 {
			e.query = e.query[:len(e.query)-1]
			e.search(1)
		}
		return Result{Output: e.renderSearch()}, true
	case r == keyCtrlG || r == keyCtrlC:
		e.searching = false
		e.buf = append(e.buf[:0], e.original...)
		e.pos = len(e.buf)
		return e.refresh(), true
	case r == keyEscape:
		e.inEscape = true
		e.escape = e.escape[:0]
		return Result{}, true
	case r == keyEnter || r == keyLineFeed:
		e.acceptSearch()
		return e.finish(), true
	case r >= 0x20:
		e.query = append(e.query, r)
		start := e.searchIndex
		if start < 1 {
			start = 1
		}
		e.search(start)
		return Result{Output: e.renderSearch()}, true
	}
	e.acceptSearch()
	return Result{}, false
}

// search finds the newest history entry at index from or older that
// contains the query; searchIndex is -1 when there is none.
func (e *Editor) search(from int) {
	e.searchIndex = -1
	if len(e.query) == 0 {
		return
	}
	q := string(e.query)
	for i := max(from, 1); i <= e.History.Len(); i++ {
		if strings.Contains(e.History.At(i), q) {
			e.searchIndex = i
			return
		}
	}
}

// acceptSearch leaves search mode with the match (or the original line)
// as the line being edited.
func (e *Editor) acceptSearch() {
	e.searching = false
	if e.searchIndex > 0 {
		e.buf = append(e.buf[:0], []rune(e.History.At(e.searchIndex))...)
	} else {
		e.buf = append(e.buf[:0], e.original...)
	}
	e.pos = len(e.buf)
}

// renderSearch draws the search prompt with the match, the query part in
// bold, and the cursor after the query.
func (e *Editor) renderSearch() []byte {
	var sb strings.Builder
	sb.WriteString("\r" + seqEraseLine + searchPrompt)
	col := len(searchPrompt)
	if e.searchIndex > 0 {
		match := e.History.At(e.searchIndex)
		q := string(e.query)
		at := strings.Index(match, q)
		sb.WriteString(match[:at])
		sb.WriteString(seqReset + seqBold + q + seqReset)
		sb.WriteString(match[at+len(q):])
		col += utf8.RuneCountInString(match[:at]) + len(e.query)
	} else if len(e.query) > 0 {
		sb.WriteString(seqReset + seqBold + string(e.query) + seqReset)
		col += len(e.query)
	}
	sb.WriteString("\r")
	if col > 0 {
		sb.WriteString("\x1b[" + strconv.Itoa(col) + "C")
	}
	return []byte(sb.String())
}

// refresh redraws the line with its hint.
func (e *Editor) refresh() Result {
	return Result{Output: e.render(true)}
}

// render draws prompt, line and (optionally) the hint the way linenoise
// does: return to column 0, erase, write, then move the cursor right to
// its column. A line wider than the terminal scrolls horizontally so the
// cursor stays visible.
func (e *Editor) render(withHint bool) []byte {
	width := e.width()
	promptWidth := displayWidth(e.prompt)
	visible, cursor := e.buf, e.pos
	for promptWidth+cursor >= width && cursor > 0 {
		visible, cursor = visible[1:], cursor-1
	}
	for promptWidth+len(visible) > width && len(visible) > 0 {
		visible = visible[:len(visible)-1]
	}
	var sb strings.Builder
	sb.WriteString("\r" + seqEraseLine)
	sb.WriteString(e.prompt)
	if e.Mask {
		sb.WriteString(strings.Repeat("*", len(visible)))
	} else {
		sb.WriteString(string(visible))
	}
	if withHint && e.Hint != nil && !e.Mask {
		if hint := []rune(e.Hint(string(e.buf))); len(hint) > 0 {
			room := width - promptWidth - len(visible)
			if room > 0 {
				if len(hint) > room {
					hint = hint[:room]
				}
				sb.WriteString(seqHintStart + string(hint) + seqReset)
			}
		}
	}
	sb.WriteString("\r")
	if col := promptWidth + cursor; col > 0 {
		sb.WriteString("\x1b[" + strconv.Itoa(col) + "C")
	}
	return []byte(sb.String())
}

// width returns the terminal width, defaulting to 80 columns.
func (e *Editor) width() int {
	if e.Width <= 0 {
		return 80
	}
	return e.Width
}

// displayWidth counts the columns s occupies, skipping escape sequences
// (a coloured prompt) and counting one column per rune.
func displayWidth(s string) int {
	n := 0
	inEscape := false
	for _, r := range s {
		switch {
		case inEscape:
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEscape = false
			}
		case r == keyEscape:
			inEscape = true
		default:
			n++
		}
	}
	return n
}
