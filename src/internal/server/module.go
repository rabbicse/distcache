// Registry of the commands of the Redis 8 modules (bf, ReJSON, timeseries,
// search, vectorset). Redis 8 ships these as modules loaded at startup, so
// their commands differ from built-ins in what COMMAND, ACL CAT, MODULE LIST
// and HELLO report: a "module" flag, explicit ACL categories (no implicit
// @slow), group "module" and the module name in COMMAND DOCS.
//
// Each module data type registers its commands from an init function in its
// own cmd_<type>.go file with registerModuleCommands, so adding a type never
// edits registerCommands' table. docs/internals/module-types.md has the steps.

package server

import (
	"slices"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/acl"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// moduleInfo is one Redis 8 module as MODULE LIST, HELLO and INFO modules
// report it.
type moduleInfo struct {
	// Name is the module name ("bf"); COMMAND LIST FILTERBY MODULE and
	// COMMAND DOCS use it.
	Name string
	// Version is the module version Redis 8.4 reports (major*10000 +
	// minor*100 + patch).
	Version int64
	// Path is the shared object the official Redis 8.4 images load.
	Path string
	// Options is the INFO modules options list ("handle-io-errors").
	Options string
}

// knownModules lists every Redis 8 module DistCache implements commands of,
// assigned here once so parallel work never edits the list. A module is
// reported (MODULE LIST, HELLO, INFO) only once at least one of its commands
// is registered.
var knownModules = []moduleInfo{
	{Name: "bf", Version: 80400, Path: "/usr/local/lib/redis/modules/redisbloom.so", Options: "handle-io-errors"},
	{Name: "ReJSON", Version: 80400, Path: "/usr/local/lib/redis/modules/rejson.so", Options: "handle-io-errors"},
	{Name: "timeseries", Version: 80400, Path: "/usr/local/lib/redis/modules/redistimeseries.so", Options: "handle-io-errors"},
	{Name: "search", Version: 80400, Path: "/usr/local/lib/redis/modules/redisearch.so"},
	// Vector sets are built into redis-server (moduleLoadInternalModules),
	// so they have no path; name, version and options are from vset.c. The
	// paths above are those of the official images, still to be confirmed.
	{Name: "vectorset", Version: 1, Path: "", Options: "handle-io-errors|handle-repl-async-load"},
}

// moduleCommand is one module command. Its fields mirror what the module
// passes to RedisModule_CreateCommand, RedisModule_SetCommandACLCategories
// and RedisModule_SetCommandInfo.
type moduleCommand struct {
	// Name is the lower-case command name ("bf.add").
	Name string
	// Arity follows the Redis convention: n is exactly n arguments
	// (command name included), -n is at least n. A module command without
	// command info has arity -1 and checks its arguments itself.
	Arity int
	// Flags is a DistCache flag string as in commandSpec ("write denyoom");
	// the module flag is added automatically. The flags drive locking and
	// propagation exactly as for built-ins, so they must match the module's.
	Flags string
	// First, Last and Step are the key positions; Keys, when set, replaces
	// them for commands whose keys move (numkeys arguments).
	First, Last, Step int
	Keys              KeysFunc
	Handler           Handler
	// Prepare, when set, runs before a command from a client takes its
	// locks, for work that needs less than the handler's lock; it takes its
	// own locks and leaves its result in the context. It does not run inside
	// MULTI or a script, so the handler must work without it.
	Prepare func(*Ctx)
	// ACL is the space-separated ACL categories the module sets, without
	// '@' ("write bloom"). Redis does not add implicit categories to module
	// commands: no @slow unless listed. Copy Flags from the module's mode
	// string and ACL from its ACL string separately: "fast" in the ACL
	// string (BF.RESERVE's "write fast") is the @fast category only and
	// does not set the fast flag.
	ACL string
	// Notify, when non-zero, is the keyspace event class (config.Notify*)
	// fired for every key of a call that changed data, with the command name
	// as event, like built-in writes. Leave it zero when the module notifies
	// itself (or not at all) and call c.server.notify in the handler.
	Notify int64
	// Summary, Complexity and Since are the COMMAND DOCS fields; empty for a
	// command the module gives no command info.
	Summary, Complexity, Since string
	// History lists the (version, change) pairs COMMAND DOCS reports.
	History [][2]string
	// Args is the argument table COMMAND DOCS reports as "arguments", from
	// the module's command info (module_args.go); nil for a command the
	// module gives no command info.
	Args []moduleArg
}

// moduleRegistration is the commands one init function registered.
type moduleRegistration struct {
	module   string
	commands []moduleCommand
}

// moduleRegs collects registerModuleCommands calls. Init functions fill it
// before any Server exists; registerCommands reads it.
var moduleRegs []moduleRegistration

// registerModuleCommands registers commands of module (a knownModules name).
// Call it from an init function of the file implementing them. It panics on
// an unknown module or a bad flag string, which are programming errors.
func registerModuleCommands(module string, cmds ...moduleCommand) {
	if moduleByName(module) == nil {
		panic("server: unknown module " + module)
	}
	for _, mc := range cmds {
		if mc.Name == "" || mc.Name != strings.ToLower(mc.Name) || mc.Handler == nil {
			panic("server: module command needs a lower-case name and a handler: " + mc.Name)
		}
		parseFlags(mc.Flags)
		validateModuleArgs(mc.Name, mc.Args)
		for _, cat := range strings.Fields(mc.ACL) {
			acl.AddCategory(cat)
		}
	}
	moduleRegs = append(moduleRegs, moduleRegistration{module: module, commands: cmds})
}

// moduleByName returns the knownModules entry called name (case-insensitive,
// as Redis's module dictionary), or nil.
func moduleByName(name string) *moduleInfo {
	for i := range knownModules {
		if strings.EqualFold(knownModules[i].Name, name) {
			return &knownModules[i]
		}
	}
	return nil
}

// addModuleCommands adds every registered module command to s.commands,
// honouring rename-command, and records the loaded modules. registerCommands
// calls it after the built-in table; buildACL gives the commands their ACL
// view (aclModuleDef).
func (s *Server) addModuleCommands(renamed map[string]string) {
	for _, reg := range moduleRegs {
		mod := moduleByName(reg.module)
		if !slices.Contains(s.modules, mod) {
			s.modules = append(s.modules, mod)
		}
		for _, mc := range reg.commands {
			name := mc.Name
			if nn, ok := renamed[name]; ok {
				if nn == "" {
					continue
				}
				name = strings.ToLower(nn)
			}
			s.commands[name] = newModuleCommand(mod.Name, mc)
		}
	}
}

// newModuleCommand builds the command table entry of mc, a command of the
// module called module.
func newModuleCommand(module string, mc moduleCommand) *Command {
	cmd := &Command{
		Name: mc.Name, Arity: mc.Arity, Flags: parseFlags(mc.Flags) | FlagModule,
		First: mc.First, Last: mc.Last, Step: mc.Step, Group: "module", Handler: mc.Handler,
		Keys: mc.Keys, Module: module, prepare: mc.Prepare,
		Summary: mc.Summary, Complexity: mc.Complexity, Since: mc.Since, History: mc.History, Args: mc.Args,
	}
	if cmd.Has(FlagWrite) && mc.Notify != 0 {
		cmd.NotifyClass = mc.Notify
		cmd.Event = mc.Name
	}
	return cmd
}

// writeModuleList writes the loaded modules as MODULE LIST and HELLO do: an
// array of maps with name, ver, path and args.
func (s *Server) writeModuleList(c *Ctx) {
	c.W.WriteArrayLen(len(s.modules))
	for _, m := range s.modules {
		c.W.WriteMapLen(4)
		c.W.WriteBulkString("name")
		c.W.WriteBulkString(m.Name)
		c.W.WriteBulkString("ver")
		c.W.WriteInt(m.Version)
		c.W.WriteBulkString("path")
		c.W.WriteBulkString(m.Path)
		c.W.WriteBulkString("args")
		c.W.WriteArrayLen(0)
	}
}

// moduleInfoLines returns the INFO modules section's key/value pairs.
func (s *Server) moduleInfoLines() []any {
	kv := make([]any, 0, 2*len(s.modules))
	for _, m := range s.modules {
		kv = append(kv, "module", "name="+m.Name+",ver="+strconv.FormatInt(m.Version, 10)+
			",api=1,filters=0,usedby=[],using=[],options=["+m.Options+"]")
	}
	return kv
}

// writeModuleDocs writes a module command's COMMAND DOCS map: the documented
// fields it has, then group "module", the module name, the history and the
// argument table, in the order of Redis's addReplyCommandDocs.
func writeModuleDocs(w *resp.Writer, cmd *Command) {
	var kv []string
	if cmd.Summary != "" {
		kv = append(kv, "summary", cmd.Summary)
	}
	if cmd.Since != "" {
		kv = append(kv, "since", cmd.Since)
	}
	kv = append(kv, "group", "module")
	if cmd.Complexity != "" {
		kv = append(kv, "complexity", cmd.Complexity)
	}
	kv = append(kv, "module", cmd.Module)
	n := len(kv) / 2
	if len(cmd.History) > 0 {
		n++
	}
	if len(cmd.Args) > 0 {
		n++
	}
	w.WriteMapLen(n)
	for _, s := range kv {
		w.WriteBulkString(s)
	}
	if len(cmd.History) > 0 {
		w.WriteBulkString("history")
		w.WriteSetLen(len(cmd.History))
		for _, h := range cmd.History {
			w.WriteArrayLen(2)
			w.WriteBulkString(h[0])
			w.WriteBulkString(h[1])
		}
	}
	if len(cmd.Args) > 0 {
		w.WriteBulkString("arguments")
		writeArgs(w, cmd.Args)
	}
}

// moduleKeyStatus classifies a key a module command opens, like RedisBloom's
// lookupStatus.
type moduleKeyStatus int

const (
	// moduleKeyOK: the key holds a value of the expected type.
	moduleKeyOK moduleKeyStatus = iota
	// moduleKeyEmpty: the key does not exist (or has expired).
	moduleKeyEmpty
	// moduleKeyMismatch: the key holds a value of another type.
	moduleKeyMismatch
)

// lookupModule returns the value at key as a T, the concrete Go type of a
// module value (*bloom.Filter, say), with its status. It never replies:
// modules differ in what a missing or mismatched key means (BF.EXISTS
// answers 0 for both, BF.INFO fails with "ERR not found" or WRONGTYPE).
func lookupModule[T storage.ModuleValue](c *Ctx, key string) (T, moduleKeyStatus) {
	var zero T
	e := c.Lookup(key)
	if e == nil {
		return zero, moduleKeyEmpty
	}
	v, ok := e.Value.(T)
	if !ok {
		return zero, moduleKeyMismatch
	}
	return v, moduleKeyOK
}
