// Tests for explorer key snapshots and snapshot diffs.

package web

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
)

// snapDB starts an in-process server and returns a session on it.
func snapDB(t *testing.T) *server.Session {
	t.Helper()
	return server.New(config.Default(), nil).NewSession()
}

// mustExec runs a command and fails the test on a transport or error reply.
func mustExec(t *testing.T, db *server.Session, args ...string) {
	t.Helper()
	v, err := db.Exec(args...)
	if err != nil || v.Type == '-' {
		t.Fatalf("%v: %v %s", args, err, v.Str)
	}
}

func TestSnapshotTypes(t *testing.T) {
	db := snapDB(t)
	snap := func(key, view string) keySnap {
		t.Helper()
		s, err := snapshotKey(db, key, view)
		if err != nil {
			t.Fatalf("snapshotKey(%s): %v", key, err)
		}
		return s
	}
	t.Run("string", func(t *testing.T) {
		mustExec(t, db, "SET", "s", "hello")
		s := snap("s", "")
		if !s.Exists || s.Type != "string" || string(s.Str) != "hello" || s.TTL != -1 || s.Encoding == "" {
			t.Errorf("%+v", s)
		}
	})
	t.Run("hash", func(t *testing.T) {
		mustExec(t, db, "HSET", "h", "b", "2", "a", "1")
		s := snap("h", "")
		if s.Type != "hash" || len(s.Fields) != 2 || s.Fields[0] != (snapPair{"a", "1"}) || s.Fields[1].Field != "b" {
			t.Errorf("%+v", s)
		}
	})
	t.Run("list", func(t *testing.T) {
		mustExec(t, db, "RPUSH", "l", "x", "y", "z")
		s := snap("l", "")
		if s.Type != "list" || strings.Join(s.Elems, ",") != "x,y,z" {
			t.Errorf("%+v", s)
		}
	})
	t.Run("set", func(t *testing.T) {
		mustExec(t, db, "SADD", "st", "c", "a", "b")
		s := snap("st", "")
		if s.Type != "set" || strings.Join(s.Members, ",") != "a,b,c" {
			t.Errorf("%+v", s)
		}
	})
	t.Run("zset", func(t *testing.T) {
		mustExec(t, db, "ZADD", "z", "5", "bob", "3", "alice", "3", "aaron")
		s := snap("z", "")
		if s.Type != "zset" || len(s.Scored) != 3 || s.Scored[0] != (snapScored{"aaron", 3}) || s.Scored[2] != (snapScored{"bob", 5}) {
			t.Errorf("%+v", s)
		}
	})
	t.Run("stream", func(t *testing.T) {
		mustExec(t, db, "XADD", "x", "1-1", "f", "v")
		mustExec(t, db, "XADD", "x", "2-1", "g", "w")
		mustExec(t, db, "XGROUP", "CREATE", "x", "grp", "0")
		mustExec(t, db, "XREADGROUP", "GROUP", "grp", "c1", "COUNT", "1", "STREAMS", "x", ">")
		s := snap("x", "")
		if s.Type != "stream" || len(s.Entries) != 2 || s.Entries[0].ID != "1-1" || s.Entries[0].Fields[0] != (snapPair{"f", "v"}) {
			t.Fatalf("%+v", s)
		}
		if len(s.Groups) != 1 || s.Groups[0].Name != "grp" || s.Groups[0].Pending != 1 ||
			s.Groups[0].LastID != "1-1" || len(s.Groups[0].Consumers) != 1 || s.Groups[0].Consumers[0] != (snapConsumer{"c1", 1}) {
			t.Errorf("%+v", s.Groups)
		}
	})
	t.Run("hll-looking string", func(t *testing.T) {
		mustExec(t, db, "SET", "fakehll", "HYLLnot really")
		s := snap("fakehll", "")
		if s.Type != "string" || s.Count != 0 || string(s.Str) != "HYLLnot really" {
			t.Errorf("%+v", s)
		}
	})
	t.Run("hll", func(t *testing.T) {
		mustExec(t, db, "PFADD", "hl", "a", "b", "c")
		s := snap("hl", "")
		if s.Type != "string" || s.Count != 3 || len(s.Str) != 0 {
			t.Errorf("%+v", s)
		}
	})
	t.Run("geo", func(t *testing.T) {
		mustExec(t, db, "GEOADD", "g", "13.361389", "38.115556", "Palermo")
		s := snap("g", "geo")
		if s.Type != "zset" || len(s.Geo) != 1 || s.Geo[0].Member != "Palermo" ||
			s.Geo[0].Lon < 13.3 || s.Geo[0].Lon > 13.4 || s.Geo[0].Lat < 38.1 || s.Geo[0].Lat > 38.2 {
			t.Errorf("%+v", s)
		}
		if plain := snap("g", ""); len(plain.Geo) != 0 {
			t.Errorf("geo filled without view: %+v", plain.Geo)
		}
	})
	t.Run("missing", func(t *testing.T) {
		s := snap("nope", "")
		if s.Exists || s.Key != "nope" {
			t.Errorf("%+v", s)
		}
	})
	t.Run("ttl", func(t *testing.T) {
		mustExec(t, db, "SET", "t", "v", "PX", "60000")
		if s := snap("t", ""); s.TTL <= 0 || s.TTL > 60000 {
			t.Errorf("ttl %d", s.TTL)
		}
	})
	t.Run("truncated", func(t *testing.T) {
		args := []string{"RPUSH", "big"}
		for i := 0; i < 300; i++ {
			args = append(args, fmt.Sprint(i))
		}
		mustExec(t, db, args...)
		s := snap("big", "")
		if len(s.Elems) != snapMaxElems || !s.Truncated {
			t.Errorf("%d elems, truncated %v", len(s.Elems), s.Truncated)
		}
		hargs := []string{"HSET", "bigh"}
		for i := 0; i < 250; i++ {
			hargs = append(hargs, fmt.Sprintf("f%03d", i), "v")
		}
		mustExec(t, db, hargs...)
		if s := snap("bigh", ""); len(s.Fields) != snapMaxElems || !s.Truncated {
			t.Errorf("hash: %d fields, truncated %v", len(s.Fields), s.Truncated)
		}
		mustExec(t, db, "RPUSH", "bigl", strings.Repeat("y", 40000), strings.Repeat("y", 40000))
		if s := snap("bigl", ""); len(s.Elems) != 1 || !s.Truncated {
			t.Errorf("list bytes: %d elems, truncated %v", len(s.Elems), s.Truncated)
		}
		mustExec(t, db, "SET", "bigstr", strings.Repeat("x", snapMaxBytes+10))
		if s := snap("bigstr", ""); len(s.Str) != snapMaxBytes || !s.Truncated {
			t.Errorf("%d bytes, truncated %v", len(s.Str), s.Truncated)
		}
	})
}

func TestDiffSnap(t *testing.T) {
	str := func(v string) keySnap {
		return keySnap{Key: "k", Exists: true, Type: "string", TTL: -1, Str: []byte(v)}
	}
	hash := func(kv ...string) keySnap {
		s := keySnap{Key: "k", Exists: true, Type: "hash", TTL: -1}
		for i := 0; i+1 < len(kv); i += 2 {
			s.Fields = append(s.Fields, snapPair{kv[i], kv[i+1]})
		}
		return s
	}
	list := func(e ...string) keySnap { return keySnap{Key: "k", Exists: true, Type: "list", TTL: -1, Elems: e} }
	set := func(m ...string) keySnap { return keySnap{Key: "k", Exists: true, Type: "set", TTL: -1, Members: m} }
	zset := func(kv ...any) keySnap {
		s := keySnap{Key: "k", Exists: true, Type: "zset", TTL: -1}
		for i := 0; i+1 < len(kv); i += 2 {
			s.Scored = append(s.Scored, snapScored{kv[i].(string), float64(kv[i+1].(int))})
		}
		return s
	}
	stream := func(ids ...string) keySnap {
		s := keySnap{Key: "k", Exists: true, Type: "stream", TTL: -1}
		for _, id := range ids {
			s.Entries = append(s.Entries, snapEntry{ID: id, Fields: []snapPair{{"f", "v"}}})
		}
		return s
	}
	hll := func(n int64) keySnap { return keySnap{Key: "k", Exists: true, Type: "string", TTL: -1, Count: n} }
	ttl := func(s keySnap, ms int64) keySnap { s.TTL = ms; return s }
	missing := keySnap{Key: "k"}

	has := func(d keyDiff, label, mark string) bool {
		for _, it := range d.Items {
			if it.Label == label && it.Mark == mark {
				return true
			}
		}
		return false
	}
	tests := []struct {
		name          string
		before, after keySnap
		check         func(t *testing.T, d keyDiff)
	}{
		{"string number", str("10"), str("13"), func(t *testing.T, d keyDiff) {
			if d.Summary != "10 → 13 (+3)" || d.Empty() {
				t.Errorf("%+v", d)
			}
		}},
		{"string text", str("a"), str("b"), func(t *testing.T, d keyDiff) {
			if len(d.Items) != 1 || d.Items[0].Old != "a" || d.Items[0].New != "b" || d.Items[0].Mark != "diff-changed" {
				t.Errorf("%+v", d)
			}
		}},
		{"hash", hash("a", "1", "b", "2"), hash("a", "9", "c", "3"), func(t *testing.T, d keyDiff) {
			if !has(d, "a", "diff-changed") || !has(d, "b", "diff-removed") || !has(d, "c", "diff-added") || len(d.Items) != 3 {
				t.Errorf("%+v", d)
			}
		}},
		{"list push pop", list("a", "b"), list("c", "a"), func(t *testing.T, d keyDiff) {
			if d.Summary != "+1 element, −1 element" || len(d.Items) != 2 {
				t.Errorf("%+v", d)
			}
		}},
		{"set", set("a", "b"), set("b", "c", "d"), func(t *testing.T, d keyDiff) {
			if d.Summary != "+2 members, −1 member" || !has(d, "a", "diff-removed") || !has(d, "c", "diff-added") || len(d.Items) != 3 {
				t.Errorf("%+v", d)
			}
		}},
		{"zset score", zset("alice", 3, "x", 5, "y", 6), zset("x", 5, "y", 6, "alice", 13), func(t *testing.T, d keyDiff) {
			if d.Summary != "alice: 3 → 13, rank 3 → 1" || !has(d, "alice", "diff-changed") || len(d.Items) != 1 {
				t.Errorf("%+v", d)
			}
		}},
		{"stream", stream("1-1"), stream("1-1", "2-1"), func(t *testing.T, d keyDiff) {
			if d.Summary != "+1 entry" || !has(d, "2-1", "diff-added") || len(d.Items) != 1 {
				t.Errorf("%+v", d)
			}
		}},
		{"hll", hll(3), hll(5), func(t *testing.T, d keyDiff) {
			if d.Summary != "3 → 5 (+2)" {
				t.Errorf("%+v", d)
			}
		}},
		{"created", missing, str("v"), func(t *testing.T, d keyDiff) {
			if !d.Created || d.Deleted || d.Empty() {
				t.Errorf("%+v", d)
			}
		}},
		{"deleted", str("v"), missing, func(t *testing.T, d keyDiff) {
			if !d.Deleted || d.Created || d.Empty() {
				t.Errorf("%+v", d)
			}
		}},
		{"type changed", str("v"), set("a"), func(t *testing.T, d keyDiff) {
			if !d.TypeChanged || d.Empty() {
				t.Errorf("%+v", d)
			}
		}},
		{"ttl jitter", ttl(str("v"), 60000), ttl(str("v"), 59990), func(t *testing.T, d keyDiff) {
			if d.TTLChanged || !d.Empty() {
				t.Errorf("%+v", d)
			}
		}},
		{"ttl set", str("v"), ttl(str("v"), 60000), func(t *testing.T, d keyDiff) {
			if !d.TTLChanged || d.Empty() {
				t.Errorf("%+v", d)
			}
		}},
		{"identical", hash("a", "1"), hash("a", "1"), func(t *testing.T, d keyDiff) {
			if !d.Empty() || len(d.Items) != 0 {
				t.Errorf("%+v", d)
			}
		}},
		{"both missing", missing, missing, func(t *testing.T, d keyDiff) {
			if !d.Empty() {
				t.Errorf("%+v", d)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { tc.check(t, diffSnap(tc.before, tc.after)) })
	}
}

func TestSnapshotStreamGroupsDiff(t *testing.T) {
	db := snapDB(t)
	mustExec(t, db, "XADD", "x", "1-1", "f", "v")
	mustExec(t, db, "XADD", "x", "2-1", "f", "w")
	mustExec(t, db, "XGROUP", "CREATE", "x", "g", "0")
	mustExec(t, db, "XREADGROUP", "GROUP", "g", "c1", "COUNT", "2", "STREAMS", "x", ">")
	mustExec(t, db, "XGROUP", "CREATECONSUMER", "x", "g", "c2")
	snap := func() keySnap {
		t.Helper()
		s, err := snapshotKey(db, "x", "")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	step := func(name string, args ...string) {
		t.Helper()
		before := snap()
		mustExec(t, db, args...)
		if d := diffSnap(before, snap()); d.Empty() {
			t.Errorf("%s: empty diff", name)
		}
	}
	step("XCLAIM between consumers", "XCLAIM", "x", "g", "c2", "0", "1-1")
	step("XACK", "XACK", "x", "g", "1-1")
	step("CREATECONSUMER", "XGROUP", "CREATECONSUMER", "x", "g", "c3")
}

func TestDiffBinaryAndGeo(t *testing.T) {
	bin := "\xff\x00"
	before := keySnap{Key: "k", Exists: true, Type: "hash", TTL: -1, Fields: []snapPair{{bin, "a"}}}
	after := keySnap{Key: "k", Exists: true, Type: "hash", TTL: -1, Fields: []snapPair{{bin, bin}}, Truncated: true}
	d := diffSnap(before, after)
	if len(d.Items) != 1 || d.Items[0].Label != "ff00" || d.Items[0].New != "ff00" || d.Items[0].Old != "a" || !d.Truncated {
		t.Errorf("hash: %+v", d)
	}
	sb := keySnap{Key: "k", Exists: true, Type: "string", TTL: -1, Str: []byte(bin)}
	sa := keySnap{Key: "k", Exists: true, Type: "string", TTL: -1, Str: []byte("\xfe")}
	if d := diffSnap(sb, sa); len(d.Items) != 1 || d.Items[0].Old != "ff00" || d.Items[0].New != "fe" {
		t.Errorf("string: %+v", d)
	}
	geo := func(lon float64) keySnap {
		return keySnap{Key: "k", Exists: true, Type: "zset", TTL: -1, Geo: []snapGeo{{"Dhaka", lon, 23.8}},
			Scored: []snapScored{{"Dhaka", lon * 1e14}}}
	}
	gd := diffSnap(geo(90.4), geo(91.4))
	if gd.Summary != "Dhaka moved" || len(gd.Items) != 1 || gd.Items[0].Old != "90.40000, 23.80000" {
		t.Errorf("geo: %+v", gd)
	}
	if !diffSnap(geo(90.4), geo(90.4)).Empty() {
		t.Error("identical geo not empty")
	}
}

func TestSnapshotAndDiffFieldTTL(t *testing.T) {
	db := snapDB(t)
	snap := func() keySnap {
		t.Helper()
		s, err := snapshotKey(db, "h", "")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	mustExec(t, db, "HSET", "h", "a", "1", "b", "2")
	before := snap()
	if len(before.FieldTTL) != 0 {
		t.Fatalf("no TTLs expected: %+v", before.FieldTTL)
	}
	mustExec(t, db, "HEXPIRE", "h", "100", "FIELDS", "1", "a")
	after := snap()
	if ms, ok := after.FieldTTL["a"]; !ok || ms <= 0 || len(after.FieldTTL) != 1 {
		t.Fatalf("FieldTTL = %+v", after.FieldTTL)
	}
	d := diffSnap(before, after)
	if d.Empty() || len(d.Items) != 1 || d.Items[0].Label != "a ttl" || d.Items[0].Old != "none" || d.Items[0].Mark != markChanged {
		t.Errorf("diff: %+v", d)
	}
	if !diffSnap(after, after).Empty() {
		t.Error("identical field TTLs not empty")
	}
	mustExec(t, db, "HPERSIST", "h", "FIELDS", "1", "a")
	if d := diffSnap(after, snap()); d.Empty() {
		t.Error("HPERSIST shows no change")
	}
}
