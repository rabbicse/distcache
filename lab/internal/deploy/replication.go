// This file covers replication in a primary+replica topology: waiting for
// a replica's link to come up, measuring how long replicas take to catch
// up with their primary, and reading fields out of INFO replies.

package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// catchUpPoll is how often CatchUp and waitLinkUp read INFO replication.
const catchUpPoll = 10 * time.Millisecond

// InfoField returns the value of name in an INFO reply, or "" when the
// reply has no such field.
func InfoField(info, name string) string {
	for line := range strings.SplitSeq(info, "\n") {
		k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), ":")
		if ok && k == name {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// infoReplication runs INFO replication on n through d.
func infoReplication(ctx context.Context, d Deployer, n Node) (string, error) {
	out, err := d.Exec(ctx, n, []string{"redis-cli", "-p", ServerPort, "INFO", "replication"})
	if err != nil {
		return "", fmt.Errorf("INFO replication of %s: %w", n.Name, err)
	}
	return out, nil
}

// CatchUp waits until every replica of ep has applied everything its
// primary has: every 10ms it reads master_repl_offset from the primary and
// slave_repl_offset from each replica (INFO replication through Exec of
// redis-cli) and returns the time until they are all equal. A topology
// without replicas returns 0, nil. When timeout passes first, the error
// names the last offsets read.
func CatchUp(ctx context.Context, d Deployer, ep Endpoints, timeout time.Duration) (time.Duration, error) {
	var primary *Node
	var replicas []Node
	for i, n := range ep.Nodes {
		switch n.Role {
		case "primary":
			if primary == nil {
				primary = &ep.Nodes[i]
			}
		case "replica":
			replicas = append(replicas, n)
		}
	}
	if len(replicas) == 0 {
		return 0, nil
	}
	if primary == nil {
		return 0, errors.New("catch-up: topology has replicas but no primary")
	}

	start := time.Now()
	deadline := start.Add(timeout)
	tick := time.NewTicker(catchUpPoll)
	defer tick.Stop()
	for {
		info, err := infoReplication(ctx, d, *primary)
		if err != nil {
			return 0, err
		}
		master := InfoField(info, "master_repl_offset")
		caught := master != ""
		var lag []string
		for _, r := range replicas {
			info, err := infoReplication(ctx, d, r)
			if err != nil {
				return 0, err
			}
			slave := InfoField(info, "slave_repl_offset")
			if slave == "" || slave != master {
				caught = false
				lag = append(lag, fmt.Sprintf("%s slave_repl_offset %q", r.Name, slave))
			}
		}
		if caught {
			return time.Since(start), nil
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("replicas did not catch up within %s: %s master_repl_offset %q, %s",
				timeout, primary.Name, master, strings.Join(lag, ", "))
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-tick.C:
		}
	}
}

// waitLinkUp reads INFO replication on replica n every 10ms until it
// reports master_link_status:up or the ready timeout passes; the timeout
// error carries the last status and the node's last log lines.
func (d *Docker) waitLinkUp(ctx context.Context, n Node) error {
	deadline := time.Now().Add(d.readyTimeout)
	tick := time.NewTicker(catchUpPoll)
	defer tick.Stop()
	var status string
	var last error
	for {
		info, err := infoReplication(ctx, d, n)
		if err == nil {
			status = InfoField(info, "master_link_status")
			if status == "up" {
				return nil
			}
		}
		last = err
		if time.Now().After(deadline) {
			msg := fmt.Sprintf("replica %s did not report master_link_status:up within %s (last status %q)", n.Name, d.readyTimeout, status)
			if last != nil {
				msg += fmt.Sprintf(" (last error: %v)", last)
			}
			if logs := d.lastLogLines(ctx, n.ID, logLines); logs != "" {
				msg += "; last log lines:\n" + logs
			}
			return errors.New(msg)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
