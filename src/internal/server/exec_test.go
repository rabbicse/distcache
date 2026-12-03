// Tests for in-process sessions (exec.go): replies, state kept across calls
// (SELECT, MULTI, watches, subscriptions), blocking-command timeouts, push
// delivery and its buffer limit, Close releasing everything, and command key
// counting for the web console's audit log.

package server

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
)

func newExecServer(t *testing.T) *Server {
	t.Helper()
	return New(config.Default(), nil)
}

func mustExec(t *testing.T, ss *Session, args ...string) resp.Value {
	t.Helper()
	v, err := ss.Exec(args...)
	if err != nil {
		t.Fatalf("Exec(%v): %v", args, err)
	}
	return v
}

func TestExec_SetGet(t *testing.T) {
	s := newExecServer(t)
	if v, err := s.Exec("SET", "k", "v"); err != nil || v.Type != '+' || string(v.Str) != "OK" {
		t.Fatalf("SET: got %+v, %v, want +OK", v, err)
	}
	if v, err := s.Exec("GET", "k"); err != nil || v.Type != '$' || string(v.Str) != "v" {
		t.Fatalf("GET: got %+v, %v, want $v", v, err)
	}
}

func TestSession_KeepsState(t *testing.T) {
	s := newExecServer(t)
	ss := s.NewSession()
	t.Cleanup(ss.Close)
	mustExec(t, ss, "SELECT", "3")
	mustExec(t, ss, "SET", "a", "1")
	if v := mustExec(t, ss, "DBSIZE"); v.Type != ':' || v.Int != 1 {
		t.Fatalf("session DBSIZE: got %+v, want :1", v)
	}
	if v, _ := s.Exec("DBSIZE"); v.Int != 0 {
		t.Fatalf("fresh DBSIZE: got %+v, want :0", v)
	}
}

func TestExec_UnknownCommand(t *testing.T) {
	v, err := newExecServer(t).Exec("NOSUCH", "x")
	if err != nil || v.Type != '-' || !strings.HasPrefix(string(v.Str), "ERR unknown command") {
		t.Fatalf("got %+v, %v, want -ERR unknown command", v, err)
	}
}

func TestExec_BlockingTimeoutArgument(t *testing.T) {
	s := newExecServer(t)
	zero := []struct {
		name string
		args []string
	}{
		{"BLPOP", []string{"BLPOP", "q", "0"}},
		{"BRPOP", []string{"BRPOP", "q", "r", "0"}},
		{"BZPOPMIN", []string{"BZPOPMIN", "q", "0"}},
		{"BZPOPMAX", []string{"BZPOPMAX", "q", "0.0"}},
		{"BLMOVE", []string{"BLMOVE", "a", "b", "LEFT", "RIGHT", "0"}},
		{"BRPOPLPUSH", []string{"BRPOPLPUSH", "a", "b", "0"}},
		{"BLMPOP", []string{"BLMPOP", "0", "1", "q", "LEFT"}},
		{"BZMPOP", []string{"BZMPOP", "0", "1", "q", "MIN"}},
		{"XREAD", []string{"XREAD", "COUNT", "1", "BLOCK", "0", "STREAMS", "q", "$"}},
		{"XREADGROUP", []string{"XREADGROUP", "GROUP", "g", "c", "BLOCK", "0", "STREAMS", "q", ">"}},
		{"lowercase", []string{"blpop", "q", "0"}},
	}
	for _, name := range []string{"BLMPOP", "BZMPOP", "BLPOP", "XREAD", "BLMOVE"} {
		t.Run("bare/"+name, func(t *testing.T) {
			v, err := s.Exec(name)
			if err != nil || v.Type != '-' || !strings.Contains(string(v.Str), "wrong number of arguments") {
				t.Fatalf("got %+v, %v, want wrong-arity error reply", v, err)
			}
		})
	}
	for _, tc := range zero {
		t.Run("zero/"+tc.name, func(t *testing.T) {
			if _, err := s.Exec(tc.args...); !errors.Is(err, ErrWouldBlock) {
				t.Fatalf("got %v, want ErrWouldBlock", err)
			}
		})
	}
	nonzero := []struct {
		name string
		args []string
	}{
		{"BLPOP", []string{"BLPOP", "q", "0.05"}},
		{"BRPOP", []string{"BRPOP", "q", "r", "0.05"}},
		{"BZPOPMIN", []string{"BZPOPMIN", "q", "0.05"}},
		{"BZPOPMAX", []string{"BZPOPMAX", "q", "0.05"}},
		{"BLMOVE", []string{"BLMOVE", "a", "b", "LEFT", "RIGHT", "0.05"}},
		{"BRPOPLPUSH", []string{"BRPOPLPUSH", "a", "b", "0.05"}},
		{"BLMPOP", []string{"BLMPOP", "0.05", "1", "q", "LEFT"}},
		{"BZMPOP", []string{"BZMPOP", "0.05", "1", "q", "MIN"}},
		{"XREAD", []string{"XREAD", "BLOCK", "50", "STREAMS", "q", "$"}},
		{"XREAD key named block", []string{"XREAD", "STREAMS", "BLOCK", "0"}},
		{"XREADGROUP", []string{"XREADGROUP", "GROUP", "g", "c", "BLOCK", "50", "STREAMS", "q", ">"}},
	}
	for _, tc := range nonzero {
		t.Run("nonzero/"+tc.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { _, err := s.Exec(tc.args...); done <- err }()
			select {
			case err := <-done:
				if errors.Is(err, ErrWouldBlock) {
					t.Fatalf("got ErrWouldBlock for non-zero timeout")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("did not return within 2s")
			}
		})
	}
}

func TestExec_BlockingWithTimeout(t *testing.T) {
	s := newExecServer(t)
	start := time.Now()
	v, err := s.Exec("BLPOP", "q", "0.05")
	if err != nil {
		t.Fatal(err)
	}
	if !v.Null {
		t.Fatalf("got %+v, want null array", v)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v, want < 1s", d)
	}
}

func TestExec_BlockingInMultiDoesNotBlock(t *testing.T) {
	ss := newExecServer(t).NewSession()
	t.Cleanup(ss.Close)
	mustExec(t, ss, "MULTI")
	if v := mustExec(t, ss, "BLPOP", "q", "0"); string(v.Str) != "QUEUED" {
		t.Fatalf("got %+v, want QUEUED", v)
	}
}

func TestSession_CloseRemovesSubscription(t *testing.T) {
	s := newExecServer(t)
	ss := s.NewSession()
	mustExec(t, ss, "SUBSCRIBE", "news")
	numsub := func() int64 {
		v, err := s.Exec("PUBSUB", "NUMSUB", "news")
		if err != nil || len(v.Elems) != 2 {
			t.Fatalf("NUMSUB: got %+v, %v", v, err)
		}
		return v.Elems[1].Int
	}
	if n := numsub(); n != 1 {
		t.Fatalf("before Close: NUMSUB got %d, want 1", n)
	}
	if v, _ := s.Exec("PUBLISH", "news", "hi"); v.Int != 1 {
		t.Fatalf("PUBLISH: got %d receivers, want 1", v.Int)
	}
	ss.Close()
	ss.Close() // idempotent
	if n := numsub(); n != 0 {
		t.Fatalf("after Close: NUMSUB got %d, want 0", n)
	}
}

func TestSession_CloseUnwatches(t *testing.T) {
	s := newExecServer(t)
	ss := s.NewSession()
	mustExec(t, ss, "WATCH", "k")
	if s.watches.count.Load() != 1 {
		t.Fatalf("watch count before Close: got %d, want 1", s.watches.count.Load())
	}
	ss.Close()
	s.watches.mu.Lock()
	defer s.watches.mu.Unlock()
	for wk, set := range s.watches.m {
		if _, ok := set[ss.c]; ok {
			t.Fatalf("closed session still watches %v", wk)
		}
	}
	if n := s.watches.count.Load(); n != 0 {
		t.Fatalf("watch count after Close: got %d, want 0", n)
	}
}

func TestSession_CloseReleasesBlockedExec(t *testing.T) {
	s := newExecServer(t)
	ss := s.NewSession()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = ss.Exec("BLPOP", "q", "30")
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !ss.c.blockedNow.Load() {
		if time.Now().After(deadline) {
			t.Fatal("Exec never blocked")
		}
		time.Sleep(time.Millisecond)
	}
	ss.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Exec still blocked 1s after Close")
	}
}

func TestSession_ReadPush(t *testing.T) {
	s := newExecServer(t)
	ss := s.NewSession()
	t.Cleanup(ss.Close)
	mustExec(t, ss, "SUBSCRIBE", "ch")
	if _, err := s.Exec("PUBLISH", "ch", "hello"); err != nil {
		t.Fatal(err)
	}
	v, err := ss.ReadPush(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) != 3 || string(v.Elems[0].Str) != "message" || string(v.Elems[1].Str) != "ch" || string(v.Elems[2].Str) != "hello" {
		t.Fatalf("got %+v, want [message ch hello]", v)
	}
	if _, err := ss.ReadPush(10 * time.Millisecond); err == nil {
		t.Fatal("expected timeout error with no pending push")
	}
}

// waitOverflow polls ReadPush until it reports ErrSessionOverflow, skipping
// frames that were buffered before the limit was crossed.
func waitOverflow(t *testing.T, ss *Session) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := ss.ReadPush(10 * time.Millisecond)
		if errors.Is(err, ErrSessionOverflow) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ReadPush: got %v, want ErrSessionOverflow", err)
		}
	}
}

func TestSession_PushLimitDropsSlowReader(t *testing.T) {
	s := newExecServer(t)
	ss := s.NewSession()
	t.Cleanup(ss.Close)
	ss.SetPushLimit(1024)
	mustExec(t, ss, "SUBSCRIBE", "ch")
	payload := strings.Repeat("x", 100)
	for range 50 { // about 6 KiB of frames, none read
		if _, err := s.Exec("PUBLISH", "ch", payload); err != nil {
			t.Fatal(err)
		}
	}
	waitOverflow(t, ss)
	if _, err := ss.Exec("PING"); !errors.Is(err, ErrSessionOverflow) {
		t.Fatalf("Exec after overflow: got %v, want ErrSessionOverflow", err)
	}
	// Publishing to the dead subscriber must stay harmless.
	if _, err := s.Exec("PUBLISH", "ch", payload); err != nil {
		t.Fatal(err)
	}
	if got := s.stats.evictedClients.Load(); got != 1 {
		t.Fatalf("got evicted_clients %d, want 1", got)
	}
	ss.Close()
	if v := mustExec(t, s.NewSession(), "PUBSUB", "NUMSUB", "ch"); v.Elems[1].Int != 0 {
		t.Fatalf("got NUMSUB %d after Close, want 0", v.Elems[1].Int)
	}
}

func TestSession_PushLimitKeepsReaderThatKeepsUp(t *testing.T) {
	s := newExecServer(t)
	ss := s.NewSession()
	t.Cleanup(ss.Close)
	ss.SetPushLimit(1024)
	mustExec(t, ss, "SUBSCRIBE", "ch")
	payload := strings.Repeat("x", 100)
	for i := range 50 {
		if _, err := s.Exec("PUBLISH", "ch", payload); err != nil {
			t.Fatal(err)
		}
		if _, err := ss.ReadPush(time.Second); err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
	}
	// Replies are not push frames: a reply above the limit still arrives.
	big := strings.Repeat("y", 4096)
	mustExec(t, s.NewSession(), "SET", "big", big)
	ss2 := s.NewSession()
	t.Cleanup(ss2.Close)
	ss2.SetPushLimit(1024)
	if v := mustExec(t, ss2, "GET", "big"); string(v.Str) != big {
		t.Fatalf("GET big: got %d bytes, want %d", len(v.Str), len(big))
	}
}

func TestSession_PushQueueOverflowWithoutConn(t *testing.T) {
	cfg := config.Default()
	cfg.PubsubBufferLimit.Store(16)
	s := New(cfg, nil)
	ss := s.NewSession()
	t.Cleanup(ss.Close)
	mustExec(t, ss, "SUBSCRIBE", "ch")
	// Hold the write mutex so the push goroutine stalls and the queue fills;
	// the overflow path must not touch the nil net.Conn of a Session.
	ss.c.writeMu.Lock()
	for i := range 20 {
		if v, err := s.Exec("PUBLISH", "ch", "m"); err != nil || v.Type == '-' {
			ss.c.writeMu.Unlock()
			t.Fatalf("PUBLISH %d: %v %q", i, err, v.Str)
		}
	}
	ss.c.writeMu.Unlock()
	waitOverflow(t, ss)
}

func TestExec_BlockOptionSkipsGroupNames(t *testing.T) {
	s := newExecServer(t)
	for _, args := range [][]string{
		{"XREADGROUP", "GROUP", "g", "block", "BLOCK", "0", "STREAMS", "s", ">"},
		{"XREADGROUP", "GROUP", "streams", "c", "BLOCK", "0", "STREAMS", "s", ">"},
		{"XREAD", "COUNT", "1", "BLOCK", "0", "STREAMS", "s", "$"},
	} {
		if _, err := s.Exec(args...); !errors.Is(err, ErrWouldBlock) {
			t.Errorf("%v: got %v, want ErrWouldBlock", args, err)
		}
	}
}

func TestServer_CommandKeyCount(t *testing.T) {
	s := newExecServer(t)
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"SET", "a", "b"}, 1},
		{[]string{"MSET", "a", "1", "b", "2"}, 2},
		{[]string{"PING"}, 0},
		{[]string{"nosuch", "x"}, 0},
		{[]string{"GET"}, 0},
	} {
		if got := s.CommandKeyCount(tc.args); got != tc.want {
			t.Errorf("%v: got %d, want %d", tc.args, got, tc.want)
		}
	}
	if got := s.CommandName("sEt"); got != "set" && got != "SET" {
		t.Errorf("CommandName: got %q", got)
	}
	if got := s.CommandName("hunter2"); got != "" {
		t.Errorf("CommandName unknown: got %q", got)
	}
}

func TestExec_XReadLastBlockWins(t *testing.T) {
	s := newExecServer(t)
	if _, err := s.Exec("XREAD", "BLOCK", "1", "BLOCK", "0", "STREAMS", "s", "$"); !errors.Is(err, ErrWouldBlock) {
		t.Errorf("got %v, want ErrWouldBlock", err)
	}
	if v, ok := XReadBlockArg([]string{"XREAD", "BLOCK", "1", "BLOCK", "999999", "STREAMS", "s", "$"}); !ok || v != "999999" {
		t.Errorf("got %q %v, want 999999", v, ok)
	}
}

func TestXRead_KeysSkipOptionValues(t *testing.T) {
	s := newExecServer(t)
	v, err := s.Exec("COMMAND", "GETKEYS", "XREADGROUP", "GROUP", "streams", "c", "STREAMS", "s", ">")
	if err != nil || len(v.Elems) != 1 || string(v.Elems[0].Str) != "s" {
		t.Fatalf("got %+v %v, want [s]", v, err)
	}
	v, err = s.Exec("COMMAND", "GETKEYS", "XREAD", "COUNT", "1", "BLOCK", "5", "STREAMS", "a", "b", "0", "0")
	if err != nil || len(v.Elems) != 2 || string(v.Elems[0].Str) != "a" || string(v.Elems[1].Str) != "b" {
		t.Fatalf("got %+v %v, want [a b]", v, err)
	}
}

func TestXReadGroup_GroupNamedStreamsConcurrentWriters(t *testing.T) {
	s := newExecServer(t)
	mustExec(t, s.NewSession(), "XGROUP", "CREATE", "s", "streams", "$", "MKSTREAM")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ss := s.NewSession()
			defer ss.Close()
			for range 100 {
				if _, err := ss.Exec("XADD", "s", "*", "f", "v"); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		ss := s.NewSession()
		defer ss.Close()
		for range 100 {
			if _, err := ss.Exec("XREADGROUP", "GROUP", "streams", "c", "COUNT", "10", "STREAMS", "s", ">"); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	wg.Wait()
}

func TestExec_SessionDBFollowsSelect(t *testing.T) {
	s := newExecServer(t)
	ss := s.NewSession()
	defer ss.Close()
	if got := ss.DB(); got != 0 {
		t.Fatalf("new session DB() = %d, want 0", got)
	}
	mustExec(t, ss, "SELECT", "3")
	if got := ss.DB(); got != 3 {
		t.Fatalf("after SELECT 3, DB() = %d, want 3", got)
	}
	mustExec(t, ss, "MULTI")
	mustExec(t, ss, "SELECT", "5")
	if got := ss.DB(); got != 3 {
		t.Fatalf("queued SELECT changed DB() to %d", got)
	}
	mustExec(t, ss, "EXEC")
	if got := ss.DB(); got != 5 {
		t.Fatalf("after EXEC, DB() = %d, want 5", got)
	}
}
