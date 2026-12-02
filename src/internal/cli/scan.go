// --scan: list every key matching --pattern with a SCAN loop, one key per
// line (raw, or quoted when the output is formatted).

package cli

import (
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// scanPage runs one SCAN call and returns the next cursor and the keys.
func (c *CLI) scanPage(cursor string, extra ...string) (string, []resp.Value, error) {
	args := []string{"SCAN", cursor}
	if c.opts.Pattern != "" {
		args = append(args, "MATCH", c.opts.Pattern)
	}
	args = append(args, "COUNT", strconv.Itoa(c.opts.ScanCount))
	args = append(args, extra...)
	v, err := c.conn.Do(args...)
	if err != nil {
		return "", nil, err
	}
	if v.Type == '-' {
		return "", nil, fmt.Errorf("%s", v.Str)
	}
	if len(v.Elems) != 2 {
		return "", nil, fmt.Errorf("unexpected SCAN reply")
	}
	return string(v.Elems[0].Str), v.Elems[1].Elems, nil
}

// scan runs --scan.
func (c *CLI) scan() int {
	cursor := "0"
	for {
		next, keys, err := c.scanPage(cursor)
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
			return 1
		}
		for _, k := range keys {
			line := string(k.Str)
			if c.opts.Output != OutputRaw {
				line = Repr(k.Str)
			}
			io.WriteString(c.env.Stdout, line+"\n") //nolint:errcheck // a broken stdout ends the program anyway
		}
		if next == "0" {
			return 0
		}
		cursor = next
		if c.opts.Interval > 0 {
			time.Sleep(c.opts.Interval)
		}
	}
}
