// The guarded run of a confirmed edit plan: WATCH the key, check the guard
// read against what the user saw, then MULTI/EXEC the plan's commands.

package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// editResult is the outcome of runPlan (not runResult, which already means
// one explorer example run).
type editResult struct {
	Conflict  bool         // the data changed since the user opened it
	ServerErr string       // an error reply from the server, shown as is
	Replies   []resp.Value // the EXEC replies when the plan ran
}

// afterGuardHook, when set by a test, runs after the guard compare and before
// MULTI, to simulate a write from another client.
var afterGuardHook func()

// renamePlaceholder is the value edit.Build leaves in a hash field or sorted
// set member rename.
const renamePlaceholder = "<value>"

// isErrReply reports whether v is a Redis error reply.
func isErrReply(v resp.Value) bool { return v.Type == '-' || v.Type == '!' }

// guardHolds reports whether the guard read reply v meets g.
func guardHolds(g edit.Guard, v resp.Value) bool {
	if isErrReply(v) {
		return false
	}
	switch g.Mode {
	case edit.GuardNone:
		return true
	case edit.GuardWhole:
		// The read is "<sum of the canonical text>@<PEXPIRETIME>" (see
		// wholeGuardRead), compared whole so a changed expiry fails too.
		return v.Type == '$' && string(v.Str) == g.Sum
	case edit.GuardSum:
		if v.Null || (v.Type != '$' && v.Type != '+' && v.Type != '=' && v.Type != ',') {
			return false
		}
		return edit.Sum(v.Str) == g.Sum
	case edit.GuardAbsent:
		return replyEmpty(v)
	case edit.GuardExists:
		return !replyEmpty(v)
	case edit.GuardTTLState:
		if v.Type != ':' {
			return false
		}
		switch g.Sum {
		case "persistent":
			return v.Int == -1
		case "expiring":
			return v.Int >= 0
		}
		return false
	case edit.GuardType:
		return (v.Type == '+' || v.Type == '$') && string(v.Str) == g.Sum
	}
	return false
}

// replyEmpty reports whether v is nil, zero, false or empty.
func replyEmpty(v resp.Value) bool {
	switch v.Type {
	case ':', '#':
		return v.Int == 0
	case '*', '~', '>', '%':
		return len(v.Elems) == 0
	case '$', '+', '=':
		return v.Null || len(v.Str) == 0
	}
	return v.Null
}

// planCommands returns the plan's commands with the guard reply substituted
// for the placeholder of a hash field or sorted set member rename: only the
// value argument of the HSET (index 3) or the score argument of the ZADD
// (index 2), never a field, member or value the user typed.
func planCommands(p edit.Plan, guard resp.Value) [][]string {
	cmds := make([][]string, len(p.Commands))
	for i, c := range p.Commands {
		cmds[i] = c
		at := -1
		switch {
		case p.Kind == edit.KindHashRenameField && len(c) == 4 && strings.EqualFold(c[0], "HSET"):
			at = 3
		case p.Kind == edit.KindZsetRename && len(c) == 4 && strings.EqualFold(c[0], "ZADD"):
			at = 2
		}
		if at >= 0 && c[at] == renamePlaceholder {
			cp := append([]string(nil), c...)
			cp[at] = string(guard.Str)
			cmds[i] = cp
		}
	}
	return cmds
}

// runPlan runs pp against the data session in the plan's database. It never
// changes the browser's selected database (see withDataIn). A failed guard,
// a taken rename target, or a write to the key between WATCH and EXEC is a
// Conflict; an error reply is a ServerErr.
func (s *session) runPlan(pp pendingPlan) (res editResult, err error) {
	err = s.withDataIn(pp.db, func(db *server.Session) error {
		return showInMonitor(db, func() (gerr error) {
			res, gerr = guardedRun(db, pp)
			return gerr
		})
	})
	return res, err
}

// switchDB switches db to database n, reporting a refused SELECT.
func switchDB(db *server.Session, n int) error {
	v, err := db.Exec("SELECT", strconv.Itoa(n))
	if err != nil {
		return err
	}
	if msg := replyError(v.Type, v.Str); msg != "" {
		return errors.New(msg)
	}
	return nil
}

// guardedRun is the WATCH, guard, MULTI, EXEC sequence on db.
func guardedRun(db *server.Session, pp pendingPlan) (editResult, error) {
	p := pp.plan
	unwatch := func() {}
	if p.Key != "" { // a database-wide plan (flush) watches nothing
		if v, err := db.Exec("WATCH", p.Key); err != nil {
			return editResult{}, err
		} else if isErrReply(v) {
			return editResult{ServerErr: string(v.Str)}, nil
		}
		unwatch = func() { _, _ = db.Exec("UNWATCH") }
	}

	var gv resp.Value
	if p.Guard.Mode != edit.GuardNone {
		var err error
		if p.Guard.Mode == edit.GuardWhole {
			gv, err = wholeGuardRead(db.Exec, p)
		} else {
			gv, err = db.Exec(p.Guard.Read...)
		}
		if err != nil {
			unwatch()
			return editResult{}, err
		}
		if !guardHolds(p.Guard, gv) {
			unwatch()
			return editResult{Conflict: true}, nil
		}
	}
	if len(p.Absent) > 0 {
		// The new name of a field or member rename must still be free.
		v, err := db.Exec(p.Absent...)
		if err != nil {
			unwatch()
			return editResult{}, err
		}
		if isErrReply(v) || !replyEmpty(v) {
			unwatch()
			return editResult{Conflict: true}, nil
		}
	}
	if afterGuardHook != nil {
		afterGuardHook()
	}
	if v, err := db.Exec("MULTI"); err != nil {
		unwatch()
		return editResult{}, err
	} else if isErrReply(v) {
		unwatch()
		return editResult{ServerErr: string(v.Str)}, nil
	}
	for _, c := range planCommands(p, gv) {
		v, err := db.Exec(c...)
		if err != nil {
			_, _ = db.Exec("DISCARD")
			return editResult{}, err
		}
		if isErrReply(v) {
			_, _ = db.Exec("DISCARD")
			return editResult{ServerErr: string(v.Str)}, nil
		}
	}
	v, err := db.Exec("EXEC")
	if err != nil {
		return editResult{}, err
	}
	if isErrReply(v) {
		return editResult{ServerErr: string(v.Str)}, nil
	}
	if v.Null {
		return editResult{Conflict: true}, nil
	}
	for _, r := range v.Elems {
		if isErrReply(r) {
			return editResult{ServerErr: string(r.Str), Replies: v.Elems}, nil
		}
	}
	if p.Kind == edit.KindClientKill && len(v.Elems) == 1 && v.Elems[0].Type == ':' && v.Elems[0].Int == 0 {
		// CLIENT KILL ID answers 0 for a client that is gone; show it like
		// the address form's error rather than as a success.
		return editResult{ServerErr: noSuchClient, Replies: v.Elems}, nil
	}
	return editResult{Replies: v.Elems}, nil
}

// noSuchClient is the error shown when a CLIENT KILL finds no client; it is
// the text the server gives for a kill by address.
const noSuchClient = "ERR No such client"

// auditEdit logs one line for a confirmed edit: who, from where, which kind
// and commands, and how many keys. It never logs key names, values or
// arguments.
func (c *Console) auditEdit(r *http.Request, s *session, p edit.Plan) {
	names := make([]string, len(p.Commands))
	for i, cmd := range p.Commands {
		names[i] = strings.ToUpper(cmd[0])
	}
	keys := 1
	if p.Key == "" { // a flush names no key
		keys = 0
	}
	c.log.Info("web edit", "user", s.user, "ip", clientIP(r, c.trusted).String(),
		"kind", string(p.Kind), "cmds", strings.Join(names, ","), "keys", keys)
}

// replyErr returns err, or the error text of v when err is nil and v is an
// error reply, so a log line never reads "err=<nil>" for a refused command.
func replyErr(v resp.Value, err error) any {
	if err != nil {
		return err
	}
	if isErrReply(v) {
		return string(v.Str)
	}
	return nil
}
