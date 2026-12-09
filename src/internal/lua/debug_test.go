// Tests for the debugger support: line hooks, frames and locals of a
// debug-compiled chunk, and that an ordinary chunk never calls the hook.
package lua

import (
	"reflect"
	"testing"
)

const debugSrc = `local a = 1
local function f(x)
  local y = x + 1
  return y
end
for i = 1, 2 do
  a = a + i
end
return f(a)`

func runDebug(t *testing.T, L *State, src string) []Value {
	t.Helper()
	cl, err := L.CompileDebug(src, "user_script")
	if err != nil {
		t.Fatal(err)
	}
	rets, err := L.PCall(cl)
	if err != nil {
		t.Fatal(err)
	}
	return rets
}

func TestDebugLineHookOrder(t *testing.T) {
	L := NewState()
	var lines []int
	L.LineHook = func(line int) { lines = append(lines, line) }
	rets := runDebug(t, L, debugSrc)
	if len(rets) != 1 || rets[0] != float64(5) {
		t.Fatalf("result = %v, want 5", rets)
	}
	// 1 local a; 2 function f; 6 for, 7 body, 6 back at the loop, twice;
	// 9 return, then f's lines 3 and 4.
	want := []int{1, 2, 6, 7, 6, 7, 6, 9, 3, 4}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("lines = %v, want %v", lines, want)
	}
}

func TestDebugFramesAndLocals(t *testing.T) {
	L := NewState()
	var frames []FrameInfo
	var inner, outer []LocalVar
	L.LineHook = func(line int) {
		if line == 4 {
			frames = L.DebugFrames()
			inner, outer = L.DebugLocals(0), L.DebugLocals(1)
		}
	}
	runDebug(t, L, debugSrc)
	if len(frames) != 2 || frames[0].Line != 4 || frames[1].Line != 9 || frames[1].Name != "" || frames[0].Name == "" {
		t.Fatalf("frames = %+v", frames)
	}
	names := func(l []LocalVar) (out []string) {
		for _, v := range l {
			out = append(out, v.Name)
		}
		return
	}
	if got := names(inner); !reflect.DeepEqual(got, []string{"x", "y"}) {
		t.Fatalf("inner locals = %v", got)
	}
	if inner[0].Value != float64(4) || inner[1].Value != float64(5) {
		t.Fatalf("inner values = %+v", inner)
	}
	// At line 9 the loop is over: a and f are in scope, the loop variable is not.
	if got := names(outer); !reflect.DeepEqual(got, []string{"a", "f"}) {
		t.Fatalf("outer locals = %v", got)
	}
	if outer[0].Value != float64(4) {
		t.Fatalf("a = %v, want 4", outer[0].Value)
	}
	if len(L.DebugFrames()) != 0 {
		t.Fatal("frames left behind after the run")
	}
}

func TestDebugLocalNotVisibleBeforeItsStatement(t *testing.T) {
	L := NewState()
	var got []string
	L.LineHook = func(line int) {
		if line == 2 {
			for _, v := range L.DebugLocals(0) {
				got = append(got, v.Name)
			}
		}
	}
	runDebug(t, L, "local a = 1\nlocal b = 2\nreturn b")
	if !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("locals at line 2 = %v, want [a]", got)
	}
}

func TestDebugHookNotReentered(t *testing.T) {
	L := NewState()
	calls := 0
	L.LineHook = func(int) {
		calls++
		// Code run from inside the hook is not stepped.
		cl, err := L.CompileDebug("local z = 1\nreturn z", "ldb")
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := L.PCall(cl); err != nil {
			t.Error(err)
		}
	}
	runDebug(t, L, "local a = 1\nreturn a")
	if calls != 2 {
		t.Fatalf("hook calls = %d, want 2", calls)
	}
}

func TestDebugFramesUnwoundByError(t *testing.T) {
	L := NewState()
	cl, err := L.CompileDebug("local function f() error('x') end\nlocal ok = pcall(f)\nreturn ok", "user_script")
	if err != nil {
		t.Fatal(err)
	}
	rets, err := L.PCall(cl)
	if err != nil || len(rets) != 1 || rets[0] != false {
		t.Fatalf("rets = %v, err = %v", rets, err)
	}
	if n := len(L.DebugFrames()); n != 0 {
		t.Fatalf("%d frames left after an error was caught", n)
	}
}

func TestPlainCompileNeverCallsHook(t *testing.T) {
	L := NewState()
	L.LineHook = func(int) { t.Error("line hook called for a chunk from Compile") }
	cl, err := L.Compile(debugSrc, "user_script")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := L.PCall(cl); err != nil {
		t.Fatal(err)
	}
}

func TestDebugHookCanAbort(t *testing.T) {
	L := NewState()
	L.LineHook = func(line int) {
		if line == 2 {
			L.Error("stop here")
		}
	}
	cl, err := L.CompileDebug("local a = 1\nlocal b = 2\nreturn b", "user_script")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := L.PCall(cl); err == nil || err.Error() != "stop here" {
		t.Fatalf("err = %v, want the hook's error", err)
	}
	// The state stays usable and not marked as inside a hook.
	runDebug(t, L, "return 1")
}
