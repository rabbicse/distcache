// Runner for the Explore page: executes one catalogue example inside the
// browser session's key namespace, tracks the keys it touches, expires them
// and unlinks them on reset or session close. This file is the explorer's
// safety boundary: nothing outside ex:<tag>: may be read or written by a run.

package web

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rabbicse/distcache/src/internal/server"
)

// exKeyTTLms is the lifetime given to every key a run touches.
const exKeyTTLms = 900000

var (
	// errNotDemo refuses entries that are not demos.
	errNotDemo = errors.New("this operation is not run here; open it in the Console")
	// errReadOnlyReplica refuses runs on a server that is a replica.
	errReadOnlyReplica = errors.New("This server is a read-only replica; the explorer cannot change data here.")
	// errBlockingTimeout refuses blocking steps that could wait too long.
	errBlockingTimeout = errors.New("Blocking steps need a timeout above 0 and at most 1 second in the explorer.")
	// errLockedStep refuses edits to script calls, which cannot be checked key by key.
	errLockedStep = errors.New("Script steps cannot be edited in the explorer; use the Console.")
	// errLibraryConflict refuses a run whose function library name is taken by other code.
	errLibraryConflict = fmt.Errorf("A function library named %s is already loaded with different code; the explorer will not replace it. Delete it in the Console to run this example.", explorerLibraryName)
	// errCommandChanged refuses an edited step that runs another command.
	errCommandChanged = errors.New("The explorer runs this example's command; use the Console for others.")
)

// exKeyRef names one tracked explorer key.
type exKeyRef struct {
	DB  int
	Key string
}

// stepResult is the outcome of one step.
type stepResult struct {
	// Line is the command as run, with placeholders expanded.
	Line string
	// Other is true when the step ran on a temporary second client.
	Other bool
	Reply replyView
}

// runResult is the outcome of one example run.
type runResult struct {
	Steps         []stepResult
	Before, After []keySnap
	Diffs         []keyDiff
	// Failed names the failing phase and step, empty on success.
	Failed string
}

// exploreTagFn generates session tags; tests replace it.
var exploreTagFn = newExploreTag

// containerCommands are commands whose first argument selects a subcommand.
var containerCommands = map[string]bool{
	"OBJECT": true, "XINFO": true, "XGROUP": true, "CLIENT": true, "CONFIG": true,
	"MEMORY": true, "SCRIPT": true, "FUNCTION": true, "COMMAND": true, "PUBSUB": true,
	"ACL": true, "CLUSTER": true, "LATENCY": true, "MODULE": true, "SLOWLOG": true,
	"DEBUG": true,
}

// sameCommand reports whether edited runs the same command (and subcommand,
// for container commands) as orig.
func sameCommand(orig, edited []string) bool {
	if len(orig) == 0 || len(edited) == 0 || !strings.EqualFold(orig[0], edited[0]) {
		return false
	}
	if containerCommands[strings.ToUpper(orig[0])] && len(orig) > 1 {
		return len(edited) > 1 && strings.EqualFold(orig[1], edited[1])
	}
	return true
}

// checkSortPatterns requires every BY and GET pattern of a SORT line to live
// in the namespace. "#" (GET) and BY patterns without "*" or "->" read
// nothing, so they pass.
func checkSortPatterns(args []string, tag string) error {
	return sortPatternsWithin(args, "ex:"+tag+":")
}

// sortPatternsWithin is checkSortPatterns for any key prefix: every BY and
// GET pattern of a SORT line must start with prefix, unless it reads nothing.
func sortPatternsWithin(args []string, prefix string) error {
	if len(args) == 0 {
		return nil
	}
	if n := strings.ToUpper(args[0]); n != "SORT" && n != "SORT_RO" {
		return nil
	}
	for i := 2; i < len(args); i++ {
		switch strings.ToUpper(args[i]) {
		case "LIMIT":
			i += 2
		case "STORE":
			i++
		case "BY", "GET":
			by := strings.EqualFold(args[i], "BY")
			i++
			if i >= len(args) {
				return nil
			}
			p := args[i]
			switch {
			case strings.HasPrefix(p, prefix):
			case !by && p == "#":
			case by && !strings.ContainsAny(p, "*") && !strings.Contains(p, "->"):
			default:
				return errOutsideNamespace
			}
		}
	}
	return nil
}

// quoteLine joins args into a console line, quoting where needed. Quoted
// arguments use only the escapes parseCommandLine understands (\" \\ \n \r
// \t \b \a and \xHH), so parseCommandLine(quoteLine(a)) returns a.
func quoteLine(args []string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		if needsQuotes(a) {
			parts[i] = quoteArg(a)
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}

// needsQuotes reports whether a cannot be written bare in a console line.
func needsQuotes(a string) bool {
	if a == "" {
		return true
	}
	for _, r := range a {
		if r == utf8.RuneError || r == ' ' || r == '"' || r == '\'' || r == '\\' || !unicode.IsPrint(r) {
			return true
		}
	}
	return false
}

// quoteArg writes a as a double-quoted console argument. Printable UTF-8 is
// kept as is; every other byte becomes \xHH or a named escape.
func quoteArg(a string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for i := 0; i < len(a); {
		r, n := utf8.DecodeRuneInString(a[i:])
		switch {
		case r == utf8.RuneError && n <= 1:
			fmt.Fprintf(&sb, "\\x%02x", a[i])
		case r == '"' || r == '\\':
			sb.WriteByte('\\')
			sb.WriteRune(r)
		case r == '\n':
			sb.WriteString(`\n`)
		case r == '\r':
			sb.WriteString(`\r`)
		case r == '\t':
			sb.WriteString(`\t`)
		case r == '\b':
			sb.WriteString(`\b`)
		case r == '\a':
			sb.WriteString(`\a`)
		case unicode.IsPrint(r) || r == ' ':
			sb.WriteString(a[i : i+n])
		default:
			for _, b := range []byte(a[i : i+n]) {
				fmt.Fprintf(&sb, "\\x%02x", b)
			}
		}
		i += n
	}
	sb.WriteByte('"')
	return sb.String()
}

// vet checks one expanded command line: deny list, SORT patterns and key
// namespace. It returns the keys the line touches, each with its database
// (cur is the database in effect, updated by SELECT).
func vet(db *server.Session, args []string, tag string, cur *int) ([]exKeyRef, error) {
	if len(args) == 0 {
		return nil, errors.New("empty command")
	}
	name := strings.ToUpper(args[0])
	if timeout, ok := timeoutSeconds[name]; ok {
		if t, known := timeout(args); known && (t == 0 || t > 1) {
			return nil, errBlockingTimeout
		}
	}
	if reason, bad := denyReason(args); bad {
		return nil, fmt.Errorf("The explorer cannot run %s: %s", name, reason)
	}
	if err := checkSortPatterns(args, tag); err != nil {
		return nil, err
	}
	keys, err := checkKeys(db, args, tag)
	if err != nil {
		return nil, err
	}
	var refs []exKeyRef
	for _, k := range keys {
		refs = append(refs, exKeyRef{*cur, k})
	}
	switch {
	case name == "SELECT" && len(args) == 2:
		if n, err := strconv.Atoi(args[1]); err == nil {
			*cur = n
		}
	case name == "MOVE" && len(args) == 3:
		if n, err := strconv.Atoi(args[2]); err == nil && len(keys) > 0 {
			refs = append(refs, exKeyRef{n, keys[0]})
		}
	case name == "COPY" && len(keys) == 2:
		for i := 3; i+1 < len(args); i++ {
			if strings.EqualFold(args[i], "DB") {
				if n, err := strconv.Atoi(args[i+1]); err == nil {
					refs = append(refs, exKeyRef{n, keys[1]})
				}
			}
		}
	}
	return refs, nil
}

// replyError returns the message of an error reply, or "".
func replyError(typ byte, str []byte) string {
	if typ == '-' || typ == '!' {
		return string(str)
	}
	return ""
}

// runExample runs example ex of op for session s. edited, when non-empty,
// replaces the last step. The error is non-nil only for refusals; failures
// during the run are reported in runResult.Failed.
func (c *Console) runExample(s *session, op *opEntry, ex int, edited string) (runResult, error) {
	var res runResult
	if ex < 0 || ex >= len(op.Examples) {
		return res, errors.New("unknown example")
	}
	if op.Kind != kindDemo {
		return res, errNotDemo
	}
	example := op.Examples[ex]
	tag := s.exTag
	err := s.withData(func(db *server.Session) error {
		if v, err := db.Exec("ROLE"); err == nil && len(v.Elems) > 0 && string(v.Elems[0].Str) == "slave" {
			return errReadOnlyReplica
		}
		// Expand everything first so a refusal runs nothing.
		setup := make([][]string, len(example.Setup))
		for i, l := range example.Setup {
			a, err := parseCommandLine(l)
			if err != nil {
				return fmt.Errorf("setup step %d: %v", i+1, err)
			}
			setup[i] = exploreArgs(a, tag)
		}
		steps := make([][]string, len(example.Steps))
		for i, st := range example.Steps {
			a, err := parseCommandLine(st.Line)
			if err != nil {
				return fmt.Errorf("step %d: %v", i+1, err)
			}
			steps[i] = exploreArgs(a, tag)
		}
		if len(steps) == 0 {
			return errors.New("example has no steps")
		}
		if strings.TrimSpace(edited) != "" {
			a, err := parseCommandLine(edited)
			if err != nil {
				return err
			}
			a = exploreArgs(a, tag)
			last := steps[len(steps)-1]
			if !sameCommand(last, a) {
				return errCommandChanged
			}
			if lockedStep(last[0]) && quoteLine(a) != quoteLine(last) {
				return errLockedStep
			}
			steps[len(steps)-1] = a
		}
		watch := exploreArgs(example.Watch, tag)

		start := db.DB()
		cur := start
		var tracked, fresh []exKeyRef
		for _, w := range watch {
			if !strings.HasPrefix(w, "ex:"+tag+":") {
				return errOutsideNamespace
			}
			r := exKeyRef{cur, w}
			tracked, fresh = append(tracked, r), append(fresh, r)
		}
		for _, a := range setup {
			refs, err := vet(db, a, tag, &cur)
			if err != nil {
				return err
			}
			tracked, fresh = append(tracked, refs...), append(fresh, refs...)
		}
		for _, a := range steps {
			refs, err := vet(db, a, tag, &cur)
			if err != nil {
				return err
			}
			tracked = append(tracked, refs...)
		}
		if err := ensureLibrary(db, example.Library); err != nil {
			return err
		}
		if s.exKeys == nil {
			s.exKeys = map[exKeyRef]struct{}{}
		}
		for _, r := range tracked {
			s.exKeys[r] = struct{}{}
		}
		defer func() {
			// The run may have ended in another database or an open MULTI.
			_, _ = db.Exec("DISCARD")
			_, _ = db.Exec("UNWATCH")
			expireTracked(db, s.exKeys, start)
			selectDB(db, start)
		}()

		_, _ = db.Exec("DISCARD")
		_, _ = db.Exec("UNWATCH")
		unlinkRefs(db, fresh, start)
		for i, a := range setup {
			v, err := db.Exec(a...)
			if err != nil {
				res.Failed = fmt.Sprintf("setup step %d: %v", i+1, err)
				return nil
			}
			if msg := replyError(v.Type, v.Str); msg != "" {
				res.Failed = fmt.Sprintf("setup step %d: %s", i+1, msg)
				return nil
			}
		}
		for _, k := range watch {
			snap, err := snapshotKey(db, k, example.View)
			if err != nil {
				res.Failed = "snapshot: " + err.Error()
				return nil
			}
			res.Before = append(res.Before, snap)
		}
		for i, a := range steps {
			sr := stepResult{Line: quoteLine(a), Other: example.Steps[i].Other}
			runner := db
			if sr.Other {
				runner = c.newServerSession(s.user, true)
				selectDB(runner, db.DB())
			}
			v, err := runner.Exec(a...)
			if sr.Other {
				runner.Close()
			}
			if err != nil {
				res.Steps = append(res.Steps, sr)
				res.Failed = fmt.Sprintf("step %d: %v", i+1, err)
				break
			}
			sr.Reply = viewOf(v)
			res.Steps = append(res.Steps, sr)
		}
		_, _ = db.Exec("DISCARD")
		_, _ = db.Exec("UNWATCH")
		selectDB(db, start)
		for i, k := range watch {
			snap, err := snapshotKey(db, k, example.View)
			if err != nil {
				if res.Failed == "" {
					res.Failed = "snapshot: " + err.Error()
				}
				return nil
			}
			res.After = append(res.After, snap)
			res.Diffs = append(res.Diffs, diffSnap(res.Before[i], snap))
		}
		return nil
	})
	if err != nil {
		return runResult{}, err
	}
	return res, nil
}

// ensureLibrary loads the function library code unless the same code is
// already loaded under its name. A library of that name with other code is
// refused with errLibraryConflict, never replaced. Empty code does nothing.
func ensureLibrary(db *server.Session, code string) error {
	if code == "" {
		return nil
	}
	name := strings.TrimPrefix(strings.SplitN(code, "\n", 2)[0], "#!lua name=")
	v, err := db.Exec("FUNCTION", "LIST", "LIBRARYNAME", name, "WITHCODE")
	if err != nil {
		return err
	}
	if msg := replyError(v.Type, v.Str); msg != "" {
		return errors.New(msg)
	}
	for _, lib := range v.Elems {
		f := lib.Elems
		for i := 0; i+1 < len(f); i += 2 {
			if string(f[i].Str) != "library_code" {
				continue
			}
			if string(f[i+1].Str) == code {
				return nil
			}
			return errLibraryConflict
		}
	}
	v, err = db.Exec("FUNCTION", "LOAD", code)
	if err != nil {
		return err
	}
	if msg := replyError(v.Type, v.Str); msg != "" {
		return errors.New(msg)
	}
	return nil
}

// selectDB switches db to n when it is elsewhere.
func selectDB(db *server.Session, n int) {
	if db.DB() != n {
		_, _ = db.Exec("SELECT", strconv.Itoa(n))
	}
}

// expireTracked gives every key the session tracks the explorer TTL.
func expireTracked(db *server.Session, refs map[exKeyRef]struct{}, restore int) {
	for r := range refs {
		selectDB(db, r.DB)
		_, _ = db.Exec("PEXPIRE", r.Key, strconv.Itoa(exKeyTTLms))
	}
	selectDB(db, restore)
}

// unlinkRefs unlinks the keys and returns how many existed.
func unlinkRefs(db *server.Session, refs []exKeyRef, restore int) int {
	n := 0
	for _, r := range refs {
		selectDB(db, r.DB)
		if v, err := db.Exec("UNLINK", r.Key); err == nil && v.Type == ':' {
			n += int(v.Int)
		}
	}
	selectDB(db, restore)
	return n
}

// unlinkTracked unlinks and forgets every tracked key of s. The caller holds
// s.dataMu and passes the data session.
func unlinkTracked(s *session, db *server.Session) int {
	refs := make([]exKeyRef, 0, len(s.exKeys))
	for r := range s.exKeys {
		refs = append(refs, r)
	}
	n := unlinkRefs(db, refs, db.DB())
	s.exKeys = nil
	return n
}

// resetExplorer unlinks every key the session's explorer runs touched and
// returns how many were removed.
func (c *Console) resetExplorer(s *session) (int, error) {
	n := 0
	err := s.withData(func(db *server.Session) error {
		n = unlinkTracked(s, db)
		return nil
	})
	return n, err
}
