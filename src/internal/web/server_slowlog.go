// The Slow log tab: SLOWLOG GET 128 as a table, the two settings that govern
// it, and a Reset button that goes through the confirm panel.

package web

import (
	"fmt"
	"net/http"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/srvview"
)

// slowlogRows is how many entries the tab asks the server for.
const slowlogRows = 128

// slowlogView is the data for "server-slowlog-body".
type slowlogView struct {
	// Threshold and MaxLen are the slowlog-log-slower-than and slowlog-max-len
	// settings, "" when they could not be read.
	Threshold, MaxLen string
	// Rows are the entries, newest first.
	Rows []slowlogRow
	// Error is why the entries could not be read, "" on success.
	Error string
}

// slowlogRow is one table row of the slow log.
type slowlogRow struct {
	ID                                  int64
	Time, Duration, Command, Addr, Name string
}

// handleServerSlowlog renders the Slow log tab.
func (c *Console) handleServerSlowlog(w http.ResponseWriter, r *http.Request) {
	c.serverPage(w, r, "slowlog")
}

// slowlogView reads the slow log and its settings through d.
func (c *Console) slowlogView(d *server.Session) slowlogView {
	v := slowlogView{
		Threshold: configValue(d, "slowlog-log-slower-than"),
		MaxLen:    configValue(d, "slowlog-max-len"),
	}
	r, err := d.Exec("SLOWLOG", "GET", fmt.Sprint(slowlogRows))
	if err != nil || r.Type == '-' || r.Type == '!' {
		c.log.Warn("web slowlog get", "err", replyErr(r, err))
		v.Error = "The slow log could not be read."
		return v
	}
	for _, e := range srvview.ParseSlowlog(r) {
		v.Rows = append(v.Rows, slowlogRow{
			ID: e.ID, Time: time.Unix(e.Unix, 0).Format("2006-01-02 15:04:05"),
			Duration: durationText(e.Micros), Command: quoteLine(e.Args), Addr: e.Addr, Name: e.Name,
		})
	}
	return v
}

// durationText formats a duration in microseconds for people: "850 µs" below
// a millisecond, "12.3 ms" below a second and "1.24 s" above.
func durationText(micros int64) string {
	switch {
	case micros < 1000:
		return fmt.Sprintf("%d µs", micros)
	case micros < 1_000_000:
		return fmt.Sprintf("%.1f ms", float64(micros)/1000)
	}
	return fmt.Sprintf("%.2f s", float64(micros)/1e6)
}
