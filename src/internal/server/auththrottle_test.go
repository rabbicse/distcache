// Unit tests for the AUTH throttle: free failures, pacing, the window,
// source keys, the source cap, cancellation and the sampled log line.

package server

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// fakeThrottle returns a throttle on a fake clock whose sleep advances that
// clock and records every wait.
func fakeThrottle() (t *authThrottle, clock *time.Time, waits *[]time.Duration) {
	now := time.Unix(1_700_000_000, 0)
	clock = &now
	var ws []time.Duration
	waits = &ws
	t = newAuthThrottle(func() time.Time { return *clock })
	t.sleep = func(ctx context.Context, d time.Duration) error {
		ws = append(ws, d)
		*clock = clock.Add(d)
		return ctx.Err()
	}
	return t, clock, waits
}

// testSource is one IPv4 source.
var testSource = netip.MustParsePrefix("192.0.2.7/32")

// attempt runs one wait and records a failure, as a wrong AUTH does.
func attempt(tb testing.TB, t *authThrottle, src netip.Prefix) {
	tb.Helper()
	if err := t.wait(context.Background(), src); err != nil {
		tb.Fatalf("wait: %v", err)
	}
	t.fail(src, "default", "192.0.2.7:5000")
}

// sum adds durations.
func sum(ds []time.Duration) time.Duration {
	var n time.Duration
	for _, d := range ds {
		n += d
	}
	return n
}

func TestAuthThrottleFreeFailures(t *testing.T) {
	th, _, waits := fakeThrottle()
	for i := 0; i < authFreeFailures; i++ {
		attempt(t, th, testSource)
	}
	if len(*waits) != 0 {
		t.Fatalf("first %d failures waited %v, want no wait", authFreeFailures, *waits)
	}
	attempt(t, th, testSource)
	if len(*waits) != 1 {
		t.Fatalf("attempt %d: waits %v, want one wait", authFreeFailures+1, *waits)
	}
	if d := (*waits)[0]; d < 90*time.Millisecond || d > 110*time.Millisecond {
		t.Fatalf("attempt %d waited %v, want about 100ms", authFreeFailures+1, d)
	}
}

func TestAuthThrottleBurst(t *testing.T) {
	th, _, waits := fakeThrottle()
	for i := 0; i < authFreeFailures+20; i++ {
		attempt(t, th, testSource)
	}
	if got := sum(*waits); got < time.Second {
		t.Fatalf("20 paced attempts waited %v in total, want at least 1s", got)
	}
}

func TestAuthThrottleConcurrentDebt(t *testing.T) {
	// Without the clock moving, reservations queue: 20 attempts that arrive
	// together are spread over at least 2 s.
	th := newAuthThrottle(func() time.Time { return time.Unix(1_700_000_000, 0) })
	for i := 0; i < authFreeFailures; i++ {
		th.fail(testSource, "default", "x")
	}
	var total time.Duration
	for i := 0; i < 20; i++ {
		total = th.reserve(testSource)
	}
	if total < 2*time.Second-time.Millisecond {
		t.Fatalf("20th queued attempt waits %v, want about 2s", total)
	}
}

func TestAuthThrottleWindowExpires(t *testing.T) {
	th, clock, waits := fakeThrottle()
	for i := 0; i < authFreeFailures+3; i++ {
		attempt(t, th, testSource)
	}
	*clock = clock.Add(authWindow)
	*waits = (*waits)[:0]
	if err := th.wait(context.Background(), testSource); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 0 {
		t.Fatalf("after %v without failures the source waited %v, want free", authWindow, *waits)
	}
}

func TestAuthThrottleSuccessKeepsCount(t *testing.T) {
	th, _, waits := fakeThrottle()
	for i := 0; i < authFreeFailures; i++ {
		attempt(t, th, testSource)
	}
	// A successful AUTH waits like any other attempt and records nothing.
	if err := th.wait(context.Background(), testSource); err != nil {
		t.Fatal(err)
	}
	if err := th.wait(context.Background(), testSource); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 2 {
		t.Fatalf("attempts after a success: waits %v, want 2 (success must not clear the count)", *waits)
	}
}

func TestAuthThrottleIPv6Prefix(t *testing.T) {
	a := sourceKey(&net.TCPAddr{IP: net.ParseIP("2001:db8:1:2::1"), Port: 1})
	b := sourceKey(&net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:ffff::9"), Port: 2})
	c := sourceKey(&net.TCPAddr{IP: net.ParseIP("2001:db8:1:3::1"), Port: 3})
	if a != b {
		t.Fatalf("one /64: %v and %v, want the same source", a, b)
	}
	if a == c {
		t.Fatalf("different /64s share source %v", a)
	}
	th, _, waits := fakeThrottle()
	for i := 0; i < authFreeFailures; i++ {
		attempt(t, th, a)
	}
	if err := th.wait(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 {
		t.Fatalf("same /64: waits %v, want 1", *waits)
	}
	if err := th.wait(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 {
		t.Fatalf("other /64 was paced: waits %v", *waits)
	}
}

func TestSourceKey(t *testing.T) {
	cases := []struct {
		addr net.Addr
		want string
	}{
		{&net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 9}, "192.0.2.1/32"},
		{&net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.1"), Port: 9}, "192.0.2.1/32"},
		{&net.TCPAddr{IP: net.ParseIP("2001:db8::5"), Port: 9}, "2001:db8::/64"},
		{&net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 9, Zone: "en0"}, "fe80::/64"},
		{&net.UnixAddr{Name: "/tmp/a.sock", Net: "unix"}, unixSource.String()},
		{&net.UnixAddr{Name: "", Net: "unix"}, unixSource.String()},
	}
	for _, tc := range cases {
		if got := sourceKey(tc.addr).String(); got != tc.want {
			t.Errorf("sourceKey(%v) = %s, want %s", tc.addr, got, tc.want)
		}
	}
	if sourceKey(nil).IsValid() {
		t.Error("sourceKey(nil) is valid, want the zero prefix")
	}
}

func TestAuthThrottleSourceCap(t *testing.T) {
	th, _, _ := fakeThrottle()
	first := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 0, 0, 0}), 32)
	for i := 0; i <= authMaxSources; i++ {
		ip := netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)})
		th.fail(netip.PrefixFrom(ip, 32), "default", "x")
	}
	if n := th.len(); n != authMaxSources {
		t.Fatalf("tracked sources: %d, want %d", n, authMaxSources)
	}
	if th.tracked(first) {
		t.Fatal("the oldest source is still tracked after the cap was passed")
	}
	last := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 1, 0, 0}), 32)
	if !th.tracked(last) {
		t.Fatal("the newest source is not tracked")
	}
}

func TestAuthThrottleCancel(t *testing.T) {
	th := newAuthThrottle(time.Now)
	for i := 0; i < authFreeFailures; i++ {
		th.fail(testSource, "default", "x")
	}
	for i := 0; i < 100; i++ { // 10 s of debt
		th.reserve(testSource)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	err := th.wait(ctx, testSource)
	if err != context.Canceled {
		t.Fatalf("wait after cancel: %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("cancelled wait took %v", d)
	}
}

func TestAuthThrottleLogSampled(t *testing.T) {
	th, clock, _ := fakeThrottle()
	var buf bytes.Buffer
	th.log = slog.New(slog.NewTextHandler(&buf, nil))
	other := netip.MustParsePrefix("198.51.100.1/32")
	th.fail(testSource, "default", "192.0.2.7:1")
	for i := 0; i < 2; i++ {
		th.fail(testSource, "default", "192.0.2.7:1")
	}
	for i := 0; i < 3; i++ {
		th.fail(other, "alice", "198.51.100.1:2")
	}
	if n := strings.Count(buf.String(), "failed AUTH attempts"); n != 1 {
		t.Fatalf("log lines within %v: %d, want 1:\n%s", authLogEvery, n, buf.String())
	}
	*clock = clock.Add(authLogEvery)
	th.fail(other, "bob", "198.51.100.1:3")
	out := buf.String()
	want := "6 failed AUTH attempts from 2 sources in the last 10s; most recent from 198.51.100.1:3 for user bob"
	if !strings.Contains(out, want) {
		t.Fatalf("log missing %q:\n%s", want, out)
	}
}

// pacedFixedThrottle returns a throttle on a clock that never moves, with
// testSource already paced; its sleep returns ctx.Err() without waiting.
func pacedFixedThrottle() *authThrottle {
	th := newAuthThrottle(func() time.Time { return time.Unix(1_700_000_000, 0) })
	th.sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	for i := 0; i < authFreeFailures; i++ {
		th.fail(testSource, "default", "x")
	}
	return th
}

func TestAuthThrottleCancelledWaitsGiveTokensBack(t *testing.T) {
	th := pacedFixedThrottle()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 1000; i++ {
		if err := th.wait(ctx, testSource); err != context.Canceled {
			t.Fatalf("cancelled wait %d: %v, want context.Canceled", i, err)
		}
	}
	if d := th.reserve(testSource); d < 90*time.Millisecond || d > 110*time.Millisecond {
		t.Fatalf("wait after 1000 cancelled attempts: %v, want about 100ms", d)
	}
}

func TestAuthThrottleWaitCapped(t *testing.T) {
	th := pacedFixedThrottle()
	var d time.Duration
	for i := 0; i < 10_000; i++ {
		d = th.reserve(testSource)
	}
	if d > authWindow {
		t.Fatalf("wait after 10000 queued attempts: %v, want at most %v", d, authWindow)
	}
}

// TestIsAuthAttempt checks the ASCII case-folding match that decides which
// commands the AUTH throttle looks at: AUTH and HELLO ... AUTH in any case,
// and nothing that only resembles them.
func TestIsAuthAttempt(t *testing.T) {
	tests := []struct {
		args []string
		want bool
	}{
		{[]string{"AUTH", "pw"}, true},
		{[]string{"aUtH", "pw"}, true},
		{[]string{"HELLO", "3", "AUTH", "default", "pw"}, true},
		{[]string{"hello", "3", "auth", "default", "pw"}, true},
		{[]string{"HELLO", "3", "SETNAME", "auth"}, false},
		{[]string{"HELLO", "3"}, false},
		{[]string{"GET", "k"}, false},
		{[]string{"AUTHX", "pw"}, false},
		{[]string{"AU\x54H", "pw"}, true},
		{[]string{"A\x15TH", "pw"}, false}, // 0x15|0x20 is 0x35, not 'u'
		{[]string{"\xc1UTH", "pw"}, false}, // a non-ASCII byte never folds
		{[]string{"HELL\x0f", "3", "AUTH", "u", "p"}, false},
	}
	for _, tc := range tests {
		args := make([][]byte, len(tc.args))
		for i, a := range tc.args {
			args[i] = []byte(a)
		}
		if got := isAuthAttempt(args); got != tc.want {
			t.Errorf("isAuthAttempt(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}
