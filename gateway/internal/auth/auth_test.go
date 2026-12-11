// Tests of token file validation, lookup, prefix templates, reloads, the
// token bucket and tickets.

package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func entry(token string) Entry {
	return Entry{Name: "t1", SHA256: HashToken(token), Subject: "alice", KeyPrefix: "app:{sub}:", ChannelPrefix: "chat:{sub}:", Ops: []string{"read", "write"}}
}

func TestLookup(t *testing.T) {
	s, err := NewStore([]Entry{entry("secret-token")})
	if err != nil {
		t.Fatal(err)
	}
	g, ok := s.Lookup("secret-token")
	if !ok {
		t.Fatal("valid token rejected")
	}
	if g.KeyPrefix != "app:alice:" || g.ChannelPrefix != "chat:alice:" {
		t.Errorf("prefixes = %q %q", g.KeyPrefix, g.ChannelPrefix)
	}
	if !g.Allows(OpRead) || !g.Allows(OpWrite) || g.Allows(OpPublish) || g.Allows(OpRead|OpSubscribe) {
		t.Errorf("ops = %v", g.Ops)
	}
	for _, bad := range []string{"", "secret-tokeN", "secret-token ", HashToken("secret-token")} {
		if _, ok := s.Lookup(bad); ok {
			t.Errorf("Lookup(%q) succeeded", bad)
		}
	}
}

func TestEntryValidation(t *testing.T) {
	cases := map[string]func(*Entry){
		"no name":              func(e *Entry) { e.Name = "" },
		"bad hash":             func(e *Entry) { e.SHA256 = "abc" },
		"no ops":               func(e *Entry) { e.Ops = nil },
		"unknown op":           func(e *Entry) { e.Ops = []string{"admin"} },
		"empty key prefix":     func(e *Entry) { e.KeyPrefix = "" },
		"sub without subject":  func(e *Entry) { e.Subject = "" },
		"subject with colon":   func(e *Entry) { e.Subject = "a:b" },
		"subject with brace":   func(e *Entry) { e.Subject = "a}b" },
		"control in prefix":    func(e *Entry) { e.KeyPrefix = "a\nb:" },
		"publish no channel":   func(e *Entry) { e.Ops = []string{"publish"}; e.ChannelPrefix = "" },
		"negative rate":        func(e *Entry) { e.Rate = -1 },
		"user without pw":      func(e *Entry) { e.UpstreamUser = "app" },
		"pw without user":      func(e *Entry) { e.UpstreamPasswordEnv = "X" },
		"user with unset env":  func(e *Entry) { e.UpstreamUser = "app"; e.UpstreamPasswordEnv = "DISTCACHE_GATEWAY_TEST_UNSET_VAR" },
		"both password inputs": func(e *Entry) { e.UpstreamUser = "app"; e.UpstreamPasswordEnv = "A"; e.UpstreamPasswordFile = "/x" },
	}
	for name, mutate := range cases {
		e := entry("x")
		mutate(&e)
		if _, err := NewStore([]Entry{e}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	a, b := entry("x"), entry("y")
	b.Name = "t1"
	if _, err := NewStore([]Entry{a, b}); err == nil {
		t.Error("duplicate names accepted")
	}
	b.Name, b.SHA256 = "t2", a.SHA256
	if _, err := NewStore([]Entry{a, b}); err == nil {
		t.Error("duplicate hashes accepted")
	}
}

func TestHashTagPrefixKeepsBraces(t *testing.T) {
	e := entry("x")
	e.KeyPrefix = "{u:{sub}}:"
	s, err := NewStore([]Entry{e})
	if err != nil {
		t.Fatal(err)
	}
	g, _ := s.Lookup("x")
	if g.KeyPrefix != "{u:alice}:" {
		t.Errorf("prefix = %q, want {u:alice}:", g.KeyPrefix)
	}
}

func TestUpstreamPasswordFromFile(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "pw")
	if err := os.WriteFile(pw, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := entry("x")
	e.UpstreamUser, e.UpstreamPasswordFile = "app", pw
	s, err := NewStore([]Entry{e})
	if err != nil {
		t.Fatal(err)
	}
	g, _ := s.Lookup("x")
	if g.Upstream == nil || g.Upstream.User != "app" || g.Upstream.Password != "s3cret" {
		t.Errorf("upstream = %+v", g.Upstream)
	}
	if strings.Contains(g.Upstream.String(), "s3cret") {
		t.Error("Credentials.String shows the password")
	}
}

func TestLoadFileAndReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tokens.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"tokens":[{"name":"a","sha256":"` + HashToken("ta") + `","key_prefix":"a:","ops":["read"],"rate":1,"burst":1}]}`)
	s, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	g, ok := s.Lookup("ta")
	if !ok {
		t.Fatal("token a missing")
	}
	now := time.Now()
	if ok, _ := g.Limiter().Allow(now); !ok {
		t.Fatal("first request limited")
	}
	// Reload with another token added: a's bucket (still empty) carries over.
	write(`{"tokens":[{"name":"a","sha256":"` + HashToken("ta") + `","key_prefix":"a:","ops":["read"],"rate":1,"burst":1},
	 {"name":"b","sha256":"` + HashToken("tb") + `","key_prefix":"b:","ops":["read"]}]}`)
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	g2, _ := s.Lookup("ta")
	if ok, _ := g2.Limiter().Allow(now); ok {
		t.Error("reload refilled the rate limit bucket")
	}
	if _, ok := s.Lookup("tb"); !ok {
		t.Error("new token missing after reload")
	}
	// A broken file keeps the previous tokens.
	write(`{"tokens":[{"name":"a","sha256":"zz"}]}`)
	if err := s.Reload(); err == nil {
		t.Fatal("broken file accepted")
	}
	if _, ok := s.Lookup("tb"); !ok {
		t.Error("failed reload dropped the tokens")
	}
	// Unknown fields are refused (a typo must not silently widen access).
	write(`{"tokens":[{"name":"a","sha256":"` + HashToken("ta") + `","key_prefix":"a:","ops":["read"],"keyprefix":"x"}]}`)
	if err := s.Reload(); err == nil {
		t.Error("unknown field accepted")
	}
}

func TestBucket(t *testing.T) {
	b := NewBucket(2, 3)
	now := time.Unix(1000, 0)
	for i := range 3 {
		if ok, _ := b.Allow(now); !ok {
			t.Fatalf("request %d within burst limited", i)
		}
	}
	ok, retry := b.Allow(now)
	if ok {
		t.Fatal("request past burst allowed")
	}
	if retry <= 0 || retry > 500*time.Millisecond {
		t.Errorf("retry after %v, want (0, 500ms]", retry)
	}
	if ok, _ := b.Allow(now.Add(500 * time.Millisecond)); !ok {
		t.Error("no token after 500 ms at 2/s")
	}
	if ok, _ := b.Allow(now.Add(500 * time.Millisecond)); ok {
		t.Error("second token after 500 ms at 2/s")
	}
	// A long pause refills only up to the burst.
	later := now.Add(time.Hour)
	n := 0
	for {
		if ok, _ := b.Allow(later); !ok {
			break
		}
		n++
	}
	if n != 3 {
		t.Errorf("after an hour %d requests passed, want the burst of 3", n)
	}
}

func TestTickets(t *testing.T) {
	tk := NewTickets(30*time.Second, 2)
	now := time.Now()
	id, err := tk.Issue("g", "news", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tk.Redeem(id, "other", now); ok {
		t.Error("ticket redeemed for another channel")
	}
	// A failed redemption still consumes the ticket.
	if _, ok := tk.Redeem(id, "news", now); ok {
		t.Error("ticket redeemed twice")
	}
	id, _ = tk.Issue("g", "news", now)
	if g, ok := tk.Redeem(id, "news", now); !ok || g != "g" {
		t.Errorf("Redeem = %q %v", g, ok)
	}
	id, _ = tk.Issue("g", "news", now)
	if _, ok := tk.Redeem(id, "news", now.Add(31*time.Second)); ok {
		t.Error("expired ticket redeemed")
	}
	_, _ = tk.Issue("g", "a", now)
	_, _ = tk.Issue("g", "b", now)
	if _, err := tk.Issue("g", "c", now); err != ErrTooManyTickets {
		t.Errorf("third outstanding ticket: %v, want ErrTooManyTickets", err)
	}
	if _, err := tk.Issue("g", "c", now.Add(time.Minute)); err != nil {
		t.Errorf("issue after expiry sweep: %v", err)
	}
}

func TestNewToken(t *testing.T) {
	tok, hash := NewToken()
	if !strings.HasPrefix(tok, "dcg_") || len(tok) < 40 || hash != HashToken(tok) || len(hash) != 64 {
		t.Errorf("NewToken = %q %q", tok, hash)
	}
	if tok2, _ := NewToken(); tok2 == tok {
		t.Error("two tokens are equal")
	}
}
