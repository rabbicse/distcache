// The Cluster tab of the Server section and the dashboard's cluster tile.
// The tab is always listed. With cluster mode off it explains what cluster
// mode is and how to turn it on; with it on it shows, from CLUSTER INFO,
// CLUSTER NODES and CLUSTER SHARDS, the health summary, a 16384-slot coverage
// bar, the nodes grouped by shard and the slots in migration, and refreshes
// over the server stream. A key-to-slot helper (CLUSTER KEYSLOT) sits under
// it. Everything here is read-only. A user whose ACL denies the CLUSTER
// subcommands gets a "not allowed" message instead of the data.

package web

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/srvview"
)

const (
	// clusterDocsURL is the cluster-mode guide on GitHub.
	clusterDocsURL = "https://github.com/rabbicse/distcache/blob/master/docs/guides/07-cluster.md"
	// clusterBarH is the height of the coverage bar's viewBox; its width is
	// one unit per slot.
	clusterBarH = 28
	// clusterMarkW is the width, in slots, of a migration mark, so a single
	// slot stays visible on a bar 16384 units wide.
	clusterMarkW = 64
	// maxKeySlotKey bounds the key typed into the key-to-slot helper.
	maxKeySlotKey = 1024
	// clusterDenied is shown when the user may not run CLUSTER INFO or NODES.
	clusterDenied = "Your user is not allowed to run CLUSTER INFO and CLUSTER NODES, which this tab needs. An administrator can grant them with ACL SETUSER (+cluster|info +cluster|nodes)."
)

// shardClasses colour the shards: the console's fixed data-mark palette,
// reused in order and wrapping after eight shards.
var shardClasses = []string{"t-string", "t-hash", "t-list", "t-set", "t-zset", "t-stream", "t-geo", "t-hll"}

// shardClass returns the colour class of the group at index i, or "" for -1.
func shardClass(i int) string {
	if i < 0 {
		return ""
	}
	return shardClasses[i%len(shardClasses)]
}

// clusterView is the data for "server-cluster-body".
type clusterView struct {
	// Off is true when cluster mode is off; DocsURL then links the guide.
	Off     bool
	DocsURL string
	// Denied is the "not allowed" message, "" when the user may read.
	Denied string
	// Error is why the cluster could not be read, "" on success.
	Error string

	Info srvview.ClusterInfo
	// StateOK is true when cluster_state is ok.
	StateOK bool
	// MyID, MyAddr and MyRole describe this node.
	MyID, MyAddr, MyRole string
	// Primaries and Replicas count the known nodes by role.
	Primaries, Replicas int
	// Coverage is the share of slots that have an owner, such as "100%".
	Coverage string
	// Bar is the coverage bar; Legend names its colours.
	Bar    clusterBar
	Legend []clusterLegend
	// Unassigned lists the slot ranges no node serves, "" when none.
	Unassigned string
	// Moves are the slots this node is migrating or importing.
	Moves []string
	// Shards are the nodes grouped by shard.
	Shards []clusterShard
}

// clusterBar is the SVG coverage bar.
type clusterBar struct {
	W, H int
	// Segs are the slot runs; Marks the migrating and importing slots.
	Segs, Marks []clusterSeg
	// Label is the bar's accessible summary.
	Label string
}

// clusterSeg is one rectangle of the coverage bar.
type clusterSeg struct {
	X, W  int
	Class string
	Title string
}

// clusterLegend is one entry under the bar.
type clusterLegend struct {
	Class, Label, Text string
}

// clusterShard is a primary and its replicas in the nodes table.
type clusterShard struct {
	Label, Class string
	Rows         []clusterNodeRow
}

// clusterNodeRow is one node in the nodes table.
type clusterNodeRow struct {
	ID, Short, Addr, Role string
	Flags                 []clusterFlag
	Link                  string
	Slots                 int
	Ranges                string
	Offset                string
	Ping, Pong            string
	Myself                bool
}

// clusterFlag is a node flag shown as a badge.
type clusterFlag struct {
	Text, Class string
}

// clusterKeyView is the result of the key-to-slot helper.
type clusterKeyView struct {
	Key  string
	Slot int64
	// Owner is the serving primary's address and Shard its label and class;
	// Owner is "" when no node serves the slot.
	Owner, Shard, Class string
	// Move says that the slot is migrating or importing, "" otherwise.
	Move string
	// Error is why the slot could not be found, "" on success.
	Error string
}

// clusterTileView is the data for the dashboard's cluster tile.
type clusterTileView struct {
	State               string
	StateOK             bool
	Primaries, Replicas int
	Coverage            string
	CoverageInt         int
	MeterW, MeterFill   int
	Denied              bool
	Error               string
}

// clusterData is what readCluster gathers.
type clusterData struct {
	info   srvview.ClusterInfo
	nodes  []srvview.ClusterNode
	groups []srvview.ShardGroup
	// shards maps a node ID to its CLUSTER SHARDS entry; nil when not read.
	shards map[string]srvview.ShardNode
	denied bool
	err    string
}

// clusterOn reports whether the server runs in cluster mode.
func (c *Console) clusterOn() bool { return c.cfg != nil && c.cfg.Cluster.Enabled }

// handleServerCluster renders the Cluster tab.
func (c *Console) handleServerCluster(w http.ResponseWriter, r *http.Request) {
	c.serverPage(w, r, "cluster")
}

// isNoPerm reports whether v is an ACL denial.
func isNoPerm(v any) bool {
	s, ok := v.(string)
	return ok && strings.HasPrefix(s, "NOPERM")
}

// readCluster runs CLUSTER INFO and CLUSTER NODES through d and, when
// withShards is set, CLUSTER SHARDS for the replication offsets (a failure
// of that one only leaves the offsets out).
func (c *Console) readCluster(d *server.Session, withShards bool) clusterData {
	var cd clusterData
	read := func(args ...string) (string, bool) {
		r, err := d.Exec(args...)
		if e := replyErr(r, err); e != nil {
			if isNoPerm(e) {
				cd.denied = true
			} else {
				c.log.Warn("web cluster read", "cmd", strings.Join(args, " "), "err", e)
				cd.err = "The cluster state could not be read."
			}
			return "", false
		}
		return string(r.Str), true
	}
	info, ok := read("CLUSTER", "INFO")
	if !ok {
		return cd
	}
	nodes, ok := read("CLUSTER", "NODES")
	if !ok {
		return cd
	}
	cd.info = srvview.ParseClusterInfo(info)
	cd.nodes = srvview.ParseClusterNodes(nodes)
	cd.groups = srvview.GroupShards(cd.nodes)
	if withShards {
		if r, err := d.Exec("CLUSTER", "SHARDS"); err == nil && !isErrReply(r) {
			cd.shards = map[string]srvview.ShardNode{}
			for _, sh := range srvview.ParseClusterShards(r) {
				for _, n := range sh.Nodes {
					cd.shards[n.ID] = n
				}
			}
		}
	}
	return cd
}

// countRoles returns the number of primaries and replicas among nodes;
// nodes still in handshake count as neither.
func countRoles(nodes []srvview.ClusterNode) (primaries, replicas int) {
	for _, n := range nodes {
		switch {
		case n.IsReplica():
			replicas++
		case n.Has("master"):
			primaries++
		}
	}
	return primaries, replicas
}

// coverageText returns assigned slots as a share of all slots: "100%",
// "66.7%".
func coverageText(assigned int) string {
	pct := float64(assigned) * 100 / srvview.NumSlots
	return strconv.FormatFloat(float64(int(pct*10))/10, 'f', -1, 64) + "%"
}

// clusterView reads the cluster through d and builds the tab's body.
func (c *Console) clusterView(d *server.Session) clusterView {
	if !c.clusterOn() {
		return clusterView{Off: true, DocsURL: clusterDocsURL}
	}
	cd := c.readCluster(d, true)
	switch {
	case cd.denied:
		return clusterView{Denied: clusterDenied}
	case cd.err != "":
		return clusterView{Error: cd.err}
	}
	v := clusterView{Info: cd.info, StateOK: cd.info.State == "ok", Coverage: coverageText(cd.info.SlotsAssigned)}
	v.Primaries, v.Replicas = countRoles(cd.nodes)
	addrOf := map[string]string{}
	for _, n := range cd.nodes {
		addrOf[n.ID] = n.Addr
	}
	now := c.now().UnixMilli()
	for gi, g := range cd.groups {
		sh := clusterShard{Label: "Shard " + strconv.Itoa(gi+1), Class: shardClass(gi)}
		if g.Primary == nil {
			sh.Class = ""
			sh.Label = "Replicas of an unknown primary"
		}
		for _, n := range g.Nodes() {
			sh.Rows = append(sh.Rows, c.clusterRow(n, cd.shards, now))
			if n.Has("myself") {
				v.MyID, v.MyAddr, v.MyRole = n.ID, n.Addr, "primary"
				if n.IsReplica() {
					v.MyRole = "replica of " + cmp.Or(addrOf[n.PrimaryID], shortID(n.PrimaryID))
				}
				for _, m := range n.Moves {
					peer := cmp.Or(addrOf[m.Peer], shortID(m.Peer))
					if m.Importing {
						v.Moves = append(v.Moves, fmt.Sprintf("Slot %d is importing from %s.", m.Slot, peer))
					} else {
						v.Moves = append(v.Moves, fmt.Sprintf("Slot %d is migrating to %s.", m.Slot, peer))
					}
				}
			}
		}
		v.Shards = append(v.Shards, sh)
		if g.Primary != nil && g.Primary.SlotCount() > 0 {
			v.Legend = append(v.Legend, clusterLegend{Class: sh.Class, Label: sh.Label,
				Text: fmt.Sprintf("%s, %d slots", g.Primary.Addr, g.Primary.SlotCount())})
		}
	}
	v.Bar, v.Unassigned = c.clusterBar(cd)
	return v
}

// clusterBar draws the coverage bar from cd and returns it with the
// unassigned ranges as text.
func (c *Console) clusterBar(cd clusterData) (clusterBar, string) {
	b := clusterBar{W: srvview.NumSlots, H: clusterBarH}
	var gaps []srvview.SlotRange
	for _, s := range srvview.Coverage(cd.groups) {
		seg := clusterSeg{X: s.Start, W: s.Len(), Class: "cluster-seg " + shardClass(s.Owner)}
		if s.Owner < 0 {
			seg.Class = "cluster-seg cluster-gap"
			seg.Title = fmt.Sprintf("Slots %s: unassigned", s.String())
			gaps = append(gaps, s.SlotRange)
		} else {
			p := cd.groups[s.Owner].Primary
			seg.Title = fmt.Sprintf("Slots %s: shard %d, %s", s.String(), s.Owner+1, p.Addr)
			if p.Failed() {
				seg.Class += " cluster-down"
				seg.Title += " (failing)"
			}
		}
		b.Segs = append(b.Segs, seg)
	}
	for _, n := range cd.nodes {
		if !n.Has("myself") {
			continue
		}
		for _, m := range n.Moves {
			x := max(0, min(m.Slot-clusterMarkW/2, srvview.NumSlots-clusterMarkW))
			what := "migrating"
			if m.Importing {
				what = "importing"
			}
			b.Marks = append(b.Marks, clusterSeg{X: x, W: clusterMarkW, Class: "cluster-move", Title: fmt.Sprintf("Slot %d: %s", m.Slot, what)})
		}
	}
	b.Label = fmt.Sprintf("Slot coverage: %d of %d slots assigned, %d migrating or importing", cd.info.SlotsAssigned, srvview.NumSlots, len(b.Marks))
	return b, srvview.RangesText(gaps)
}

// clusterRow builds the nodes-table row of n. now is in Unix milliseconds.
func (c *Console) clusterRow(n srvview.ClusterNode, shards map[string]srvview.ShardNode, now int64) clusterNodeRow {
	row := clusterNodeRow{ID: n.ID, Short: shortID(n.ID), Addr: n.Addr, Role: "primary", Link: "disconnected",
		Slots: n.SlotCount(), Ranges: srvview.RangesText(n.Slots), Offset: noValue, Ping: noValue, Pong: noValue,
		Myself: n.Has("myself")}
	switch {
	case n.IsReplica():
		row.Role = "replica"
	case !n.Has("master"):
		row.Role = noValue
	}
	if n.Connected {
		row.Link = "connected"
	}
	for _, f := range n.Flags {
		switch f {
		case "myself":
			row.Flags = append(row.Flags, clusterFlag{Text: f, Class: "flag-myself"})
		case "fail":
			row.Flags = append(row.Flags, clusterFlag{Text: f, Class: "flag-fail"})
		case "fail?":
			row.Flags = append(row.Flags, clusterFlag{Text: f, Class: "flag-pfail"})
		case "handshake", "noaddr", "nofailover":
			row.Flags = append(row.Flags, clusterFlag{Text: f})
		}
	}
	if sn, ok := shards[n.ID]; ok {
		row.Offset = strconv.FormatInt(sn.Offset, 10)
	}
	if !row.Myself {
		row.Ping, row.Pong = ageText(n.PingSent, now), ageText(n.PongRecv, now)
	}
	return row
}

// ageText returns how long before now (Unix milliseconds) the instant ms
// was, in whole seconds, or noValue for 0.
func ageText(ms, now int64) string {
	if ms <= 0 {
		return noValue
	}
	d := time.Duration(max(0, now-ms)) * time.Millisecond
	switch {
	case d < time.Second:
		return "now"
	case d < time.Minute:
		return fmt.Sprintf("%d s ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	}
	return fmt.Sprintf("%d h ago", int(d.Hours()))
}

// shortID returns the first eight characters of a node ID.
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// parseKeySlotQuery returns the key parameter of a Cluster request and
// whether it was given.
func parseKeySlotQuery(q url.Values) (string, bool) {
	if !q.Has("key") {
		return "", false
	}
	return q.Get("key"), true
}

// clusterKeySlot runs CLUSTER KEYSLOT key through d and finds the shard that
// serves the slot.
func (c *Console) clusterKeySlot(d *server.Session, key string) *clusterKeyView {
	v := &clusterKeyView{Key: key}
	switch {
	case key == "":
		v.Error = "Type a key."
		return v
	case len(key) > maxKeySlotKey || !utf8.ValidString(key):
		v.Key = ""
		v.Error = fmt.Sprintf("The key must be valid text of at most %d bytes.", maxKeySlotKey)
		return v
	}
	r, err := d.Exec("CLUSTER", "KEYSLOT", key)
	if e := replyErr(r, err); e != nil || r.Type != ':' {
		if isNoPerm(e) {
			v.Error = "Your user is not allowed to run CLUSTER KEYSLOT."
		} else {
			c.log.Warn("web cluster keyslot", "err", e)
			v.Error = "The slot could not be computed."
		}
		return v
	}
	v.Slot = r.Int
	cd := c.readCluster(d, false)
	if cd.denied || cd.err != "" {
		return v
	}
	if i := srvview.SlotOwner(cd.groups, int(v.Slot)); i >= 0 {
		v.Owner, v.Shard, v.Class = cd.groups[i].Primary.Addr, "Shard "+strconv.Itoa(i+1), shardClass(i)
	}
	for _, n := range cd.nodes {
		if !n.Has("myself") {
			continue
		}
		for _, m := range n.Moves {
			if m.Slot != int(v.Slot) {
				continue
			}
			if m.Importing {
				v.Move = "This node is importing the slot."
			} else {
				v.Move = "This node is migrating the slot: keys already moved answer with ASK."
			}
		}
	}
	return v
}

// handleClusterTile renders the dashboard's cluster tile, for its poll.
func (c *Console) handleClusterTile(w http.ResponseWriter, r *http.Request) {
	if !c.clusterOn() {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var tv clusterTileView
	if err := sessionOf(r).withData(func(d *server.Session) error {
		tv = c.clusterTile(d)
		return nil
	}); err != nil {
		tv = clusterTileView{Error: "unavailable", MeterW: meterW}
	}
	c.renderFragment(w, "cluster-tile", tv)
}

// clusterTile reads the cluster through d for the dashboard tile.
func (c *Console) clusterTile(d *server.Session) clusterTileView {
	tv := clusterTileView{MeterW: meterW}
	cd := c.readCluster(d, false)
	switch {
	case cd.denied:
		tv.Denied = true
		return tv
	case cd.err != "":
		tv.Error = "unavailable"
		return tv
	}
	tv.State, tv.StateOK = cd.info.State, cd.info.State == "ok"
	tv.Primaries, tv.Replicas = countRoles(cd.nodes)
	tv.Coverage = coverageText(cd.info.SlotsAssigned)
	tv.CoverageInt = cd.info.SlotsAssigned * 100 / srvview.NumSlots
	tv.MeterFill = cd.info.SlotsAssigned * meterW / srvview.NumSlots
	return tv
}

// dashboardClusterTile returns the tile for the dashboard page, or nil when
// cluster mode is off.
func (c *Console) dashboardClusterTile(s *session) *clusterTileView {
	if !c.clusterOn() || s == nil {
		return nil
	}
	tv := clusterTileView{Error: "unavailable", MeterW: meterW}
	_ = s.withData(func(d *server.Session) error {
		tv = c.clusterTile(d)
		return nil
	})
	return &tv
}
