// The Clients tab: CLIENT LIST as a filterable, sortable table with a Kill
// button per network client, and the console's own browser sessions below it.

package web

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/srvview"
)

// maxClientsQuery is the longest filter, in bytes, the Clients tab accepts.
const maxClientsQuery = 200

// clientColumns are the sortable columns of the clients table, in display
// order, with their header text.
var clientColumns = []struct{ Key, Title string }{
	{"id", "ID"}, {"addr", "Address"}, {"name", "Name"}, {"db", "DB"}, {"age", "Age"},
	{"idle", "Idle"}, {"cmd", "Command"}, {"flags", "Flags"}, {"mem", "Memory"},
}

// clientsQuery is the cleaned query string of the Clients tab.
type clientsQuery struct {
	// Q is the filter, cut to maxClientsQuery bytes.
	Q string
	// Sort is a column key from clientColumns; "id" when the request named another.
	Sort string
	// Desc is true for dir=desc; anything else sorts ascending.
	Desc bool
}

// parseClientsQuery cleans the q, sort and dir parameters of a Clients
// request, so forged values never reach the page, the sort or the stream URL.
func parseClientsQuery(v url.Values) clientsQuery {
	q := v.Get("q")
	if len(q) > maxClientsQuery {
		q = strings.ToValidUTF8(q[:maxClientsQuery], "")
	}
	sort := "id"
	if s := v.Get("sort"); slices.ContainsFunc(clientColumns, func(c struct{ Key, Title string }) bool { return c.Key == s }) {
		sort = s
	}
	return clientsQuery{Q: q, Sort: sort, Desc: v.Get("dir") == "desc"}
}

// dir returns the dir parameter value for the query.
func (q clientsQuery) dir() string {
	if q.Desc {
		return "desc"
	}
	return "asc"
}

// values returns the query as URL parameters.
func (q clientsQuery) values() url.Values {
	return url.Values{"q": {q.Q}, "sort": {q.Sort}, "dir": {q.dir()}}
}

// streamURL is the /events/server URL that refreshes the page for q.
func (q clientsQuery) streamURL() string {
	v := q.values()
	v.Set("page", "clients")
	return "/events/server?" + v.Encode()
}

// clientsView is the data for "server-clients-body".
type clientsView struct {
	// Columns are the sortable headers with the link that sorts by each.
	Columns []clientsColumn
	// Rows are the network clients after filtering and sorting.
	Rows []clientRow
	// Sessions are the console's own browser sessions.
	Sessions []consoleSessionRow
	// Total is the number of network clients before filtering.
	Total int
	// Error is why the list could not be read, "" on success.
	Error string
}

// clientsColumn is one sortable table header.
type clientsColumn struct {
	Title, Href string
	// Mark is "▲" or "▼" on the sorted column, "" elsewhere.
	Mark string
}

// clientRow is one network client.
type clientRow struct {
	ID                                int64
	Addr, Name, Cmd, Flags, Age, Idle string
	DB                                int
	Mem                               string
}

// consoleSessionRow is one browser session of the console.
type consoleSessionRow struct {
	User, IP, Age, Idle string
}

// handleServerClients renders the Clients tab.
func (c *Console) handleServerClients(w http.ResponseWriter, r *http.Request) {
	c.serverPage(w, r, "clients")
}

// clientsView reads CLIENT LIST through d and the console's sessions.
func (c *Console) clientsView(q clientsQuery, d *server.Session) clientsView {
	v := clientsView{}
	for _, col := range clientColumns {
		cq := q
		cq.Sort, cq.Desc = col.Key, false
		mark := ""
		if col.Key == q.Sort {
			cq.Desc, mark = !q.Desc, "▲"
			if q.Desc {
				mark = "▼"
			}
		}
		v.Columns = append(v.Columns, clientsColumn{Title: col.Title, Href: "/server/clients?" + cq.values().Encode(), Mark: mark})
	}
	v.Sessions = c.consoleSessions()
	r, err := d.Exec("CLIENT", "LIST")
	if err != nil || isErrReply(r) {
		c.log.Warn("web client list", "err", err)
		v.Error = "The client list could not be read."
		return v
	}
	all := srvview.ParseClientList(string(r.Str))
	v.Total = len(all)
	shown := srvview.FilterClients(all, q.Q)
	srvview.SortClients(shown, q.Sort, q.Desc)
	for _, cl := range shown {
		v.Rows = append(v.Rows, clientRow{
			ID: cl.ID, Addr: cl.Addr, Name: cl.Name, DB: cl.DB, Cmd: cl.Cmd, Flags: cl.Flags,
			Age: secondsText(cl.Age), Idle: secondsText(cl.Idle), Mem: fmt.Sprintf("%d B", cl.Mem),
		})
	}
	return v
}

// consoleSessions lists the live browser sessions, oldest first.
func (c *Console) consoleSessions() []consoleSessionRow {
	c.authMu.Lock()
	now := c.now()
	type snap struct {
		row     consoleSessionRow
		created time.Time
	}
	var snaps []snap
	for _, s := range c.sessions {
		snaps = append(snaps, snap{consoleSessionRow{
			User: s.user, IP: s.ip,
			Age:  secondsText(int64(now.Sub(s.created).Seconds())),
			Idle: secondsText(int64(now.Sub(s.lastSeen).Seconds())),
		}, s.created})
	}
	c.authMu.Unlock()
	slices.SortFunc(snaps, func(a, b snap) int { return a.created.Compare(b.created) })
	rows := make([]consoleSessionRow, len(snaps))
	for i, s := range snaps {
		rows[i] = s.row
	}
	return rows
}

// secondsText formats a span in seconds as "42s", "5m 03s" or "3h 04m".
func secondsText(s int64) string {
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %02dm", s/3600, s%3600/60)
}
