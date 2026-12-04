// Tests for the monitor package: parsing MONITOR lines, masking values,
// filtering and the per-second rate limiter.

package monitor

import (
	"reflect"
	"testing"
	"time"
)

// TestParseLine checks that ParseLine inverts the server's line format,
// including escapes, script lines and malformed input.
func TestParseLine(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    Line
		wantErr bool
	}{
		{"escapes", `1733300000.123456 [0 127.0.0.1:5000] "SET" "a\"b" "\xff\n"`,
			Line{Time: "1733300000.123456", DB: 0, Addr: "127.0.0.1:5000", Args: []string{"SET", `a"b`, "\xff\n"}}, false},
		{"lua", `1733300000.000001 [3 lua] "INCR" "c"`,
			Line{Time: "1733300000.000001", DB: 3, Addr: "lua", Args: []string{"INCR", "c"}}, false},
		{"backslash", `1.000000 [0 1.2.3.4:1] "SET" "a\\b" "\t\r\a\b"`,
			Line{Time: "1.000000", Addr: "1.2.3.4:1", Args: []string{"SET", `a\b`, "\t\r\a\b"}}, false},
		{"ipv6", `1.000000 [0 [::1]:6000] "PING"`,
			Line{Time: "1.000000", Addr: "[::1]:6000", Args: []string{"PING"}}, false},
		{"no address", `1.000000 [0 ] "PING"`,
			Line{Time: "1.000000", Args: []string{"PING"}}, false},
		{"empty arg", `1.000000 [0 a:1] "SET" ""`,
			Line{Time: "1.000000", Addr: "a:1", Args: []string{"SET", ""}}, false},
		{"unterminated quote", `1.0 [0 a:1] "SET`, Line{}, true},
		{"missing bracket", `1.0 [0 a:1 "SET"`, Line{}, true},
		{"bad escape", `1.0 [0 a:1] "\q"`, Line{}, true},
		{"bad hex", `1.0 [0 a:1] "\xzz"`, Line{}, true},
		{"bad db", `1.0 [x a:1] "SET"`, Line{}, true},
		{"junk after quote", `1.0 [0 a:1] "SET"x`, Line{}, true},
		{"empty", ``, Line{}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseLine(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ParseLine(%q) error = %v, wantErr %v", tc.in, err, tc.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseLine(%q) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}

// TestMask checks that only the command and the keys survive masking.
func TestMask(t *testing.T) {
	tests := []struct {
		args []string
		keys []int
		want []string
	}{
		{[]string{"SET", "k", "v"}, []int{1}, []string{"SET", "k", "…"}},
		{[]string{"MSET", "a", "1", "b", "2"}, []int{1, 3}, []string{"MSET", "a", "…", "b", "…"}},
		{[]string{"PING"}, nil, []string{"PING"}},
		{[]string{"SET", "k"}, []int{5}, []string{"SET", "…"}},
	}
	for _, tc := range tests {
		if got := Mask(tc.args, tc.keys); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Mask(%q, %v) = %q, want %q", tc.args, tc.keys, got, tc.want)
		}
	}
}

// TestFilter checks the command and key-pattern filters.
func TestFilter(t *testing.T) {
	set := []string{"SET", "k", "v"}
	mset := []string{"MSET", "x", "1", "user:1", "2"}
	get := []string{"GET", "other"}
	tests := []struct {
		name string
		f    Filter
		args []string
		keys []int
		want bool
	}{
		{"cmd case", Filter{Cmd: "set"}, set, []int{1}, true},
		{"cmd other", Filter{Cmd: "set"}, get, []int{1}, false},
		{"key any", Filter{KeyPattern: "user:*"}, mset, []int{1, 3}, true},
		{"key none", Filter{KeyPattern: "user:*"}, get, []int{1}, false},
		{"key no positions", Filter{KeyPattern: "*"}, []string{"PING"}, nil, false},
		{"empty", Filter{}, get, []int{1}, true},
		{"both", Filter{Cmd: "mset", KeyPattern: "user:*"}, mset, []int{1, 3}, true},
	}
	for _, tc := range tests {
		if got := tc.f.Match(tc.args, tc.keys); got != tc.want {
			t.Errorf("%s: Match = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestLimiter checks the fixed one-second window and the cumulative count.
func TestLimiter(t *testing.T) {
	l := NewLimiter(50)
	t0 := time.Unix(1733300000, 0)
	allowed := 0
	for i := 0; i < 80; i++ {
		if l.Allow(t0.Add(time.Duration(i) * time.Millisecond)) {
			allowed++
		}
	}
	if allowed != 50 || l.Skipped() != 30 {
		t.Fatalf("first second: allowed %d skipped %d, want 50 and 30", allowed, l.Skipped())
	}
	allowed = 0
	for i := 0; i < 50; i++ {
		if l.Allow(t0.Add(time.Second + time.Duration(i)*time.Millisecond)) {
			allowed++
		}
	}
	if allowed != 50 || l.Skipped() != 30 {
		t.Fatalf("next second: allowed %d skipped %d, want 50 and 30", allowed, l.Skipped())
	}
}
