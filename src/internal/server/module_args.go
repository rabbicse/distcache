// Argument tables of module commands for COMMAND DOCS: the "arguments" array
// Redis builds from RedisModule_SetCommandInfo's RedisModuleCommandArg list
// (addReplyCommandArgList in src/server.c, moduleCopyCommandArgs in
// src/module.c). A module family describes each command's arguments with the
// constructors below, in the order of the module's own command info:
//
//	Args: []moduleArg{
//		argKey("key"),
//		argInt("capacity").opt().tok("CAPACITY"),
//		argOneOf("mode", argToken("fast", "FAST"), argToken("slow", "SLOW")).opt(),
//		argString("item").multi(),
//	}
//
// docs/internals/module-types.md lists where the data comes from. The same
// representation holds the argument tables of Redis's built-in commands,
// generated into command_docs_gen.go.

package server

import "github.com/rabbicse/distcache/src/internal/resp"

// Argument types, as the strings COMMAND DOCS reports (ARG_TYPE_STR in
// Redis).
const (
	argTypeString  = "string"
	argTypeInteger = "integer"
	argTypeDouble  = "double"
	argTypeKey     = "key"
	argTypePattern = "pattern"
	argTypeTime    = "unix-time"
	argTypeToken   = "pure-token"
	argTypeOneOf   = "oneof"
	argTypeBlock   = "block"
)

// moduleArg is one entry of a command's argument table, the fields of
// RedisModuleCommandArg (redisCommandArg for a built-in command) that
// COMMAND DOCS shows.
type moduleArg struct {
	// Name is the argument name ("error_rate").
	Name string
	// Type is one of the argType constants.
	Type string
	// DisplayText overrides the name shown in command syntax; empty means
	// the name. oneof and block arguments have none.
	DisplayText string
	// Token is the literal that introduces the argument ("EXPANSION"), or
	// for a pure-token the argument itself.
	Token string
	// EmptyToken reports a token that is the empty string, which Token
	// alone cannot tell from none: MIGRATE's empty-string key selector.
	EmptyToken bool
	// Summary, Since and DeprecatedSince document the argument.
	Summary, Since, DeprecatedSince string
	// KeySpec is the index into the command's key specs of a key argument,
	// as the module declares it: 0 for the key arguments argKey makes, 1
	// for TDIGEST.MERGE's sources.
	KeySpec int
	// HasKeySpec reports KeySpec for an argument that is not a key: SORT's
	// BY and GET patterns name keys through key spec 1.
	HasKeySpec bool
	// Optional, Multiple and MultipleToken are the "flags" of the argument:
	// it may be left out, it may repeat, and its token repeats with it.
	Optional, Multiple, MultipleToken bool
	// Args are the sub-arguments of a oneof or block.
	Args []moduleArg
}

// argKey is a key argument, bound to key spec 0.
func argKey(name string) moduleArg { return moduleArg{Name: name, Type: argTypeKey} }

// argString is a string argument.
func argString(name string) moduleArg { return moduleArg{Name: name, Type: argTypeString} }

// argInt is an integer argument.
func argInt(name string) moduleArg { return moduleArg{Name: name, Type: argTypeInteger} }

// argDouble is a double argument.
func argDouble(name string) moduleArg { return moduleArg{Name: name, Type: argTypeDouble} }

// argPattern is a glob pattern argument.
func argPattern(name string) moduleArg { return moduleArg{Name: name, Type: argTypePattern} }

// argTime is a unix timestamp argument.
func argTime(name string) moduleArg { return moduleArg{Name: name, Type: argTypeTime} }

// argToken is a pure token: a literal keyword with no value.
func argToken(name, token string) moduleArg {
	return moduleArg{Name: name, Type: argTypeToken, Token: token}
}

// argOneOf is a choice between its sub-arguments.
func argOneOf(name string, args ...moduleArg) moduleArg {
	return moduleArg{Name: name, Type: argTypeOneOf, Args: args}
}

// argBlock is a group of arguments that appear together, usually behind a
// token (EXPANSION expansion).
func argBlock(name string, args ...moduleArg) moduleArg {
	return moduleArg{Name: name, Type: argTypeBlock, Args: args}
}

// opt marks the argument optional.
func (a moduleArg) opt() moduleArg { a.Optional = true; return a }

// multi marks the argument as repeatable.
func (a moduleArg) multi() moduleArg { a.Multiple = true; return a }

// multiToken marks the argument and its token as repeatable.
func (a moduleArg) multiToken() moduleArg { a.Multiple, a.MultipleToken = true, true; return a }

// tok sets the token that introduces the argument.
func (a moduleArg) tok(token string) moduleArg { a.Token = token; return a }

// since records the version that added the argument.
func (a moduleArg) since(v string) moduleArg { a.Since = v; return a }

// doc sets the argument's summary.
func (a moduleArg) doc(summary string) moduleArg { a.Summary = summary; return a }

// keySpec binds a key argument to the command's key spec i.
func (a moduleArg) keySpec(i int) moduleArg { a.KeySpec = i; return a }

// display sets the text shown for the argument in command syntax.
func (a moduleArg) display(text string) moduleArg { a.DisplayText = text; return a }

// validModuleArgTypes is the set of Type values.
var validModuleArgTypes = map[string]bool{
	argTypeString: true, argTypeInteger: true, argTypeDouble: true, argTypeKey: true,
	argTypePattern: true, argTypeTime: true, argTypeToken: true, argTypeOneOf: true, argTypeBlock: true,
}

// validateModuleArgs panics when args break the rules Redis's
// moduleValidateCommandArgs enforces: a name and a known type, subarguments
// exactly for oneof and block, a token for a pure-token. These are
// programming errors that must fail at startup.
func validateModuleArgs(cmd string, args []moduleArg) {
	for _, a := range args {
		switch {
		case a.Name == "":
			panic("server: module command " + cmd + " has an argument without a name")
		case !validModuleArgTypes[a.Type]:
			panic("server: module command " + cmd + " argument " + a.Name + " has unknown type " + a.Type)
		case a.Type == argTypeToken && a.Token == "":
			panic("server: module command " + cmd + " pure-token " + a.Name + " has no token")
		case (a.Type == argTypeOneOf || a.Type == argTypeBlock) != (len(a.Args) > 0):
			panic("server: module command " + cmd + " argument " + a.Name + ": only oneof and block take sub-arguments, and they need some")
		case a.KeySpec < 0 || (a.KeySpec != 0 && a.Type != argTypeKey):
			panic("server: module command " + cmd + " argument " + a.Name + " has a bad key spec index")
		}
		validateModuleArgs(cmd, a.Args)
	}
}

// writeArgs writes args as the "arguments" value of COMMAND DOCS, with the
// field order and presence rules of addReplyCommandArgList: name, type,
// display_text (not for oneof and block), key_spec_index (keys and
// HasKeySpec), token, summary, since, deprecated_since, flags, arguments.
func writeArgs(w *resp.Writer, args []moduleArg) {
	w.WriteArrayLen(len(args))
	for i := range args {
		a := &args[i]
		hasDisplay := a.Type != argTypeOneOf && a.Type != argTypeBlock
		hasKeySpec := a.Type == argTypeKey || a.HasKeySpec
		hasToken := a.Token != "" || a.EmptyToken
		flags := 0
		for _, f := range [...]bool{a.Optional, a.Multiple, a.MultipleToken} {
			if f {
				flags++
			}
		}
		n := 2
		for _, present := range [...]bool{hasDisplay, hasKeySpec, hasToken, a.Summary != "",
			a.Since != "", a.DeprecatedSince != "", flags > 0, !hasDisplay} {
			if present {
				n++
			}
		}
		w.WriteMapLen(n)
		w.WriteBulkString("name")
		w.WriteBulkString(a.Name)
		w.WriteBulkString("type")
		w.WriteBulkString(a.Type)
		if hasDisplay {
			w.WriteBulkString("display_text")
			w.WriteBulkString(cmpOr(a.DisplayText, a.Name))
		}
		if hasKeySpec {
			w.WriteBulkString("key_spec_index")
			w.WriteInt(int64(a.KeySpec))
		}
		if hasToken {
			w.WriteBulkString("token")
			w.WriteBulkString(a.Token)
		}
		for _, kv := range [...][2]string{{"summary", a.Summary}, {"since", a.Since}, {"deprecated_since", a.DeprecatedSince}} {
			if kv[1] != "" {
				w.WriteBulkString(kv[0])
				w.WriteBulkString(kv[1])
			}
		}
		if flags > 0 {
			w.WriteBulkString("flags")
			w.WriteSetLen(flags)
			if a.Optional {
				w.WriteSimple("optional")
			}
			if a.Multiple {
				w.WriteSimple("multiple")
			}
			if a.MultipleToken {
				w.WriteSimple("multiple_token")
			}
		}
		if !hasDisplay {
			w.WriteBulkString("arguments")
			writeArgs(w, a.Args)
		}
	}
}

// cmpOr returns a unless it is empty, then b.
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
