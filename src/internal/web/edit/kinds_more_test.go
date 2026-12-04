// Tests for the sorted set, geo, stream, HyperLogLog and key-level builders.

package edit

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// argMap builds a form-field map from alternating names and values.
func argMap(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

// TestBuildMore_Commands pins the commands, guard and RemovesElement flag of
// every kind this file builds.
func TestBuildMore_Commands(t *testing.T) {
	old := Sum([]byte("1.5"))
	tests := []struct {
		name    string
		c       Change
		cmds    [][]string
		g       Guard
		removes bool
	}{
		{"zset score", Change{Kind: KindZsetScore, Key: "z", Args: argMap("member", "m", "score", "2.5"), Old: old},
			[][]string{{"ZADD", "z", "XX", "2.5", "m"}}, Guard{GuardSum, []string{"ZSCORE", "z", "m"}, old}, false},
		{"zset rename", Change{Kind: KindZsetRename, Key: "z", Args: argMap("member", "m", "newmember", "n"), Old: old},
			[][]string{{"ZREM", "z", "m"}, {"ZADD", "z", "<value>", "n"}}, Guard{GuardSum, []string{"ZSCORE", "z", "m"}, old}, false},
		{"zset add", Change{Kind: KindZsetAdd, Key: "z", Args: argMap("member", "m", "score", "-inf")},
			[][]string{{"ZADD", "z", "NX", "-inf", "m"}}, Guard{GuardAbsent, []string{"ZSCORE", "z", "m"}, ""}, false},
		{"zset del", Change{Kind: KindZsetDel, Key: "z", Args: argMap("member", "m")},
			[][]string{{"ZREM", "z", "m"}}, Guard{GuardExists, []string{"ZSCORE", "z", "m"}, ""}, true},
		{"geo move", Change{Kind: KindGeoMove, Key: "g", Args: argMap("member", "m", "lon", "13.4", "lat", "52.5"), Old: old},
			[][]string{{"GEOADD", "g", "XX", "13.4", "52.5", "m"}}, Guard{GuardSum, []string{"ZSCORE", "g", "m"}, old}, false},
		{"geo add", Change{Kind: KindGeoAdd, Key: "g", Args: argMap("member", "m", "lon", "-180", "lat", "85.05112878")},
			[][]string{{"GEOADD", "g", "NX", "-180", "85.05112878", "m"}}, Guard{GuardAbsent, []string{"ZSCORE", "g", "m"}, ""}, false},
		{"stream add", Change{Kind: KindStreamAdd, Key: "x", Args: argMap("field1", "a", "value1", "1", "field2", "b", "value2", "")},
			[][]string{{"XADD", "x", "*", "a", "1", "b", ""}}, Guard{GuardType, []string{"TYPE", "x"}, "stream"}, false},
		{"stream add skips blank rows", Change{Kind: KindStreamAdd, Key: "x", Args: argMap("field1", "a", "value1", "1", "field2", "", "value2", "", "field3", "c", "value3", "3")},
			[][]string{{"XADD", "x", "*", "a", "1", "c", "3"}}, Guard{GuardType, []string{"TYPE", "x"}, "stream"}, false},
		{"stream del", Change{Kind: KindStreamDel, Key: "x", Args: argMap("id", "1-0")},
			[][]string{{"XDEL", "x", "1-0"}}, Guard{GuardExists, []string{"XRANGE", "x", "1-0", "1-0"}, ""}, false},
		{"hll add", Change{Kind: KindHLLAdd, Key: "p", Args: argMap("element", "e")},
			[][]string{{"PFADD", "p", "e"}}, Guard{GuardType, []string{"TYPE", "p"}, "string"}, false},
		{"ttl set", Change{Kind: KindTTLSet, Key: "k", Args: argMap("seconds", "60", "oldttl", "persistent")},
			[][]string{{"EXPIRE", "k", "60"}}, Guard{GuardTTLState, []string{"PTTL", "k"}, "persistent"}, false},
		{"ttl set at", Change{Kind: KindTTLSet, Key: "k", Args: argMap("at", "1700000000", "oldttl", "expiring")},
			[][]string{{"EXPIREAT", "k", "1700000000"}}, Guard{GuardTTLState, []string{"PTTL", "k"}, "expiring"}, false},
		{"ttl set at in the past", Change{Kind: KindTTLSet, Key: "k", Args: argMap("at", "1", "oldttl", "expiring")},
			[][]string{{"EXPIREAT", "k", "1"}}, Guard{GuardTTLState, []string{"PTTL", "k"}, "expiring"}, false},
		{"ttl remove", Change{Kind: KindTTLRemove, Key: "k"},
			[][]string{{"PERSIST", "k"}}, Guard{GuardTTLState, []string{"PTTL", "k"}, "expiring"}, false},
		{"rename", Change{Kind: KindRename, Key: "k", Args: argMap("newname", "n")},
			[][]string{{"RENAMENX", "k", "n"}}, Guard{GuardExists, []string{"EXISTS", "k"}, ""}, false},
		{"rename replace", Change{Kind: KindRename, Key: "k", Args: argMap("newname", "n", "replace", "on")},
			[][]string{{"RENAME", "k", "n"}}, Guard{GuardExists, []string{"EXISTS", "k"}, ""}, false},
		{"delete", Change{Kind: KindDelete, Key: "k", Args: argMap("oldtype", "hash")},
			[][]string{{"UNLINK", "k"}}, Guard{GuardType, []string{"TYPE", "k"}, "hash"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Build(tc.c)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.Commands, tc.cmds) {
				t.Errorf("commands = %q, want %q", p.Commands, tc.cmds)
			}
			if !reflect.DeepEqual(p.Guard, tc.g) {
				t.Errorf("guard = %+v, want %+v", p.Guard, tc.g)
			}
			if p.RemovesElement != tc.removes {
				t.Errorf("RemovesElement = %v, want %v", p.RemovesElement, tc.removes)
			}
		})
	}
}

// TestBuildCreate_Commands pins the first command of each created type, with
// and without an expiry.
func TestBuildCreate_Commands(t *testing.T) {
	absent := Guard{GuardAbsent, []string{"EXISTS", "k"}, ""}
	tests := []struct {
		typ  string
		args map[string]string
		cmd  []string
	}{
		{"string", argMap("value", "v"), []string{"SET", "k", "v"}},
		{"hash", argMap("field", "f", "value", "v"), []string{"HSET", "k", "f", "v"}},
		{"list", argMap("value", "v"), []string{"RPUSH", "k", "v"}},
		{"set", argMap("member", "m"), []string{"SADD", "k", "m"}},
		{"zset", argMap("member", "m", "score", "3"), []string{"ZADD", "k", "3", "m"}},
		{"stream", argMap("field1", "a", "value1", "1"), []string{"XADD", "k", "*", "a", "1"}},
		{"hll", argMap("element", "e"), []string{"PFADD", "k", "e"}},
	}
	for _, tc := range tests {
		t.Run(tc.typ, func(t *testing.T) {
			args := tc.args
			args["type"] = tc.typ
			p, err := Build(Change{Kind: KindCreate, Key: "k", Args: args})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.Commands, [][]string{tc.cmd}) || !reflect.DeepEqual(p.Guard, absent) {
				t.Errorf("plan = %q %+v", p.Commands, p.Guard)
			}
			args["seconds"] = "90"
			p, err = Build(Change{Kind: KindCreate, Key: "k", Args: args})
			if err != nil {
				t.Fatal(err)
			}
			want := [][]string{tc.cmd, {"EXPIRE", "k", "90"}}
			if !reflect.DeepEqual(p.Commands, want) {
				t.Errorf("with ttl commands = %q, want %q", p.Commands, want)
			}
		})
	}
}

// TestBuildMore_Refuses lists inputs the builders must turn down.
func TestBuildMore_Refuses(t *testing.T) {
	old := Sum([]byte("1"))
	pairs := func(n int) map[string]string {
		m := map[string]string{}
		for i := 1; i <= n; i++ {
			m["field"+strconv.Itoa(i)] = "f"
			m["value"+strconv.Itoa(i)] = "v"
		}
		return m
	}
	tests := []struct {
		name string
		c    Change
	}{
		{"bad score", Change{Kind: KindZsetAdd, Key: "z", Args: argMap("member", "m", "score", "abc")}},
		{"underscore score", Change{Kind: KindZsetScore, Key: "z", Args: argMap("member", "m", "score", "1_0"), Old: old}},
		{"hex score", Change{Kind: KindZsetAdd, Key: "z", Args: argMap("member", "m", "score", "0x1p4")}},
		{"hex lon", Change{Kind: KindGeoAdd, Key: "g", Args: argMap("member", "m", "lon", "0x1", "lat", "0")}},
		{"nan score", Change{Kind: KindZsetAdd, Key: "z", Args: argMap("member", "m", "score", "nan")}},
		{"score missing", Change{Kind: KindZsetScore, Key: "z", Args: argMap("member", "m"), Old: old}},
		{"zset score without old sum", Change{Kind: KindZsetScore, Key: "z", Args: argMap("member", "m", "score", "1")}},
		{"zset rename same", Change{Kind: KindZsetRename, Key: "z", Args: argMap("member", "m", "newmember", "m"), Old: old}},
		{"lon 181", Change{Kind: KindGeoAdd, Key: "g", Args: argMap("member", "m", "lon", "181", "lat", "0")}},
		{"lat 86", Change{Kind: KindGeoAdd, Key: "g", Args: argMap("member", "m", "lon", "0", "lat", "86")}},
		{"lat bad", Change{Kind: KindGeoMove, Key: "g", Args: argMap("member", "m", "lon", "0", "lat", "north"), Old: old}},
		{"stream 0 pairs", Change{Kind: KindStreamAdd, Key: "x", Args: pairs(0)}},
		{"stream 33 pairs", Change{Kind: KindStreamAdd, Key: "x", Args: pairs(33)}},
		{"stream value without field", Change{Kind: KindStreamAdd, Key: "x", Args: argMap("field1", "", "value1", "v")}},
		{"stream bad id", Change{Kind: KindStreamDel, Key: "x", Args: argMap("id", "abc")}},
		{"hll empty element", Change{Kind: KindHLLAdd, Key: "p", Args: argMap("element", "")}},
		{"ttl seconds 0", Change{Kind: KindTTLSet, Key: "k", Args: argMap("seconds", "0", "oldttl", "persistent")}},
		{"ttl seconds -5", Change{Kind: KindTTLSet, Key: "k", Args: argMap("seconds", "-5", "oldttl", "persistent")}},
		{"ttl seconds abc", Change{Kind: KindTTLSet, Key: "k", Args: argMap("seconds", "abc", "oldttl", "persistent")}},
		{"ttl without state", Change{Kind: KindTTLSet, Key: "k", Args: argMap("seconds", "5")}},
		{"ttl seconds and at", Change{Kind: KindTTLSet, Key: "k", Args: argMap("seconds", "5", "at", "1700000000", "oldttl", "persistent")}},
		{"rename same name", Change{Kind: KindRename, Key: "k", Args: argMap("newname", "k")}},
		{"rename empty", Change{Kind: KindRename, Key: "k", Args: argMap("newname", "")}},
		{"delete without type", Change{Kind: KindDelete, Key: "k"}},
		{"create unknown type", Change{Kind: KindCreate, Key: "k", Args: argMap("type", "bitmap")}},
		{"create no type", Change{Kind: KindCreate, Key: "k"}},
		{"create bad seconds", Change{Kind: KindCreate, Key: "k", Args: argMap("type", "string", "value", "v", "seconds", "0")}},
		{"create zset bad score", Change{Kind: KindCreate, Key: "k", Args: argMap("type", "zset", "member", "m", "score", "x")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Build(tc.c); !errors.Is(err, ErrInvalid) {
				t.Errorf("Build err = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestBuildStream_ThirtyTwoPairs checks the upper limit is accepted.
func TestBuildStream_ThirtyTwoPairs(t *testing.T) {
	a := map[string]string{}
	for i := 1; i <= 32; i++ {
		a["field"+strconv.Itoa(i)] = "f"
		a["value"+strconv.Itoa(i)] = "v"
	}
	p, err := Build(Change{Kind: KindStreamAdd, Key: "x", Args: a})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(p.Commands[0]); got != 3+64 {
		t.Fatalf("XADD has %d args", got)
	}
}

// TestParseScore_Length checks the 5000-byte cap shared with the server.
func TestParseScore_Length(t *testing.T) {
	if _, ok := parseScore(strings.Repeat("0", 5000)); !ok {
		t.Error("5000 digits refused")
	}
	if _, ok := parseScore(strings.Repeat("0", 5001)); ok {
		t.Error("5001 digits accepted")
	}
}

// TestBuild_Flush pins the flush plans and the typed-name confirmation.
func TestBuild_Flush(t *testing.T) {
	p, err := Build(Change{Kind: KindFlushDB, Args: argMap("db", "3", "typed", "db3")})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Commands, [][]string{{"FLUSHDB"}}) || p.Guard.Mode != GuardNone || p.Key != "" {
		t.Fatalf("flushdb plan = %+v", p)
	}
	p, err = Build(Change{Kind: KindFlushAll, Args: argMap("typed", "all")})
	if err != nil || !reflect.DeepEqual(p.Commands, [][]string{{"FLUSHALL"}}) || p.Guard.Mode != GuardNone {
		t.Fatalf("flushall plan = %+v, %v", p, err)
	}
	bad := []Change{
		{Kind: KindFlushDB, Args: argMap("db", "3", "typed", "db2")},
		{Kind: KindFlushDB, Args: argMap("db", "3", "typed", "3")},
		{Kind: KindFlushDB, Args: argMap("db", "3", "typed", "")},
		{Kind: KindFlushDB, Args: argMap("db", "x", "typed", "dbx")},
		{Kind: KindFlushDB, Args: argMap("typed", "db0")},
		{Kind: KindFlushAll, Args: argMap("typed", "ALL")},
		{Kind: KindFlushAll, Args: argMap("typed", "")},
		{Kind: KindFlushAll},
	}
	for _, c := range bad {
		if _, err := Build(c); !errors.Is(err, ErrInvalid) {
			t.Errorf("Build(%+v) err = %v, want ErrInvalid", c, err)
		}
	}
	_, err = Build(Change{Kind: KindFlushDB, Args: argMap("db", "3", "typed", "db2")})
	if err == nil || !strings.Contains(err.Error(), "type db3 to confirm") {
		t.Errorf("wrong-name error = %v", err)
	}
	_, err = Build(Change{Kind: KindFlushAll, Args: argMap("typed", "x")})
	if err == nil || !strings.Contains(err.Error(), "type all to confirm") {
		t.Errorf("flushall error = %v", err)
	}
}

// TestBuild_RenameTargetMustBeAbsent checks that a hash field or sorted set
// member rename carries the read that proves the new name is still free.
func TestBuild_RenameTargetMustBeAbsent(t *testing.T) {
	old := Sum([]byte("1"))
	tests := []struct {
		c    Change
		want []string
	}{
		{Change{Kind: KindHashRenameField, Key: "h", Args: argMap("field", "f", "newfield", "g"), Old: old}, []string{"HEXISTS", "h", "g"}},
		{Change{Kind: KindZsetRename, Key: "z", Args: argMap("member", "m", "newmember", "n"), Old: old}, []string{"ZSCORE", "z", "n"}},
	}
	for _, tc := range tests {
		p, err := Build(tc.c)
		if err != nil || !reflect.DeepEqual(p.Absent, tc.want) {
			t.Errorf("%s: Absent = %v, %v; want %v", tc.c.Kind, p.Absent, err, tc.want)
		}
	}
	p, err := Build(Change{Kind: KindHashSet, Key: "h", Args: argMap("field", "f", "value", "v"), Old: old})
	if err != nil || p.Absent != nil {
		t.Errorf("hash-set Absent = %v, %v; want none", p.Absent, err)
	}
}
