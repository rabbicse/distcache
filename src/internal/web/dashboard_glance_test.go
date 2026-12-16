package web

import (
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
)

func TestDashMix_LastSecond(t *testing.T) {
	t0 := time.Unix(100, 0)
	prev := &server.StatsSnapshot{Time: t0, Cmds: []server.CmdStat{{Name: "get", Calls: 100, Nanos: 100_000}, {Name: "set", Calls: 10, Nanos: 10_000, Write: true}, {Name: "ping", Calls: 5}}}
	cur := &server.StatsSnapshot{Time: t0.Add(time.Second), Cmds: []server.CmdStat{
		{Name: "get", Calls: 300, Nanos: 300_000}, {Name: "set", Calls: 60, Nanos: 110_000, Write: true}, {Name: "ping", Calls: 5}}}
	v := buildMix(cur, prev)
	if v.Title != "last second" || len(v.Rows) != 2 {
		t.Fatalf("got %+v, want the two commands that ran in the last second", v)
	}
	if r := v.Rows[0]; r.Name != "GET" || r.Calls != "200/s" || r.Mean != "1.0 µs" || r.Pct != 100 || r.Write {
		t.Fatalf("got first row %+v", r)
	}
	if r := v.Rows[1]; r.Name != "SET" || r.Calls != "50/s" || r.Mean != "2.0 µs" || r.Pct != 25 || !r.Write {
		t.Fatalf("got second row %+v", r)
	}
}

func TestDashMix_IdleShowsTotals(t *testing.T) {
	cmds := []server.CmdStat{{Name: "hset", Calls: 40, Nanos: 40_000, Write: true}}
	t0 := time.Unix(100, 0)
	for i := range 10 {
		cmds = append(cmds, server.CmdStat{Name: "c" + string(rune('a'+i)), Calls: 1, Nanos: 1000})
	}
	snap := server.StatsSnapshot{Time: t0, Cmds: cmds}
	later := snap
	later.Time = t0.Add(time.Second)
	v := buildMix(&later, &snap)
	if v.Title != "since start" || len(v.Rows) != mixRows || v.Rows[0].Calls != "40" || v.Others != "+3 more · 3" {
		t.Fatalf("idle: got %+v", v)
	}
	if e := buildMix(&server.StatsSnapshot{}, nil); !e.Empty {
		t.Fatal("no commands at all: want the empty state")
	}
}

func TestDashGlance(t *testing.T) {
	smp := keyspaceSample{Sampled: 100, DBSize: 1000, Estimated: true,
		ByType:   map[string]typeTotals{"string": {Keys: 900, Mem: 3000}, "hash": {Keys: 100, Mem: 1000}},
		Prefixes: []prefixTotal{{Prefix: "user", Keys: 500, Mem: 2000}, {Prefix: noPrefix, Keys: 500, Mem: 500}},
		Expiry:   [5]int64{750, 0, 250, 0, 0}}
	g := buildGlance(smp, 0)
	if g.Empty || g.Total != "~3.9 KiB" || g.Keys != "~1k keys" || !strings.Contains(g.Note, "sampled 100 of 1k") {
		t.Fatalf("got %+v", g)
	}
	if len(g.Types) != 2 || g.Types[0].Type != "string" || g.Types[0].Share != "75%" || g.Types[1].Href != "/keys?type=hash" {
		t.Fatalf("got types %+v, want string first at 75%%", g.Types)
	}
	if len(g.Donut) != 2 || g.Donut[0].Len != 74.4 || g.Donut[0].Off != 0 || g.Donut[1].Off != -75 {
		t.Fatalf("got donut %+v", g.Donut)
	}
	if len(g.Expiry) != 2 || g.Expiry[0].Class != "exp-0" || g.Expiry[1].X != 75 || g.Expiry[1].W != 25 {
		t.Fatalf("got expiry %+v, want the two non-empty buckets", g.Expiry)
	}
	if len(g.Prefixes) != 2 || g.Prefixes[0].Pct != 100 || g.Prefixes[1].Pct != 25 || g.Prefixes[1].Href != "" || g.Prefixes[0].Href != "/keys?pattern=user%3A%2A" {
		t.Fatalf("got prefixes %+v", g.Prefixes)
	}
	if e := buildGlance(keyspaceSample{}, 3); !e.Empty || e.DB != 3 {
		t.Fatal("empty database: want the empty state")
	}
}
