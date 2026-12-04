// Reference cards of the Explore page: the list of commands that are safe to
// run in place, and the runner for a reference example. Reference runs use
// the browser session's data session but, unlike demos, have no key
// namespace, snapshots or diffs, so only commands that change no data run.

package web

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/server"
)

// refSimple lists the commands that are safe with any arguments.
var refSimple = map[string]bool{
	"INFO": true, "TIME": true, "PING": true, "ECHO": true, "DBSIZE": true,
	"ROLE": true, "LASTSAVE": true, "LOLWUT": true,
}

// refSub lists, per container command, the subcommands that are safe.
var refSub = map[string][]string{
	"COMMAND":  {"COUNT", "INFO", "DOCS", "LIST", "GETKEYS"},
	"CONFIG":   {"GET"},
	"CLIENT":   {"INFO", "LIST", "GETNAME", "ID"},
	"SLOWLOG":  {"GET", "LEN"},
	"LATENCY":  {"LATEST", "HISTORY", "DOCTOR"},
	"MEMORY":   {"STATS", "USAGE", "DOCTOR", "MALLOC-STATS"},
	"PUBSUB":   {"CHANNELS", "NUMSUB", "NUMPAT", "SHARDCHANNELS", "SHARDNUMSUB"},
	"SCRIPT":   {"EXISTS"},
	"FUNCTION": {"LIST", "STATS"},
	"CLUSTER":  {"INFO", "MYID", "SLOTS", "SHARDS", "NODES", "KEYSLOT", "COUNTKEYSINSLOT"},
}

// safeReference reports whether a command line only reads server or
// connection information, so the Explore page may run it in place.
func safeReference(args []string) bool {
	if len(args) == 0 {
		return false
	}
	name := strings.ToUpper(args[0])
	if refSimple[name] {
		return true
	}
	if name == "HELLO" {
		return len(args) == 1
	}
	subs, ok := refSub[name]
	if !ok || len(args) < 2 {
		return false
	}
	for _, s := range subs {
		if strings.EqualFold(args[1], s) {
			return true
		}
	}
	return false
}

// refRunnable reports whether the reference Run accepts a command line:
// safeReference plus PUBLISH and SPUBLISH, which change no data.
func refRunnable(args []string) bool {
	if len(args) > 0 {
		if n := strings.ToUpper(args[0]); n == "PUBLISH" || n == "SPUBLISH" {
			return true
		}
	}
	return safeReference(args)
}

// refStepsRunnable parses an example's steps and reports whether every one
// may run; the parsed commands are returned for running.
func refStepsRunnable(ex opExample) ([][]string, bool) {
	if len(ex.Steps) == 0 {
		return nil, false
	}
	cmds := make([][]string, 0, len(ex.Steps))
	for _, st := range ex.Steps {
		args, err := parseCommandLine(st.Line)
		if err != nil || !refRunnable(args) {
			return nil, false
		}
		cmds = append(cmds, args)
	}
	return cmds, true
}

// consoleHref is the Console link that pre-fills a line. Spaces are written
// as %20 so html/template does not rewrite the plus signs.
func consoleHref(line string) string {
	return "/console?line=" + strings.ReplaceAll(url.QueryEscape(line), "+", "%20")
}

// refRunSteps runs a reference example's commands on the browser session's
// data session and returns each reply. A command that fails to execute ends
// the run with Failed set.
func (c *Console) refRunSteps(s *session, cmds [][]string) (res runResult, err error) {
	err = s.withData(func(db *server.Session) error {
		for i, a := range cmds {
			sr := stepResult{Line: quoteLine(a)}
			v, execErr := db.Exec(a...)
			if execErr != nil {
				res.Steps = append(res.Steps, sr)
				res.Failed = "step " + strconv.Itoa(i+1) + ": " + execErr.Error()
				return nil
			}
			sr.Reply = viewOf(v)
			res.Steps = append(res.Steps, sr)
		}
		return nil
	})
	return res, err
}

// handleExploreRef runs a reference example in place. Only kindReference
// entries whose every step is runnable are accepted; anything else gets a
// 400 message box pointing at the Console.
func (c *Console) handleExploreRef(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	r.Body = http.MaxBytesReader(w, r.Body, maxCommandBytes)
	if err := r.ParseForm(); err != nil {
		c.message(w, "msg-error", "The request is too large.")
		return
	}
	op, ok := lookupOp(r.PostFormValue("name"))
	if !ok {
		c.message(w, "msg-error", "Unknown operation.")
		return
	}
	ex, err := strconv.Atoi(r.PostFormValue("ex"))
	if err != nil || ex < 0 || ex >= len(op.Examples) {
		ex = 0
	}
	var cmds [][]string
	okRun := false
	if op.Kind == kindReference && len(op.Examples) > 0 {
		cmds, okRun = refStepsRunnable(op.Examples[ex])
	}
	if !okRun {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		c.message(w, "msg-error", "Run this from the Console")
		return
	}
	c.auditExplore(r, s, op.Name, ex, false)
	res, err := c.refRunSteps(s, cmds)
	if errors.Is(err, errSessionClosed) {
		c.refuseUnauthenticated(w, r)
		return
	}
	if err != nil {
		c.log.Warn("web explore ref", "op", op.Name, "err", err)
		c.message(w, "msg-error", "The example could not be run: "+capitalize(strings.TrimPrefix(err.Error(), "ERR ")))
		return
	}
	c.renderFragment(w, "explore-result", buildResultView(res, ""))
}
