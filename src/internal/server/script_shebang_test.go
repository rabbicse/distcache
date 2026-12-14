// Tests of the "#!lua flags=..." shebang line of EVAL scripts, compared with
// a real Redis when one is available.
package server_test

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

func TestEvalShebang(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	d := testutil.MustDial(t, addr)
	defer func() { _ = d.Close() }()
	var r *testutil.Client
	if raddr, ok := testutil.StartRedis(t); ok {
		r = testutil.MustDial(t, raddr)
		defer func() { _ = r.Close() }()
		defer func() { _, _ = r.Do("CONFIG", "SET", "maxmemory", "0") }()
		if _, err := r.Do("SCRIPT", "FLUSH"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Do("DEL", "k"); err != nil {
			t.Fatal(err)
		}
	}
	// check runs cmd on both servers; want, when not empty, is the reply
	// expected (a prefix when it ends in "*").
	check := func(want string, cmd ...string) {
		t.Helper()
		got := d.DoS(cmd...)
		if r != nil {
			if rgot := r.DoS(cmd...); rgot != got {
				t.Errorf("%q: got %s, Redis %s", cmd, got, rgot)
			}
		}
		if p, ok := strings.CutSuffix(want, "*"); ok {
			if !strings.HasPrefix(got, p) {
				t.Errorf("%q: got %s, want %s", cmd, got, want)
			}
		} else if want != "" && got != want {
			t.Errorf("%q: got %s, want %s", cmd, got, want)
		}
	}
	check(":1", "EVAL", "#!lua\nreturn 1", "0")
	check(":1", "EVAL", "#!lua flags=no-writes,allow-oom\nreturn 1", "0")
	check(":1", "EVAL", "#!lua flags=\nreturn 1", "0")
	check("-ERR Unexpected flag in script shebang: bogus", "EVAL", "#!lua flags=bogus\nreturn 1", "0")
	check("-ERR Unexpected engine in script shebang: #!python", "EVAL", "#!python\nreturn 1", "0")
	check("-ERR Unknown lua shebang option: foo=bar", "EVAL", "#!lua foo=bar\nreturn 1", "0")
	check("-ERR Invalid script shebang", "EVAL", "#!lua", "0")
	check("-ERR Write commands are not allowed from read-only scripts*", "EVAL",
		"#!lua flags=no-writes\nreturn redis.call('set','k','v')", "0")
	check("+OK", "EVAL", "#!lua\nreturn redis.call('set','k','v')", "0")
	check("-ERR Can not execute a script with write flag using *_ro command.", "EVAL_RO", "#!lua\nreturn 1", "0")
	check(":1", "EVAL_RO", "#!lua flags=no-writes\nreturn 1", "0")
	check(":1", "EVAL_RO", "return 1", "0")
	// The shebang line keeps its line feed: errors name the right line.
	check("-ERR user_script:2: *", "EVAL", "#!lua\nerror('boom')", "0")

	// SCRIPT LOAD parses the line too; EVALSHA runs the loaded script.
	check("-ERR Unexpected flag in script shebang: nope", "SCRIPT", "LOAD", "#!lua flags=nope\nreturn 1")
	v, err := d.Do("SCRIPT", "LOAD", "#!lua flags=no-writes\nreturn 2")
	if err != nil || len(v.Str) != 40 {
		t.Fatalf("SCRIPT LOAD: %v %s", err, testutil.Render(v, false))
	}
	if r != nil {
		if _, err := r.Do("SCRIPT", "LOAD", "#!lua flags=no-writes\nreturn 2"); err != nil {
			t.Fatal(err)
		}
	}
	check(":2", "EVALSHA", string(v.Str), "0")
	check(":2", "EVALSHA_RO", string(v.Str), "0")

	// Over maxmemory a script with a shebang line needs allow-oom or
	// no-writes; one without keeps the old behaviour.
	if _, err := d.Do("CONFIG", "SET", "maxmemory", "1"); err != nil {
		t.Fatal(err)
	}
	if r != nil {
		if _, err := r.Do("CONFIG", "SET", "maxmemory", "1"); err != nil {
			t.Fatal(err)
		}
	}
	check("-OOM command not allowed when used memory > 'maxmemory'.", "EVAL", "#!lua\nreturn 1", "0")
	check(":1", "EVAL", "#!lua flags=allow-oom\nreturn 1", "0")
	check(":1", "EVAL", "#!lua flags=no-writes\nreturn 1", "0")
	check(":1", "EVAL", "return 1", "0")
	if _, err := d.Do("CONFIG", "SET", "maxmemory", "0"); err != nil {
		t.Fatal(err)
	}
}
