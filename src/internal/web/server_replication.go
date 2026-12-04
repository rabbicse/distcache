// The Replication tab: the role, a master's replicas with offset and lag, a
// replica's master link, and the backlog numbers, from INFO replication. It
// has no actions and refreshes over the server stream.

package web

import (
	"net/http"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/srvview"
)

// replicationView is the data for "server-replication-body".
type replicationView struct {
	srvview.Replication
	// IsReplica is true when the server follows a master.
	IsReplica bool
	// Error is why INFO replication could not be read, "" on success.
	Error string
}

// handleServerReplication renders the Replication tab.
func (c *Console) handleServerReplication(w http.ResponseWriter, r *http.Request) {
	c.serverPage(w, r, "replication")
}

// replicationView reads INFO replication through d.
func (c *Console) replicationView(d *server.Session) replicationView {
	r, err := d.Exec("INFO", "replication")
	if err != nil || isErrReply(r) {
		c.log.Warn("web info replication", "err", replyErr(r, err))
		return replicationView{Error: "The replication state could not be read."}
	}
	info := srvview.ParseReplication(string(r.Str))
	return replicationView{Replication: info, IsReplica: info.Role == "slave"}
}
