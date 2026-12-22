package cluster

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func readFile(path string) ([]byte, error) { return os.ReadFile(path) }

func TestNodesConfRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "nodes.conf")
	cfg := Config{File: file, BusListen: []string{"127.0.0.1:0"}, Port: 7100, AnnounceIP: "10.1.2.3", AnnounceBusPort: 17100, NodeTimeout: time.Second}
	c, err := New(cfg, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	// A cluster of: this node (slots, a migrating and an importing mark), a
	// primary, a replica of it, and a failing node.
	c.lock()
	p := &node{id: strings.Repeat("a", idLen), shardID: strings.Repeat("e", idLen), flags: FlagPrimary, ip: "10.1.2.4", port: 7101, busPort: 17101, configEpoch: 7}
	r := &node{id: strings.Repeat("b", idLen), shardID: p.shardID, flags: FlagReplica | FlagNoFailover, ip: "10.1.2.5", port: 7102, busPort: 17102, altPort: 7202, altKnown: true, primary: p}
	f := &node{id: strings.Repeat("c", idLen), shardID: newID(), flags: FlagPrimary | FlagPFail, ip: "10.1.2.6", port: 7103, busPort: 17103, altKnown: true, configEpoch: 2}
	for _, n := range []*node{p, r, f} {
		c.nodes[n.id] = n
	}
	for s := 0; s <= 100; s++ {
		c.assignLocked(c.myself, s)
	}
	c.assignLocked(c.myself, 200)
	for s := 5000; s <= 5010; s++ {
		c.assignLocked(p, s)
	}
	c.migrating[10] = p
	c.importing[5005] = p
	c.currentEpoch, c.lastVoteEpoch = 9, 8
	c.myself.configEpoch = 4
	c.unlock()

	want := c.NodesText(false)
	for _, frag := range []string{"myself,master", "slave,nofailover", "master,fail?", " 0-100 200 ", "5000-5010", "[10->-" + p.id + "]"} {
		if !strings.Contains(want, frag) {
			t.Errorf("CLUSTER NODES lacks %q:\n%s", frag, want)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(data), "vars currentEpoch 9 lastVoteEpoch 8\n") {
		t.Errorf("nodes.conf lacks the vars line:\n%s", data)
	}
	if !strings.Contains(string(data), ",,shard-id="+p.shardID) {
		t.Errorf("nodes.conf lacks the shard id:\n%s", data)
	}
	if !strings.Contains(string(data), ",,tls-port=7202,shard-id="+r.shardID) {
		t.Errorf("nodes.conf lacks the replica's TLS port:\n%s", data)
	}
	if !strings.Contains(string(data), ",,tls-port=0,shard-id="+f.shardID) {
		t.Errorf("nodes.conf does not say the failing node has no TLS port:\n%s", data)
	}
	// Windows has no Unix modes: os.Stat reports 0666 for any writable file.
	if st, err := os.Stat(file); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Errorf("nodes.conf mode = %v, %v", st.Mode(), err)
	}
	if left, _ := filepath.Glob(file + ".tmp-*"); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}

	c2, err := New(cfg, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	if got := c2.NodesText(false); got != want {
		t.Errorf("CLUSTER NODES differs after reload:\n got %s\nwant %s", got, want)
	}
	if c2.currentEpoch != 9 || c2.lastVoteEpoch != 8 {
		t.Errorf("vars = %d/%d", c2.currentEpoch, c2.lastVoteEpoch)
	}
	if c2.myself.id != c.myself.id || c2.myself.shardID != c.myself.shardID {
		t.Error("identity lost")
	}
	snap := c2.Snapshot()
	if r := snap.Route(10); r.Owner != OwnerSelf || !r.Migrating || r.Target.Port != 7101 {
		t.Errorf("slot 10 after reload: %+v", r)
	}
	if r := snap.Route(5005); r.Owner != OwnerOther || !r.Importing {
		t.Errorf("slot 5005 after reload: %+v", r)
	}
	if got := c2.nodes[r.id].primary; got == nil || got.id != p.id {
		t.Error("replica's primary lost")
	}
	if !c2.nodes[f.id].flags.Has(FlagPFail) {
		t.Error("PFAIL flag lost")
	}
	// The other port survives, as does knowing a node has none (f) or that
	// it is unknown (p).
	for _, w := range []struct {
		n     *node
		port  int
		known bool
	}{{r, 7202, true}, {f, 0, true}, {p, 0, false}} {
		if got := c2.nodes[w.n.id]; got.altPort != w.port || got.altKnown != w.known {
			t.Errorf("TLS port of %s after reload = %d (known %v), want %d (%v)", w.n.id, got.altPort, got.altKnown, w.port, w.known)
		}
	}
}

func TestNodesConfLeavesOutHandshakeNodes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "nodes.conf")
	c, err := New(Config{File: file, BusListen: []string{"127.0.0.1:0"}, Port: 7100}, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Meet("10.9.9.9", 7000, 17000); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveConfig(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(file)
	if strings.Count(string(data), "\n") != 2 { // myself and vars
		t.Errorf("nodes.conf:\n%s", data)
	}
	if !strings.Contains(c.NodesText(false), "handshake") {
		t.Error("CLUSTER NODES does not show the node in handshake")
	}
}

// A file as Redis 8.4 writes it, with hostnames and aux fields.
const redisFormat = `e7d1eecce10fd6bb5eb35b9f99a514335d9ba9ca 127.0.0.1:30001@31001,host1,shard-id=0123456789abcdef0123456789abcdef01234567 myself,master - 0 1426238316232 1 connected 0-5460
07c37dfeb235213a872192d90877d0cd55635b91 127.0.0.1:30004@31004,,shard-id=0123456789abcdef0123456789abcdef01234567 slave e7d1eecce10fd6bb5eb35b9f99a514335d9ba9ca 0 1426238317239 1 connected
67ed2db8d677e59ec4a4cefb06858cf2a1a89fa1 127.0.0.1:30002@31002 master - 0 1426238316232 2 connected 5461-10922 [7000->-e7d1eecce10fd6bb5eb35b9f99a514335d9ba9ca]
vars currentEpoch 3 lastVoteEpoch 0
`

func TestParseRedisFormatFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "nodes.conf")
	if err := os.WriteFile(file, []byte(redisFormat), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{File: file, BusListen: []string{"127.0.0.1:0"}, Port: 30001}, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if c.myself.id != "e7d1eecce10fd6bb5eb35b9f99a514335d9ba9ca" || c.myself.numSlots != 5461 {
		t.Errorf("myself = %s with %d slots", c.myself.id, c.myself.numSlots)
	}
	if len(c.nodes) != 3 || c.currentEpoch != 3 {
		t.Errorf("nodes = %d, epoch = %d", len(c.nodes), c.currentEpoch)
	}
	if c.owner[7000] == nil || c.owner[7000].id != "67ed2db8d677e59ec4a4cefb06858cf2a1a89fa1" {
		t.Error("slot 7000 owner not loaded")
	}
}

func TestCorruptNodesConfIsRefused(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"garbage":      "this is not a node file\n",
		"two myself":   strings.Replace(redisFormat, "slave", "myself,slave", 1),
		"slot twice":   redisFormat + "67ed2db8d677e59ec4a4cefb06858cf2a1a89fa1 127.0.0.1:30002@31002 master - 0 0 2 connected 1\n",
		"no myself":    strings.Replace(redisFormat, "myself,master", "master", 1),
		"bad slot":     strings.Replace(redisFormat, "0-5460", "0-99999", 1),
		"unknown flag": strings.Replace(redisFormat, "slave", "bogus", 1),
		"bad address":  strings.Replace(redisFormat, "127.0.0.1:30002@31002", "no-port", 1),
		"bad id":       strings.Replace(redisFormat, "67ed2db8d677e59ec4a4cefb06858cf2a1a89fa1 127", "xyz 127", 1),
	} {
		file := filepath.Join(dir, strings.ReplaceAll(name, " ", "_"))
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := New(Config{File: file, BusListen: []string{"127.0.0.1:0"}, Port: 30001}, &fakeHost{})
		if err == nil {
			_ = c.Close()
			t.Errorf("%s: corrupt file accepted", name)
		}
	}
}

func TestEmptyNodesConfStartsFresh(t *testing.T) {
	file := filepath.Join(t.TempDir(), "nodes.conf")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{File: file, BusListen: []string{"127.0.0.1:0"}, Port: 30001}, &fakeHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if len(c.MyID()) != 40 {
		t.Error("no identity created")
	}
	if data, _ := os.ReadFile(file); len(data) == 0 {
		t.Error("the new identity was not written")
	}
}

func TestFlagsStringRoundTrip(t *testing.T) {
	for _, f := range []Flags{0, FlagMyself | FlagPrimary, FlagReplica | FlagNoFailover, FlagPrimary | FlagFail, FlagPrimary | FlagPFail, FlagHandshake | FlagNoAddr} {
		got, ok := parseFlags(f.String())
		if !ok || got != f {
			t.Errorf("flags %q parse to %v, %v", f.String(), got, ok)
		}
	}
	if (FlagMyself|FlagPrimary).String() != "myself,master" || Flags(0).String() != "noflags" || FlagPFail.String() != "fail?" {
		t.Error("flag names differ from Redis")
	}
}
