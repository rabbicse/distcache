// The Lua debugger (ldb) behind SCRIPT DEBUG YES|SYNC|NO, following Redis
// 8.4's eval.c: a debugging client's EVAL stops at a line, sends a
// multi-bulk of status replies, then reads one debugger command from its own
// socket (step, continue, break, print, eval, redis, ...) until it resumes
// the script.
//
// Both modes hold every shard lock for the whole session, as a Redis SYNC
// session blocks the server: nothing else runs until the debugging client
// finishes or disconnects. Redis's YES mode forks, so the session works on a
// private copy of the dataset and its writes vanish. There is no fork here,
// so YES mode runs the script with an undo log (storage.Keyspace.BeginUndo:
// the prior state of each key the script writes), silences its side effects
// (Server.quiet) and puts the keys back in memory when the session ends.
// SYNC keeps and propagates the script's changes, like Redis.
//
// The interpreter side is State.CompileDebug: the line hook exists only in
// the chunk compiled for the session, so ordinary scripts pay nothing.

package server

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/lua"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// Values of Client.luaDebug.
const (
	ldbOff  uint8 = iota
	ldbYes        // SCRIPT DEBUG YES: session on a rolled-back dataset
	ldbSync       // SCRIPT DEBUG SYNC: session that keeps its changes
)

// ldbSendTimeout is the write deadline of every debugger output, as Redis's
// connSendTimeout(5000): a client that stops reading must not hold the
// server's locks for ever. Atomic because a session a test left behind may
// still read it while the test restores the value.
var ldbSendTimeout = func() *atomic.Int64 {
	v := new(atomic.Int64)
	v.Store(int64(5 * time.Second))
	return v
}()

// ldbBeginUndo starts a YES-mode session's undo log; a variable so tests can
// make it fail.
var ldbBeginUndo = func(ks *storage.Keyspace) error { return ks.BeginUndo() }

const (
	ldbBreakpointsMax = 64
	ldbMaxLenDefault  = 256
	ldbMaxValueDepth  = 10 // LUA_MINSTACK/2, as in Redis
	ldbCmdBufMax      = 1 << 20
	ldbReadPoll       = 250 * time.Millisecond
)

// ldbSession is the state of one debugging session (Redis's struct ldbState).
type ldbSession struct {
	e   *scriptEngine
	c   *Ctx
	cl  *Client
	vm  *luaVM
	yes bool // YES mode: roll the dataset back at the end

	logs        []string
	bp          []int
	step        bool // stop at the next line regardless of breakpoints
	luabp       bool // stop at the next line because redis.breakpoint() ran
	src         []string
	currentLine int
	cbuf        []byte
	maxlen      int
	maxlenHint  bool

	started time.Time // last time the script was running freely
	began   time.Time // when the session started, for script-debug-max-session
	idleAt  time.Time // when the client was last heard from: session start or its last complete command
	ticks   uint

	ended bool
	dead  bool // the session was cut off: no more prompts
	undo  bool // YES mode with a running undo log
	// moduleAux is the module state to restore with the undo log.
	moduleAux []moduleAuxRecord
}

// newLdbSession prepares a session for the EVAL in c; vm is attached later.
func newLdbSession(e *scriptEngine, c *Ctx) *ldbSession {
	return &ldbSession{e: e, c: c, cl: c.client, yes: c.client.luaDebug == ldbYes,
		step: true, maxlen: ldbMaxLenDefault}
}

// start splits the script into the lines the debugger shows and, in YES
// mode, starts the undo log that end rolls back and silences the effects of
// the script's writes. On an error nothing has started and the dataset is
// untouched.
func (d *ldbSession) start(body string, readOnly bool) error {
	body = strings.TrimRight(body, "\r\n")
	d.src = strings.Split(body, "\n")
	d.started = time.Now()
	d.began = d.started
	d.idleAt = d.started
	// Earlier pipelined replies go out before the debugger's output.
	if err := d.flush(); err != nil {
		return err
	}
	s := d.e.s
	mode := "synchronous"
	if d.yes {
		mode = "forked-equivalent (undo log and rollback)"
		// A read-only script cannot write, so it has nothing to undo.
		if !readOnly {
			saved, err := s.saveModuleAux()
			if err != nil {
				return err
			}
			if err := ldbBeginUndo(s.keyspace); err != nil {
				return err
			}
			d.undo, d.moduleAux = true, saved
		}
		s.quiet.Store(true)
	}
	s.log.Info("Lua debugging session started", "mode", mode)
	return nil
}

// end finishes the session: it rolls the dataset back in YES mode, sends the
// remaining logs and <endsession>, and closes the connection after the
// script's final reply, as Redis does.
func (d *ldbSession) end() {
	if d.ended {
		return
	}
	d.ended = true
	s := d.e.s
	if d.yes {
		// In memory and infallible: it restores the recorded keys, not a
		// reloaded copy of the dataset.
		if d.undo {
			s.keyspace.EndUndo(true)
			s.restoreModuleStates(d.moduleAux)
		}
		s.quiet.Store(false)
	}
	// Redis writes the debugger output straight to the socket and queues the
	// EVAL reply, so <endsession> always comes first. Here the reply is
	// already in the client's buffer when the session ends: take it out,
	// send the logs, put it back.
	w := d.cl.writer
	var tail []byte
	if d.c.W == w && w.Len() > 0 {
		// Everything before the session was flushed when it began and
		// every debugger output flushes, so what is buffered is the reply.
		tail = append(tail, w.Bytes()...)
		w.Truncate(0)
	}
	d.log("<endsession>")
	// The connection closes after this reply, so a failed send needs no
	// handling here.
	_ = d.sendLogs()
	if tail != nil {
		w.WriteRaw(tail)
	}
	_ = d.cl.conn.SetReadDeadline(time.Time{})
	d.cl.closeAfterReply = true
	d.cl.drainOnClose = true
	s.log.Info("Lua debugging session ended")
}

// log appends one entry to the pending debugger output.
func (d *ldbSession) log(entry string) { d.logs = append(d.logs, entry) }

// logMax is log with the maxlen trimming of replies and variable dumps.
func (d *ldbSession) logMax(entry string) {
	trimmed := false
	if d.maxlen > 0 && len(entry) > d.maxlen {
		entry = entry[:d.maxlen] + " ..."
		trimmed = true
	}
	d.log(entry)
	if trimmed && !d.maxlenHint {
		d.maxlenHint = true
		d.log("<hint> The above reply was trimmed. Use 'maxlen 0' to disable trimming.")
	}
}

// sendLogs writes the pending entries to the client as a multi-bulk of
// status replies and consumes them. Newlines become spaces.
func (d *ldbSession) sendLogs() error {
	w := d.cl.writer
	w.WriteArrayLen(len(d.logs))
	for _, l := range d.logs {
		w.WriteSimple(strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' {
				return ' '
			}
			return r
		}, l))
	}
	d.logs = d.logs[:0]
	return d.flush()
}

// flush writes the client's buffered output under the send deadline. The
// deadline is the whole point: this runs under every shard lock.
func (d *ldbSession) flush() error {
	_ = d.cl.conn.SetWriteDeadline(time.Now().Add(time.Duration(ldbSendTimeout.Load())))
	err := d.cl.writer.Flush()
	_ = d.cl.conn.SetWriteDeadline(time.Time{})
	return err
}

// send is sendLogs for a running session: when the client cannot take the
// output the script is stopped (uncatchably) so the locks are released, the
// dataset rolled back in YES mode and the connection closed.
func (d *ldbSession) send() {
	if err := d.sendLogs(); err != nil {
		d.abortSession("ERR debugger output could not be sent: " + err.Error())
	}
}

// sourceLine returns line (1-based) or the out-of-range marker.
func (d *ldbSession) sourceLine(line int) string {
	if line < 1 || line > len(d.src) {
		return "<out of range source code line>"
	}
	return d.src[line-1]
}

func (d *ldbSession) isBreakpoint(line int) bool {
	for _, b := range d.bp {
		if b == line {
			return true
		}
	}
	return false
}

// addBreakpoint reports whether line was added; a line that already has a
// breakpoint counts as not added, like Redis.
func (d *ldbSession) addBreakpoint(line int) bool {
	if line <= 0 || line > len(d.src) {
		return false
	}
	if !d.isBreakpoint(line) && len(d.bp) != ldbBreakpointsMax {
		d.bp = append(d.bp, line)
		return true
	}
	return false
}

func (d *ldbSession) delBreakpoint(line int) bool {
	for i, b := range d.bp {
		if b == line {
			d.bp = append(d.bp[:i], d.bp[i+1:]...)
			return true
		}
	}
	return false
}

// logSourceLine logs a line with the current-line and breakpoint markers.
func (d *ldbSession) logSourceLine(n int) {
	prefix := "   "
	bp, cur := d.isBreakpoint(n), d.currentLine == n
	switch {
	case cur && bp:
		prefix = "->#"
	case cur:
		prefix = "-> "
	case bp:
		prefix = "  #"
	}
	d.log(fmt.Sprintf("%s%-3d %s", prefix, n, d.sourceLine(n)))
}

// list logs the source around a line (the whole file when around is 0).
func (d *ldbSession) list(around, context int) {
	for j := 1; j <= len(d.src); j++ {
		if around != 0 && absInt(around-j) > context {
			continue
		}
		d.logSourceLine(j)
	}
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// ---- hook ----

// onLine is the line hook: it decides whether the script stops at line and,
// if so, runs the debugger prompt (Redis's luaLdbLineHook).
func (d *ldbSession) onLine(line int) {
	if d.dead {
		return
	}
	d.currentLine = line
	bp := d.isBreakpoint(line) || d.luabp
	timeout := false
	if !d.step && !bp {
		// Redis checks for a runaway script on a count event; checking
		// every 256th line costs a clock read per few hundred statements.
		d.ticks++
		if d.ticks&0xff != 0 {
			return
		}
		limit := time.Duration(d.e.s.cfg.BusyReplyThreshold.Load()) * time.Millisecond
		if limit <= 0 {
			limit = 5 * time.Second
		}
		if time.Since(d.started) < limit {
			return
		}
		timeout = true
		d.step = true
	}
	reason := "step over"
	if bp {
		reason = "break point"
		if d.luabp {
			reason = "redis.breakpoint() called"
		}
	} else if timeout {
		reason = "timeout reached, infinite loop?"
	}
	d.step = false
	d.luabp = false
	d.log(fmt.Sprintf("* Stopped at %d, stop reason = %s", line, reason))
	d.logSourceLine(line)
	d.send()
	if !d.repl() && timeout {
		d.raise("timeout during Lua debugging with client closing connection")
	}
	d.started = time.Now()
	if d.vm.run != nil {
		// As Redis does after a stop: the time spent at the prompt is not
		// script time, so it must not trip busy-reply-threshold.
		d.vm.run.start = d.started
	}
}

// raise aborts the script with an error reply carrying msg.
func (d *ldbSession) raise(msg string) { d.vm.L.Error(errTable("ERR " + msg)) }

// Why a wait for debugger input ended without any.
var (
	errLdbGone    = errors.New("debugging client gone")
	errLdbKilled  = errors.New("script killed")
	errLdbIdle    = errors.New("debugging session idle")
	errLdbTooLong = errors.New("debugging session too long")
)

// checkLimits reports why the session must end now, or nil: the script was
// killed (SCRIPT KILL, shutdown), the client has sent no complete command for
// script-debug-idle-timeout seconds (bytes of an unfinished command do not
// count, or a slow drip would hold the locks forever), or the whole session
// has outlasted script-debug-max-session.
func (d *ldbSession) checkLimits() error {
	if d.vm.run != nil && d.vm.run.killed.Load() {
		return errLdbKilled
	}
	cfg := d.e.s.cfg
	if idle := time.Duration(cfg.ScriptDebugIdleTimeout.Load()) * time.Second; idle > 0 && time.Since(d.idleAt) >= idle {
		return errLdbIdle
	}
	if max := time.Duration(cfg.ScriptDebugMaxSession.Load()) * time.Second; max > 0 && time.Since(d.began) >= max {
		return errLdbTooLong
	}
	return nil
}

// readMore reads more debugger input. It ends without input when the client
// went away or checkLimits says the session must end.
func (d *ldbSession) readMore() ([]byte, error) {
	br := d.cl.reader.Underlying()
	buf := make([]byte, 1024)
	for {
		if err := d.checkLimits(); err != nil {
			return nil, err
		}
		_ = d.cl.conn.SetReadDeadline(time.Now().Add(ldbReadPoll))
		n, err := br.Read(buf)
		if n > 0 {
			return buf[:n], nil
		}
		if err != nil && !isTimeoutErr(err) {
			return nil, errLdbGone
		}
	}
}

// abortSession stops the script with an error nothing can catch, so the
// locks are released and, in YES mode, the dataset rolled back.
func (d *ldbSession) abortSession(msg string) {
	d.dead = true
	panic(&lua.FatalError{Msg: msg})
}

// parseCommand extracts one multi-bulk command from the buffer the way
// ldbReplParseCommand does: forgiving, with arguments of 1 to 1024 bytes and
// at most 1024 of them. It returns (nil, "") when more input is needed and
// (nil, msg) for a protocol error.
func (d *ldbSession) parseCommand() (argv []string, errMsg string) {
	buf := d.cbuf
	if len(buf) == 0 {
		return nil, ""
	}
	star := bytes.IndexByte(buf, '*')
	if star < 0 {
		return nil, "protocol error"
	}
	p := star + 1
	eol := bytes.Index(buf[p:], []byte("\r\n"))
	if eol < 0 {
		return nil, ""
	}
	argc := atoi(string(buf[p : p+eol]))
	p += eol + 2
	if argc <= 0 || argc > 1024 {
		return nil, "protocol error"
	}
	for len(argv) < argc {
		if p >= len(buf) {
			return nil, ""
		}
		if buf[p] != '$' {
			return nil, "protocol error"
		}
		eol = bytes.Index(buf[p:], []byte("\r\n"))
		if eol < 0 {
			return nil, ""
		}
		n := atoi(string(buf[p+1 : p+eol]))
		p += eol + 2
		if n <= 0 || n > 1024 {
			return nil, "protocol error"
		}
		if p+n+2 > len(buf) {
			return nil, ""
		}
		argv = append(argv, string(buf[p:p+n]))
		p += n
		if buf[p] != '\r' || buf[p+1] != '\n' {
			return nil, "protocol error"
		}
		p += 2
	}
	d.cbuf = append([]byte(nil), buf[p:]...)
	return argv, ""
}

// atoi is C's atoi: the leading integer, 0 when there is none.
func atoi(s string) int {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || end == 0 && (s[end] == '-' || s[end] == '+')) {
		end++
	}
	n, _ := strconv.Atoi(s[:end])
	return n
}

// parseLong is string2l: a plain decimal without sign prefix "+", spaces or
// leading zeros.
func parseLong(s string) (int64, bool) {
	if s == "" || s == "-0" || s[0] == '+' {
		return 0, false
	}
	digits := strings.TrimPrefix(s, "-")
	if digits == "" || (len(digits) > 1 && digits[0] == '0') {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// repl reads and runs debugger commands until one resumes the script. It
// returns false when the client went away, after switching the debugger off
// so the script finishes by itself.
func (d *ldbSession) repl() bool {
	d.idleAt = time.Now()
	for {
		if err := d.checkLimits(); err != nil {
			d.abortLimit(err)
		}
		var argv []string
		for {
			var msg string
			argv, msg = d.parseCommand()
			if argv != nil {
				break
			}
			if msg != "" {
				d.cbuf = nil
				d.raise(msg)
			}
			data, err := d.readMore()
			d.abortLimit(err)
			if err != nil {
				d.step = false
				d.bp = nil
				return false
			}
			d.cbuf = append(d.cbuf, data...)
			if len(d.cbuf) > ldbCmdBufMax {
				d.cbuf = nil
				d.raise("max client buffer reached")
			}
		}
		d.idleAt = time.Now()
		if d.dispatch(argv) {
			return true
		}
	}
}

// abortLimit ends the session when err is one of the limit errors; any other
// error is left to the caller.
func (d *ldbSession) abortLimit(err error) {
	cfg := d.e.s.cfg
	switch err {
	case errLdbKilled:
		d.abortSession("ERR Script killed by user with SCRIPT KILL...")
	case errLdbIdle:
		d.abortSession(fmt.Sprintf("ERR script debug session idle for %d seconds, closed (script-debug-idle-timeout)",
			cfg.ScriptDebugIdleTimeout.Load()))
	case errLdbTooLong:
		d.abortSession(fmt.Sprintf("ERR script debug session longer than %d seconds, closed (script-debug-max-session)",
			cfg.ScriptDebugMaxSession.Load()))
	}
}

// dispatch runs one debugger command and reports whether it resumes the
// script.
func (d *ldbSession) dispatch(argv []string) (resume bool) {
	cmd := strings.ToLower(argv[0])
	argc := len(argv)
	switch {
	case cmd == "h" || cmd == "help":
		for _, l := range ldbHelp {
			d.log(l)
		}
		d.send()
	case cmd == "s" || cmd == "step" || cmd == "n" || cmd == "next":
		d.step = true
		return true
	case cmd == "c" || cmd == "continue":
		return true
	case cmd == "t" || cmd == "trace":
		d.trace()
		d.send()
	case cmd == "m" || cmd == "maxlen":
		d.cmdMaxlen(argv)
		d.send()
	case cmd == "b" || cmd == "break":
		d.cmdBreak(argv)
		d.send()
	case cmd == "e" || cmd == "eval":
		d.cmdEval(argv)
		d.send()
	case cmd == "a" || cmd == "abort":
		d.raise("script aborted for user request")
	case argc > 1 && (cmd == "r" || cmd == "redis"):
		d.cmdRedis(argv)
		d.send()
	case cmd == "p" || cmd == "print":
		if argc == 2 {
			d.print(argv[1])
		} else {
			d.printAll()
		}
		d.send()
	case cmd == "l" || cmd == "list":
		around, ctx := d.currentLine, 5
		if argc > 1 {
			if n := atoi(argv[1]); n > 0 {
				around = n
			}
		}
		if argc > 2 {
			ctx = atoi(argv[2])
		}
		d.list(around, ctx)
		d.send()
	case cmd == "w" || cmd == "whole":
		d.list(1, 1000000)
		d.send()
	default:
		d.log("<error> Unknown Redis Lua debugger command or wrong number of arguments.")
		d.send()
	}
	return false
}

// ldbHelp is the text of the "help" command.
var ldbHelp = []string{
	"Redis Lua debugger help:",
	"[h]elp               Show this help.",
	"[s]tep               Run current line and stop again.",
	"[n]ext               Alias for step.",
	"[c]ontinue           Run till next breakpoint.",
	"[l]ist               List source code around current line.",
	"[l]ist [line]        List source code around [line].",
	"                     line = 0 means: current position.",
	"[l]ist [line] [ctx]  In this form [ctx] specifies how many lines",
	"                     to show before/after [line].",
	"[w]hole              List all source code. Alias for 'list 1 1000000'.",
	"[p]rint              Show all the local variables.",
	"[p]rint <var>        Show the value of the specified variable.",
	"                     Can also show global vars KEYS and ARGV.",
	"[b]reak              Show all breakpoints.",
	"[b]reak <line>       Add a breakpoint to the specified line.",
	"[b]reak -<line>      Remove breakpoint from the specified line.",
	"[b]reak 0            Remove all breakpoints.",
	"[t]race              Show a backtrace.",
	"[e]val <code>        Execute some Lua code (in a different callframe).",
	"[r]edis <cmd>        Execute a Redis command.",
	"[m]axlen [len]       Trim logged Redis replies and Lua var dumps to len.",
	"                     Specifying zero as <len> means unlimited.",
	"[a]bort              Stop the execution of the script. In sync",
	"                     mode dataset changes will be retained.",
	"",
	"Debugger functions you can call from Lua scripts:",
	"redis.debug()        Produce logs in the debugger console.",
	"redis.breakpoint()   Stop execution like if there was a breakpoint in the",
	"                     next line of code.",
}

func (d *ldbSession) cmdMaxlen(argv []string) {
	if len(argv) == 2 {
		n := atoi(argv[1])
		d.maxlenHint = true
		if n != 0 && n <= 60 {
			n = 60
		}
		d.maxlen = n
	}
	if d.maxlen > 0 {
		d.log(fmt.Sprintf("<value> replies are truncated at %d bytes.", d.maxlen))
	} else {
		d.log("<value> replies are unlimited.")
	}
}

func (d *ldbSession) cmdBreak(argv []string) {
	if len(argv) == 1 {
		if len(d.bp) == 0 {
			d.log("No breakpoints set. Use 'b <line>' to add one.")
			return
		}
		d.log(fmt.Sprintf("%d breakpoints set:", len(d.bp)))
		for _, b := range d.bp {
			d.logSourceLine(b)
		}
		return
	}
	for _, arg := range argv[1:] {
		line, ok := parseLong(arg)
		switch {
		case !ok:
			d.log(fmt.Sprintf("Invalid argument:'%s'", arg))
		case line == 0:
			d.bp = nil
			d.log("All breakpoints removed.")
		case line > 0:
			if len(d.bp) == ldbBreakpointsMax {
				d.log("Too many breakpoints set.")
			} else if d.addBreakpoint(int(line)) {
				d.list(int(line), 1)
			} else {
				d.log("Wrong line number.")
			}
		default:
			if d.delBreakpoint(int(-line)) {
				d.log("Breakpoint removed.")
			} else {
				d.log("No breakpoint in the specified line.")
			}
		}
	}
}

// cmdEval compiles the fragment as an expression, else as a statement, and
// runs it in a frame of its own.
func (d *ldbSession) cmdEval(argv []string) {
	L := d.vm.L
	code := strings.Join(argv[1:], " ")
	cl, err := L.Compile("return "+code, "ldb_eval")
	if err != nil {
		cl, err = L.Compile(code, "ldb_eval")
		if err != nil {
			d.log("<error> " + err.Error())
			return
		}
	}
	line := L.Line()
	rets, err := L.PCall(cl)
	L.SetLine(line)
	if err != nil {
		d.log("<error> " + ldbErrText(err))
		return
	}
	var v lua.Value
	if len(rets) > 0 {
		v = rets[0]
	}
	d.logMax("<retval> " + ldbValue(v, 0))
}

// ldbErrText is lua_tostring of a Lua error: only strings and numbers have
// text, other error objects get Redis's fixed note.
func ldbErrText(err error) string {
	var le *lua.LuaError
	if errors.As(err, &le) {
		switch v := le.Value.(type) {
		case string:
			return v
		case float64:
			return lua.ToString(v)
		}
		return "(error object is not a string)"
	}
	return err.Error()
}

// cmdRedis runs a command through redis.call with logging switched on, so
// the command and its reply appear in the output.
func (d *ldbSession) cmdRedis(argv []string) {
	L := d.vm.L
	rt, _ := L.Globals.RawGet("redis").(*lua.Table)
	if rt == nil {
		return
	}
	args := make([]lua.Value, len(argv)-1)
	for i, a := range argv[1:] {
		args[i] = a
	}
	line := L.Line()
	d.step = true
	_, _ = L.PCall(rt.RawGet("call"), args...)
	d.step = false
	L.SetLine(line)
}

// print shows one variable: the first local of that name from the current
// frame outwards, else KEYS or ARGV.
func (d *ldbSession) print(name string) {
	L := d.vm.L
	for level := range L.DebugFrames() {
		for _, lv := range L.DebugLocals(level) {
			if lv.Name == name {
				d.logMax("<value> " + ldbValue(lv.Value, 0))
				return
			}
		}
	}
	if name == "KEYS" || name == "ARGV" {
		d.logMax("<value> " + ldbValue(L.Globals.RawGet(name), 0))
		return
	}
	d.log("No such variable.")
}

// printAll shows every local of the current frame.
func (d *ldbSession) printAll() {
	vars := 0
	for _, lv := range d.vm.L.DebugLocals(0) {
		d.logMax("<value> " + lv.Name + " = " + ldbValue(lv.Value, 0))
		vars++
	}
	if vars == 0 {
		d.log("No local variables in the current context.")
	}
}

// trace prints the call stack, innermost first.
func (d *ldbSession) trace() {
	frames := d.vm.L.DebugFrames()
	for level, f := range frames {
		from := "From"
		if level == 0 {
			from = "In"
		}
		name := f.Name
		if name == "" {
			name = "top level"
		}
		d.log(fmt.Sprintf("%s %s:", from, name))
		d.logSourceLine(f.Line)
	}
	if len(frames) == 0 {
		d.log("<error> Can't retrieve Lua stack.")
	}
}

// ---- value and reply rendering ----

// ldbRepr quotes a string the way sdscatrepr does.
func ldbRepr(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		case 7:
			b.WriteString("\\a")
		case 8:
			b.WriteString("\\b")
		default:
			if c >= 0x20 && c <= 0x7e {
				b.WriteByte(c)
			} else {
				fmt.Fprintf(&b, "\\x%02x", c)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// ldbNumber formats a number like C's "%g".
func ldbNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	return fmt.Sprintf("%.6g", f)
}

// ldbValue renders a Lua value like ldbCatStackValueRec.
func ldbValue(v lua.Value, level int) string {
	if level == ldbMaxValueDepth {
		return "<max recursion level reached! Nested table?>"
	}
	level++
	switch x := v.(type) {
	case nil:
		return "nil"
	case string:
		return ldbRepr(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return ldbNumber(x)
	case *lua.Table:
		var arr, full []string
		isArray := true
		expected := 1.0
		var k lua.Value
		for {
			nk, nv, ok := x.Next(k)
			if !ok || nk == nil {
				break
			}
			if n, isNum := nk.(float64); !isNum || n != expected {
				isArray = false
			}
			arr = append(arr, ldbValue(nv, level))
			full = append(full, "["+ldbValue(nk, level)+"]="+ldbValue(nv, level))
			expected++
			k = nk
		}
		if isArray {
			return "{" + strings.Join(arr, "; ") + "}"
		}
		return "{" + strings.Join(full, "; ") + "}"
	case *lua.Closure, *lua.GoFunction:
		return fmt.Sprintf("\"function@%p\"", x)
	}
	return "\"<unknown-lua-type>\""
}

// ldbReplyHuman renders a RESP reply as ldbRedisProtocolToHuman does; it
// returns the position after the value.
func ldbReplyHuman(b *strings.Builder, p []byte, pos int) int {
	if pos >= len(p) {
		return pos
	}
	eol := bytes.Index(p[pos:], []byte("\r\n"))
	if eol < 0 {
		eol = len(p) - pos
	}
	line := p[pos+1 : pos+eol]
	next := pos + eol + 2
	num := func() int {
		n, _ := strconv.Atoi(string(line))
		return n
	}
	switch p[pos] {
	case ':':
		b.Write(line)
	case '$':
		n := num()
		if n == -1 {
			b.WriteString("NULL")
			return next
		}
		if next+n > len(p) {
			n = len(p) - next
		}
		b.WriteString(ldbRepr(string(p[next : next+n])))
		return next + n + 2
	case '+', '-':
		b.WriteString(ldbRepr(string(p[pos : pos+eol])))
	case '*':
		n := num()
		if n == -1 {
			b.WriteString("NULL")
			return next
		}
		b.WriteByte('[')
		for j := 0; j < n; j++ {
			next = ldbReplyHuman(b, p, next)
			if j != n-1 {
				b.WriteByte(',')
			}
		}
		b.WriteByte(']')
	case '~':
		n := num()
		b.WriteString("~(")
		for j := 0; j < n; j++ {
			next = ldbReplyHuman(b, p, next)
			if j != n-1 {
				b.WriteByte(',')
			}
		}
		b.WriteByte(')')
	case '%':
		n := num()
		b.WriteByte('{')
		for j := 0; j < n; j++ {
			next = ldbReplyHuman(b, p, next)
			b.WriteString(" => ")
			next = ldbReplyHuman(b, p, next)
			if j != n-1 {
				b.WriteByte(',')
			}
		}
		b.WriteByte('}')
	case '_':
		b.WriteString("(null)")
	case '#':
		if len(line) > 0 && line[0] == 't' {
			b.WriteString("#true")
		} else {
			b.WriteString("#false")
		}
	case ',':
		b.WriteString("(double) ")
		b.Write(line)
	default:
		b.WriteString(ldbRepr(string(p[pos : pos+eol])))
	}
	return next
}

// logCommand logs a command a script (or the "redis" debugger command) is
// about to run, at most ten words.
func (d *ldbSession) logCommand(args [][]byte) {
	var b strings.Builder
	b.WriteString("<redis>")
	for j, a := range args {
		if j == 10 {
			fmt.Fprintf(&b, " ... (%d more)", len(args)-j-1)
			break
		}
		b.WriteByte(' ')
		b.Write(a)
	}
	d.log(b.String())
}

// logReply logs a command's raw RESP reply in human form.
func (d *ldbSession) logReply(raw []byte) {
	var b strings.Builder
	b.WriteString("<reply> ")
	ldbReplyHuman(&b, raw, 0)
	d.logMax(b.String())
}

// logging reports whether redis.call output goes to the debugger: only while
// stepping, so "continue" runs quietly.
func (d *ldbSession) logging() bool { return d != nil && d.step }
