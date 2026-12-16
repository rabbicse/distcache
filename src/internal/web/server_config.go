// The Config tab: every setting from CONFIG GET *, grouped by name prefix and
// filterable. An editable row has an inline Save form that goes to the confirm
// panel; a read-only row says why. Secrets are never shown.

package web

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/srvview"
)

// secretConfig reports whether the console must never show the value of the
// named setting: the passwords and the TLS key passphrases.
func secretConfig(name string) bool {
	switch strings.ToLower(name) {
	case "requirepass", "masterauth", "tls-key-file-pass", "tls-client-key-file-pass":
		return true
	}
	return false
}

// configShown returns how the console shows value for the setting name: a
// secret as "(set)" or "(not set)", an empty value as "(empty)".
func configShown(name, value string) string {
	switch {
	case secretConfig(name) && value == "":
		return "(not set)"
	case secretConfig(name):
		return "(set)"
	case value == "":
		return "(empty)"
	}
	return value
}

// parseConfigQuery returns the cleaned q parameter of a Config request.
func parseConfigQuery(v url.Values) string {
	q := v.Get("q")
	if len(q) > maxClientsQuery {
		q = strings.ToValidUTF8(q[:maxClientsQuery], "")
	}
	return q
}

// configView is the data for "server-config-body".
type configView struct {
	// Groups are the settings that match the filter.
	Groups []configGroup
	// Count is the number of matching settings.
	Count int
	// Error is why the settings could not be read, "" on success.
	Error string
}

// configGroup is a srvview.ConfigGroup with each row's display value.
type configGroup struct {
	Prefix string
	Rows   []configRow
}

// configRow is one setting as the page shows it.
type configRow struct {
	srvview.ConfigRow
	// Shown is the value for display ("(empty)" for an empty one); the raw
	// value stays in ConfigRow.Value for the edit input. Secret is true for
	// a password, whose edit input then starts empty.
	Shown  string
	Secret bool
}

// handleServerConfig renders the Config tab.
func (c *Console) handleServerConfig(w http.ResponseWriter, r *http.Request) {
	c.serverPage(w, r, "config")
}

// configView reads every setting through d and groups the ones matching q.
func (c *Console) configView(q string, d *server.Session) configView {
	r, err := d.Exec("CONFIG", "GET", "*")
	if err != nil || isErrReply(r) {
		c.log.Warn("web config get", "err", replyErr(r, err))
		return configView{Error: "The settings could not be read."}
	}
	// Secrets are masked before filtering, so a filter cannot probe them;
	// other values stay raw, for the edit input, and are dressed for display
	// only below.
	var pairs [][2]string
	for i := 0; i+1 < len(r.Elems); i += 2 {
		name, value := string(r.Elems[i].Str), string(r.Elems[i+1].Str)
		if secretConfig(name) {
			value = configShown(name, value)
		}
		pairs = append(pairs, [2]string{name, value})
	}
	var v configView
	for _, g := range srvview.GroupConfig(pairs, q, c.cfg.Mutable, c.cfg.Protected) {
		cg := configGroup{Prefix: g.Prefix}
		for _, row := range g.Rows {
			// A secret's value was masked above; masking again would turn
			// "(not set)" into "(set)".
			shown := row.Value
			if !secretConfig(row.Name) {
				shown = configShown(row.Name, row.Value)
			}
			cg.Rows = append(cg.Rows, configRow{ConfigRow: row, Shown: shown, Secret: secretConfig(row.Name)})
			v.Count++
		}
		v.Groups = append(v.Groups, cg)
	}
	return v
}
