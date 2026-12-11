package main

// These tests run against a real server. Set DISTCACHE_ADDR=host:port; when it
// is unset they try localhost:7390 and skip if nothing answers there.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// newTestStore returns a Store on a fresh key prefix and deletes its keys
// when the test ends.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	addr, set := os.LookupEnv("DISTCACHE_ADDR")
	if !set {
		addr = "localhost:7390"
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, Password: os.Getenv("DISTCACHE_PASSWORD")})
	ctx := context.Background()
	if err := rdb.Ping(ctx).Err(); err != nil {
		rdb.Close()
		if set {
			t.Fatalf("DISTCACHE_ADDR=%s: %v", addr, err)
		}
		t.Skipf("no server on %s (set DISTCACHE_ADDR): %v", addr, err)
	}
	b := make([]byte, 4)
	rand.Read(b)
	prefix := "ex:fs:test:" + hex.EncodeToString(b) + ":"
	t.Cleanup(func() {
		keys, _ := rdb.Keys(ctx, prefix+"*").Result()
		if len(keys) > 0 {
			rdb.Del(ctx, keys...)
		}
		rdb.Close()
	})
	return NewStore(rdb, prefix)
}

func TestSession(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	id, err := s.CreateSession(ctx, "ann")
	if err != nil {
		t.Fatal(err)
	}
	if name, err := s.Session(ctx, id); err != nil || name != "ann" {
		t.Fatalf("Session = %q, %v", name, err)
	}
	if ttl := s.rdb.TTL(ctx, s.key("session", id)).Val(); ttl <= 0 || ttl > s.SessionTTL {
		t.Fatalf("session TTL = %v", ttl)
	}
	if err := s.DeleteSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, id); !errors.Is(err, ErrNoSession) {
		t.Fatalf("after logout: %v, want ErrNoSession", err)
	}
	if _, err := s.Session(ctx, "nope"); !errors.Is(err, ErrNoSession) {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestRateLimit(t *testing.T) {
	s := newTestStore(t)
	l := Limit{3, 500 * time.Millisecond}
	ctx := context.Background()
	for i := range 3 {
		if ok, _, err := s.Allow(ctx, "chat", "sid:a", l); err != nil || !ok {
			t.Fatalf("call %d: ok=%v err=%v", i+1, ok, err)
		}
	}
	ok, retry, err := s.Allow(ctx, "chat", "sid:a", l)
	if err != nil || ok {
		t.Fatalf("4th call allowed (ok=%v, err=%v)", ok, err)
	}
	if retry <= 0 || retry > 500*time.Millisecond {
		t.Fatalf("retry = %v", retry)
	}
	// Another key, or another action, has its own counter.
	if ok, _, _ := s.Allow(ctx, "chat", "sid:b", l); !ok {
		t.Fatal("sid:b was limited by sid:a's counter")
	}
	if ok, _, _ := s.Allow(ctx, "score", "sid:a", l); !ok {
		t.Fatal("score was limited by the chat counter")
	}
	time.Sleep(retry + 50*time.Millisecond)
	if ok, _, _ := s.Allow(ctx, "chat", "sid:a", l); !ok {
		t.Fatal("still limited after the window")
	}
}

func TestLeaderboard(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	submit := func(name string, score, wantBest, wantRank int64) {
		t.Helper()
		best, rank, err := s.SubmitScore(ctx, name, score)
		if err != nil || best != wantBest || rank != wantRank {
			t.Fatalf("SubmitScore(%s, %d) = %d, %d, %v; want %d, %d", name, score, best, rank, err, wantBest, wantRank)
		}
	}
	submit("ann", 50, 50, 1)
	submit("bob", 80, 80, 1)
	submit("cat", 60, 60, 2)
	submit("bob", 10, 80, 1) // ZADD GT: a lower score never replaces the best

	top, me, err := s.Board(ctx, "ann")
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{{1, "bob", 80}, {2, "cat", 60}, {3, "ann", 50}}
	if len(top) != len(want) {
		t.Fatalf("Top = %v", top)
	}
	for i := range want {
		if top[i] != want[i] {
			t.Fatalf("Top[%d] = %v, want %v", i, top[i], want[i])
		}
	}
	if me == nil || me.Rank != 3 || me.Score != 50 {
		t.Fatalf("Board(ann) me = %v", me)
	}
	if _, me, err := s.Board(ctx, "nobody"); err != nil || me != nil {
		t.Fatalf("Board(nobody) me = %v, %v; want nil", me, err)
	}
	if _, me, err := s.Board(ctx, ""); err != nil || me != nil {
		t.Fatalf("Board(\"\") me = %v, %v; want nil", me, err)
	}

	s.LeaderboardN = 2
	if top, _, _ := s.Board(ctx, ""); len(top) != 2 {
		t.Fatalf("Top with N=2 returned %d rows", len(top))
	}
}

func TestChat(t *testing.T) {
	s := newTestStore(t)
	s.ChatMaxLen = 10
	ctx := context.Background()
	for _, text := range []string{"one", "two", "three"} {
		m, err := s.PostChat(ctx, "ann", text)
		if err != nil || m.ID == "" || m.TS == 0 {
			t.Fatalf("PostChat = %+v, %v", m, err)
		}
	}
	got, err := s.History(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Text != "three" || got[1].Text != "two" || got[0].Name != "ann" {
		t.Fatalf("History = %+v", got)
	}
	// MAXLEN ~ trims approximately, but the stream must stay bounded.
	for range 500 {
		s.PostChat(ctx, "ann", "x")
	}
	if n := s.rdb.XLen(ctx, s.key("chat")).Val(); n > 500 {
		t.Fatalf("stream length %d: MAXLEN ~ did not trim", n)
	}
}

func TestPubSub(t *testing.T) {
	s := newTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ps, err := s.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ps.Close()

	s.SubmitScore(ctx, "ann", 7)
	s.PostChat(ctx, "ann", "hi")
	var got []Event
	for len(got) < 2 {
		m, err := ps.ReceiveMessage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var e Event
		if err := json.Unmarshal([]byte(m.Payload), &e); err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
	}
	if got[0].Type != "score" || got[0].Name != "ann" || got[0].Score != 7 {
		t.Fatalf("first event = %+v", got[0])
	}
	if got[1].Type != "chat" || got[1].Message == nil || got[1].Message.Text != "hi" {
		t.Fatalf("second event = %+v", got[1])
	}
}

func TestStatus(t *testing.T) {
	s := newTestStore(t)
	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.RedisVersion == "" || st.PingMillis <= 0 {
		t.Fatalf("Status = %+v", st)
	}
	t.Logf("server %s, redis_version %s, distcache_version %s, ping %.3fms",
		st.Server, st.RedisVersion, st.DistCacheVersion, st.PingMillis)
}
