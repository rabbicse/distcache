// Debugger support: compiling a chunk with line hooks and frame tracking
// (CompileDebug), and reading the frames and locals back while stopped.
//
// The hooks are compiled in, not tested for at run time: a chunk from
// Compile contains no hook code at all, so ordinary scripts run exactly as
// fast as before. Only a chunk from CompileDebug calls State.LineHook.

package lua

// dbgFrame is one active call of a debug-compiled function.
type dbgFrame struct {
	f    *frame
	line int
	vis  []*localInfo // locals in scope at line, in declaration order
}

// FrameInfo describes one active call of a debug-compiled function.
type FrameInfo struct {
	// Name is the function name, empty for the main chunk.
	Name string
	// Line is the line the call is executing.
	Line int
}

// LocalVar is one local variable visible at a stopped line.
type LocalVar struct {
	Name  string
	Value Value
}

// CompileDebug is Compile for a chunk that calls L.LineHook before each
// statement, and once more at the end of every loop iteration (where Lua's
// own line hook fires for the loop's line). The result must not be cached
// for ordinary runs.
func (L *State) CompileDebug(src, chunk string) (*Closure, error) {
	return L.compile(src, chunk, true)
}

// debugBody wraps a function body so the call is on L.dbg while it runs.
func debugBody(inner []stmtFn) stmtFn {
	return func(f *frame) int {
		L := f.L
		L.dbg = append(L.dbg, dbgFrame{f: f})
		n := len(L.dbg)
		defer func() { L.dbg = L.dbg[:n-1] }()
		for _, s := range inner {
			if s(f) == ctrlReturn {
				return ctrlReturn
			}
		}
		return ctrlNormal
	}
}

// visible returns the locals in scope now, oldest first.
func (fs *fstate) visible() []*localInfo {
	var out []*localInfo
	for _, sc := range fs.scopes {
		out = append(out, sc...)
	}
	return out
}

// debugStmt compiles s with a line hook in front of it.
func (fs *fstate) debugStmt(s stmt) stmtFn {
	line := stmtLine(s)
	vis := fs.visible() // before the statement declares anything
	fn := fs.stmtInner(s)
	if line == 0 {
		return fn
	}
	return func(f *frame) int {
		f.L.debugLine(line, vis)
		return fn(f)
	}
}

// loopTail appends the end-of-iteration hook to a loop body when compiling
// for debugging, and returns body unchanged otherwise.
func (fs *fstate) loopTail(body []stmtFn, line int) []stmtFn {
	if !fs.debug {
		return body
	}
	vis := fs.visible()
	return append(body, func(f *frame) int {
		f.L.debugLine(line, vis)
		return ctrlNormal
	})
}

// debugLine records the current line of the innermost debug frame and runs
// LineHook. Like Lua, it does not re-enter while a hook is running, so code
// the debugger evaluates is not itself stepped.
func (L *State) debugLine(line int, vis []*localInfo) {
	if L.inHook {
		return
	}
	if n := len(L.dbg); n > 0 {
		L.dbg[n-1].line = line
		L.dbg[n-1].vis = vis
	}
	L.line = line
	if L.LineHook != nil {
		L.inHook = true
		defer func() { L.inHook = false }()
		L.LineHook(line)
	}
}

// DebugFrames returns the active debug-compiled calls, innermost first.
func (L *State) DebugFrames() []FrameInfo {
	out := make([]FrameInfo, 0, len(L.dbg))
	for i := len(L.dbg) - 1; i >= 0; i-- {
		d := L.dbg[i]
		name := d.f.cl.p.name
		if name == "main chunk" {
			name = ""
		}
		out = append(out, FrameInfo{Name: name, Line: d.line})
	}
	return out
}

// DebugLocals returns the locals visible in frame level (0 is the
// innermost), in declaration order.
func (L *State) DebugLocals(level int) []LocalVar {
	i := len(L.dbg) - 1 - level
	if i < 0 || i >= len(L.dbg) {
		return nil
	}
	d := L.dbg[i]
	out := make([]LocalVar, 0, len(d.vis))
	for _, li := range d.vis {
		var v Value
		if c := d.f.slots[li.slot]; c != nil {
			v = c.v
		}
		out = append(out, LocalVar{Name: li.name, Value: v})
	}
	return out
}

// stmtLine returns the source line a statement starts on, or 0 for a
// statement without one.
func stmtLine(s stmt) int {
	switch st := s.(type) {
	case *sLocal:
		return st.line
	case *sAssign:
		return st.line
	case *sCall:
		return st.line
	case *sWhile:
		return st.line
	case *sRepeat:
		return st.line
	case *sIf:
		return st.line
	case *sNumFor:
		return st.line
	case *sGenFor:
		return st.line
	case *sFunction:
		return st.line
	case *sLocalFunction:
		return st.line
	case *sReturn:
		return st.line
	case *sBreak:
		return st.line
	}
	return 0
}

// SetLine sets the current line, so a caller that ran other code on the
// state (the debugger's eval) can put back the line errors should report.
func (L *State) SetLine(n int) { L.line = n }
