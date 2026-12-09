// Interpreter benchmarks for the statement paths the line hook touches: they
// show that a chunk from Compile pays nothing for the debugger support, and
// what a debug-compiled chunk costs.
package lua

import "testing"

const benchSrc = `
local function fib(n) if n < 2 then return n end return fib(n-1) + fib(n-2) end
local t = {}
for i = 1, 200 do t[i] = i * 2 end
local sum = 0
for i = 1, #t do sum = sum + t[i] end
local j = 0
while j < 200 do j = j + 1 end
return fib(15) + sum + j
`

func benchRun(b *testing.B, debug bool) {
	L := NewState()
	cl, err := L.Compile(benchSrc, "bench")
	if debug {
		cl, err = L.CompileDebug(benchSrc, "bench")
		L.LineHook = func(int) {}
	}
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := L.PCall(cl); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkRun is the ordinary path: a chunk from Compile.
func BenchmarkRun(b *testing.B) { benchRun(b, false) }

// BenchmarkRunDebug is a chunk from CompileDebug with an empty hook.
func BenchmarkRunDebug(b *testing.B) { benchRun(b, true) }
