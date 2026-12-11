// What a Lua VM keeps of a reply once it is back in the pool.
package server

import (
	"strings"
	"testing"
)

// TestPutVM_DropsLargeReply: an idle VM must not hold on to the buffer of a
// large reply, which maxmemory does not count.
func TestPutVM_DropsLargeReply(t *testing.T) {
	e := newScriptEngine(nil)
	for _, tc := range []struct {
		name string
		size int
		keep bool
	}{
		{"small", 100, true},
		{"large", 4 * replyKeep, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := &luaVM{resp: 2} // of no pool, so putVM only cleans it
			w := vm.replyWriter()
			w.WriteBulkString(strings.Repeat("x", tc.size))
			if _, err := vm.readReply(w.Bytes()); err != nil {
				t.Fatal(err)
			}
			e.putVM(vm)
			if kept := vm.reply != nil; kept != tc.keep {
				t.Errorf("reply writer kept = %v, want %v", kept, tc.keep)
			}
			// The source reader refers to the same buffer.
			if n := vm.replySrc.Size(); n != 0 {
				t.Errorf("reply source still refers to %d bytes", n)
			}
		})
	}
}
