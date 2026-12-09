// Tests that XACK, and XACKDEL when it deletes nothing, leave the key
// unsignalled the way Redis 8.4 does: xackCommand and xackdelCommand count
// the acknowledgement as a change (so it propagates) but never call
// signalModifiedKey nor notifyKeyspaceEvent for it, so no keyspace event
// fires and a WATCH on the key stays valid.
package server_test

import (
	"strings"
	"testing"
)

// TestStreamAckKeepsKeyUnsignalled checks XACK fires no keyspace event.
func TestStreamAckKeepsKeyUnsignalled(t *testing.T) {
	_, mk := newSession(t)
	sub, w := mk(), mk()
	for _, cmd := range [][]string{
		{"XADD", "n", "1-0", "f", "1"}, {"XADD", "n", "2-0", "f", "2"},
		{"XGROUP", "CREATE", "n", "g", "0"},
		{"XREADGROUP", "GROUP", "g", "c", "STREAMS", "n", ">"},
	} {
		if got := sessionDo(t, w, cmd...); strings.HasPrefix(got, "-") {
			t.Fatalf("%v: %s", cmd, got)
		}
	}
	expectReply(t, w, "+OK", "CONFIG", "SET", "notify-keyspace-events", "KEA")
	expectReply(t, sub, `*["psubscribe", "__keyspace@0__:*", :1]`, "PSUBSCRIBE", "__keyspace@0__:*")
	expectReply(t, w, ":1", "XACK", "n", "g", "1-0")
	sessionNoPush(t, sub)
}

// TestStreamAckKeepsWatchValid checks neither XACK nor an XACKDEL that
// deletes nothing aborts a transaction watching the key, while an XACKDEL
// that deletes an entry does.
func TestStreamAckKeepsWatchValid(t *testing.T) {
	_, mk := newSession(t)
	watcher, w := mk(), mk()
	for _, cmd := range [][]string{
		{"XADD", "n", "1-0", "f", "1"}, {"XADD", "n", "2-0", "f", "2"}, {"XADD", "n", "3-0", "f", "3"},
		{"XGROUP", "CREATE", "n", "g", "0"}, {"XGROUP", "CREATE", "n", "g2", "0"},
		{"XREADGROUP", "GROUP", "g", "c", "STREAMS", "n", ">"},
	} {
		if got := sessionDo(t, w, cmd...); strings.HasPrefix(got, "-") {
			t.Fatalf("%v: %s", cmd, got)
		}
	}
	for _, tc := range []struct {
		name  string
		cmd   []string
		reply string
		valid bool
	}{
		{"XACK", []string{"XACK", "n", "g", "1-0"}, ":1", true},
		// g2 has read nothing, so ACKED acknowledges in g and deletes nothing.
		{"XACKDEL acked only", []string{"XACKDEL", "n", "g", "ACKED", "IDS", "1", "2-0"}, "*[:2]", true},
		{"XACKDEL deleting", []string{"XACKDEL", "n", "g", "KEEPREF", "IDS", "1", "3-0"}, "*[:1]", false},
	} {
		expectReply(t, watcher, "+OK", "WATCH", "n")
		expectReply(t, w, tc.reply, tc.cmd...)
		expectReply(t, watcher, "+OK", "MULTI")
		expectReply(t, watcher, "+QUEUED", "PING")
		want := `*["PONG"]`
		if !tc.valid {
			want = "(nil-array)"
		}
		if got := sessionDo(t, watcher, "EXEC"); got != want && !(tc.valid && got == "*[+PONG]") {
			t.Errorf("%s: EXEC = %s, want %s", tc.name, got, want)
		}
	}
}
