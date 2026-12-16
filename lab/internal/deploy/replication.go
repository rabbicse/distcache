// This file covers replication in a primary+replica topology: waiting for
// a replica's link to come up and reading fields out of INFO replies. How
// long replicas take to catch up is measured by the load engine over RESP
// (package repl), not here through docker exec.

package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// linkPoll is how often waitLinkUp reads INFO replication.
const linkPoll = 10 * time.Millisecond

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

// waitLinkUp reads INFO replication on replica n every 10ms until it
// reports master_link_status:up or the ready timeout passes; the timeout
// error carries the last status and the node's last log lines.
func (d *Docker) waitLinkUp(ctx context.Context, n Node) error {
	deadline := time.Now().Add(d.readyTimeout)
	tick := time.NewTicker(linkPoll)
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
