// Batches: the commands of one POST /v1/batch, pipelined per node with the
// replies kept in request order.

package upstream

import (
	"context"
	"sync"
)

// Cmd is one command of a Batch.
type Cmd struct {
	// Key routes the command to the primary of its slot.
	Key []byte
	// Args is the command. When nil, the command is an MGET of Keys.
	Args [][]byte
	// Keys are the keys of an MGET. On a cluster they are split by slot and
	// the reply is put back together, so they may span slots and nodes.
	Keys [][]byte
}

// Result is the answer to one Cmd: Value, which may be an error reply, or
// Err when no reply came (the node is unreachable, the time ran out). For
// an MGET, Value is an array with one element per key, in order.
type Result struct {
	Value Value
	Err   error
}

// part is one command a Batch sends: a whole Cmd, or the keys of an MGET
// that share a slot.
type part struct {
	cmd  int      // index of the Cmd it answers
	args [][]byte // the command sent
	idx  []int    // MGET on a cluster: positions of its keys in the Cmd's Keys
	slot int      // MGET on a cluster: the slot of its keys
	node string   // the node it is sent to
}

// wordMGet starts the MGET commands of a Batch; it is never modified.
var wordMGet = []byte("MGET")

// Batch runs cmds and returns one Result per command, in the order of cmds.
// The commands for one node are pipelined on one connection in their
// order, and the nodes are asked in parallel. A command answered with
// MOVED, ASK or TRYAGAIN is sent again on its own after its pipeline,
// following the redirect; other error replies are returned as values. A
// failure of one node fails only the commands sent to it.
//
// A Batch is not a transaction: other clients' commands may run between
// its commands, and commands on different nodes run in no fixed order
// relative to each other.
func (c *Client) Batch(ctx context.Context, cred Credentials, cmds []Cmd) []Result {
	out := make([]Result, len(cmds))
	if len(cmds) == 0 {
		return out
	}
	c.ensureTopology(ctx)
	cluster := c.Cluster()
	parts := make([]part, 0, len(cmds))
	for i := range cmds {
		cmd := &cmds[i]
		switch {
		case cmd.Args != nil:
			parts = append(parts, part{cmd: i, args: cmd.Args, node: c.nodeFor(cmd.Key)})
		case len(cmd.Keys) == 0:
			out[i].Value = Value{Kind: KindArray, Array: []Value{}}
		case !cluster:
			parts = append(parts, part{cmd: i, args: mgetArgs(cmd.Keys), node: c.nodeFor(cmd.Keys[0])})
		default:
			out[i].Value = Value{Kind: KindArray, Array: make([]Value, len(cmd.Keys))}
			parts = c.mgetParts(parts, i, cmd.Keys)
		}
	}
	if len(parts) == 0 {
		return out
	}
	replies := make([]Result, len(parts))
	c.runParts(ctx, cred, parts, replies)
	for pi := range parts {
		p, r := &parts[pi], replies[pi]
		o := &out[p.cmd]
		if cmds[p.cmd].Args != nil {
			*o = r
			continue
		}
		if o.Err != nil {
			continue // another slot of this MGET failed already
		}
		if r.Err == nil {
			r.Err = checkMGet(r.Value, len(p.args)-1)
		}
		switch {
		case r.Err != nil:
			*o = Result{Err: r.Err}
		case p.idx == nil:
			o.Value = r.Value
		default:
			for j, at := range p.idx {
				o.Value.Array[at] = r.Value.Array[j]
			}
		}
	}
	return out
}

// mgetParts appends to parts one MGET per slot of keys, the keys of MGET
// number cmd of a Batch, keeping the keys' order within each slot.
func (c *Client) mgetParts(parts []part, cmd int, keys [][]byte) []part {
	first := len(parts)
	for j, k := range keys {
		s := Slot(k)
		pi := -1
		for q := first; q < len(parts); q++ {
			if parts[q].slot == s {
				pi = q
				break
			}
		}
		if pi < 0 {
			pi = len(parts)
			parts = append(parts, part{cmd: cmd, args: [][]byte{wordMGet}, slot: s, node: c.nodeFor(k)})
		}
		parts[pi].args = append(parts[pi].args, k)
		parts[pi].idx = append(parts[pi].idx, j)
	}
	return parts
}

// runParts sends parts, one pipeline per node and the nodes in parallel,
// and stores the answer to parts[i] in replies[i].
func (c *Client) runParts(ctx context.Context, cred Credentials, parts []part, replies []Result) {
	single := true
	for _, p := range parts[1:] {
		if p.node != parts[0].node {
			single = false
			break
		}
	}
	if single {
		c.runNode(ctx, cred, parts[0].node, parts, nil, replies)
		return
	}
	byNode := map[string][]int{}
	var nodes []string
	for i, p := range parts {
		if _, ok := byNode[p.node]; !ok {
			nodes = append(nodes, p.node)
		}
		byNode[p.node] = append(byNode[p.node], i)
	}
	var wg sync.WaitGroup
	for _, n := range nodes {
		which := byNode[n]
		wg.Go(func() { c.runNode(ctx, cred, n, parts, which, replies) })
	}
	wg.Wait()
}

// runNode pipelines the parts listed in which (every part when which is
// nil) to addr on one connection, then follows the redirects among the
// replies one command at a time, in order. Each goroutine writes only the
// replies of its own parts.
func (c *Client) runNode(ctx context.Context, cred Credentials, addr string, parts []part, which []int, replies []Result) {
	n := len(which)
	if which == nil {
		n = len(parts)
	}
	index := func(k int) int {
		if which == nil {
			return k
		}
		return which[k]
	}
	cmds := make([][][]byte, n)
	for k := range cmds {
		cmds[k] = parts[index(k)].args
	}
	out, err := c.exec(ctx, addr, cred, false, cmds...)
	for k := range n {
		i := index(k)
		if err != nil {
			replies[i].Err = err
			continue
		}
		v := out[k]
		if v.Kind == KindError {
			if v, err := c.follow(ctx, addr, cred, parts[i].args, v); err != nil {
				replies[i].Err = err
			} else {
				replies[i].Value = v
			}
			continue
		}
		replies[i].Value = v
	}
}
