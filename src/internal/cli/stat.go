// --stat: one line of server figures (keys, memory, clients, requests,
// connections, background child) per interval, from INFO, with the header
// repeated every 20 lines.

package cli

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// infoFields parses an INFO reply into field -> value.
func infoFields(text string) map[string]string {
	fields := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if k, v, ok := strings.Cut(line, ":"); ok && !strings.HasPrefix(line, "#") {
			fields[k] = v
		}
	}
	return fields
}

// keyspaceKeys sums keys=N over the db lines of INFO keyspace.
func keyspaceKeys(fields map[string]string) int64 {
	var total int64
	for k, v := range fields {
		if !strings.HasPrefix(k, "db") {
			continue
		}
		for _, part := range strings.Split(v, ",") {
			if n, ok := strings.CutPrefix(part, "keys="); ok {
				if keys, err := strconv.ParseInt(n, 10, 64); err == nil {
					total += keys
				}
			}
		}
	}
	return total
}

// stat runs --stat until interrupted.
func (c *CLI) stat() int {
	out := c.env.Stdout
	interval := c.opts.Interval
	if interval == 0 {
		interval = time.Second
	}
	var lastRequests int64 = -1
	for line := 0; ; line++ {
		v, err := c.conn.Do("INFO")
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "ERROR: %s\n", describeNetError(err))
			return 1
		}
		if v.Type == '-' {
			_, _ = fmt.Fprintf(c.env.Stderr, "ERROR: %s\n", v.Str)
			return 1
		}
		f := infoFields(string(v.Str))
		if line%20 == 0 {
			_, _ = fmt.Fprint(out, "------- data ------ --------------------- load -------------------- - child -\n"+
				"keys       mem      clients blocked requests            connections          \n")
		}
		used, _ := strconv.ParseInt(f["used_memory"], 10, 64)
		requests, _ := strconv.ParseInt(f["total_commands_processed"], 10, 64)
		delta := int64(0)
		if lastRequests >= 0 {
			delta = requests - lastRequests
		}
		lastRequests = requests
		child := ""
		switch {
		case f["rdb_bgsave_in_progress"] == "1":
			child = "SAVE"
		case f["aof_rewrite_in_progress"] == "1":
			child = "AOF"
		}
		_, _ = fmt.Fprintf(out, "%-11s%-9s%-8s%-8s%-20s%-12s%s\n",
			strconv.FormatInt(keyspaceKeys(f), 10), bytesToHuman(used), f["connected_clients"], f["blocked_clients"],
			fmt.Sprintf("%d (+%d)", requests, delta), f["total_connections_received"], child)
		time.Sleep(interval)
	}
}
