// POST /server/action: the server pages' SLOWLOG RESET, CLIENT KILL, CONFIG
// SET and CONFIG REWRITE. Save builds the plan and shows the confirm panel;
// the shared POST /key/confirm runs it and sends the browser back to the page.
// The Settings page (settings.go) prepares its CONFIG SET and REWRITE through
// the same prepareServerAction.

package web

import (
	"net/http"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// serverActionArgs are the form fields a server action reads.
var serverActionArgs = []string{"id", "name", "value"}

// Notes shown under the commands of a server action's confirm panel.
const (
	clientKillNote    = "The client's connection closes. Most client libraries reconnect."
	configRewriteNote = "Writes the running settings into the config file the server was started with."
)

// serverPageFor returns the server page an action of kind k belongs to, or ""
// when k is not a server action.
func serverPageFor(k edit.Kind) string {
	switch k {
	case edit.KindSlowlogReset:
		return "/server/slowlog"
	case edit.KindClientKill:
		return "/server/clients"
	case edit.KindConfigSet, edit.KindConfigRewrite:
		return "/server/config"
	}
	return ""
}

// handleServerAction builds the plan for the posted server action, keeps it
// pending and shows its commands with Confirm and Cancel. It runs nothing.
// The plan is pinned to the session's selected database: these commands are
// not per-database, and the confirm panel does not name one.
func (c *Console) handleServerAction(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	if s == nil || s.data == nil {
		c.editMsg(w, http.StatusServiceUnavailable, "edit-message", editMessage{Text: "No server session"})
		return
	}
	kind := edit.Kind(r.PostFormValue("kind"))
	if serverPageFor(kind) == "" {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "Unknown server action"})
		return
	}
	ch := edit.Change{Kind: kind, Args: map[string]string{}, Nonce: randomToken()}
	for _, n := range serverActionArgs {
		if vals, ok := r.PostForm[n]; ok {
			ch.Args[n] = strings.ReplaceAll(vals[0], "\r\n", "\n")
		}
	}
	c.prepareServerAction(w, s, ch, "")
}

// prepareServerAction builds the plan for the server action ch, keeps it
// pending and shows its confirm panel. card is the Settings card the action
// came from ("" for the Server pages): the panel's Confirm then answers into
// that card's panel, and a success refreshes the card instead of reloading
// the page. Both the Server pages and the Settings page come through here.
func (c *Console) prepareServerAction(w http.ResponseWriter, s *session, ch edit.Change, card string) {
	kind := ch.Kind
	if kind == edit.KindConfigSet && secretConfig(ch.Args["name"]) && ch.Args["value"] == "" {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: "A password can't be set to empty from the console. To remove it, use CONFIG SET from distcache-cli."})
		return
	}
	plan, err := edit.Build(ch)
	if err != nil {
		c.editMsg(w, http.StatusBadRequest, "edit-message", editMessage{Text: strings.TrimPrefix(err.Error(), edit.ErrInvalid.Error()+": ")})
		return
	}
	view := editConfirmView{Commands: []string{quoteLine(plan.Commands[0])}}
	if kind == edit.KindConfigSet && secretConfig(ch.Args["name"]) {
		// The pending plan keeps the real value; the panel never shows it.
		view.Commands = []string{"CONFIG SET " + ch.Args["name"] + " (hidden)"}
	}
	switch kind {
	case edit.KindClientKill:
		view.Note = clientKillNote
	case edit.KindConfigRewrite:
		view.Note = configRewriteNote
	case edit.KindConfigSet:
		var now string
		err := s.withData(func(db *server.Session) error {
			now = configValue(db, ch.Args["name"])
			return nil
		})
		if err != nil {
			c.log.Warn("web server action save", "err", err)
			c.editMsg(w, http.StatusInternalServerError, "edit-message", editMessage{Text: "The change could not be prepared."})
			return
		}
		view.Note = "Now: " + configShown(ch.Args["name"], now)
	}
	if card != "" {
		view.Target = "#" + settingsPanelID(card)
	}
	view.ID = s.putPendingFor(plan, int(s.selectedDB.Load()), time.Now(), card)
	c.renderFragment(w, "edit-confirm", view)
}
