// COMMAND DOCS: each command's documentation, argument table included, as
// Redis 8.4's addReplyCommandDocs writes it. The entries of Redis's built-in
// commands are generated into command_docs_gen.go by src/cmd/gencommandmeta
// -docs from the reply of a real redis-server 8.4.8; module commands
// describe themselves (module.go, module_args.go); commands only DistCache
// has get a summary line and a link.

package server

import (
	"bytes"
	"slices"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// commandDoc is Redis 8.4's COMMAND DOCS entry of one built-in command or
// subcommand.
type commandDoc struct {
	// Name is the lowercase name, "parent|sub" for a subcommand.
	Name                              string
	Summary, Since, Group, Complexity string
	// DocFlags are the doc flags, "deprecated" and "syscmd".
	DocFlags                    []string
	DeprecatedSince, ReplacedBy string
	// History lists (since, changes) pairs.
	History [][2]string
	// Args is the argument table.
	Args []moduleArg
	// Subs are the entries of the subcommands the server registers, sorted
	// by name.
	Subs []commandDoc
}

// CommandFamilies returns, by lowercase name, the family of every command
// the server registers: its own grouping ("keyspace", "sortedset",
// "transaction", ...), which the web console's catalogue follows. COMMAND
// DOCS reports Redis's group instead ("generic", "sorted-set", ...), which
// also files some commands elsewhere (FLUSHALL under "server").
func (s *Server) CommandFamilies() map[string]string {
	out := make(map[string]string, len(s.commands))
	for name, cmd := range s.commands {
		out[name] = cmd.Group
	}
	return out
}

// findDoc returns the entry called name in docs, which is sorted by name, or
// nil.
func findDoc(docs []commandDoc, name string) *commandDoc {
	i, ok := slices.BinarySearchFunc(docs, name, func(d commandDoc, n string) int {
		return strings.Compare(d.Name, n)
	})
	if !ok {
		return nil
	}
	return &docs[i]
}

// redisDocs returns Redis's entry for cmd, or for its subcommand sub when sub
// is not empty; nil for a module command or one Redis does not document.
func redisDocs(cmd *Command, sub string) *commandDoc {
	if cmd.Module != "" {
		return nil
	}
	d := findDoc(redisCommandDocs, cmd.Name)
	if d == nil || sub == "" {
		return d
	}
	return findDoc(d.Subs, cmd.Name+"|"+sub)
}

// writeCommandDocs replies with the COMMAND DOCS value of cmd, or of its
// subcommand sub when sub is not empty. A command's value never changes, so
// it is encoded once per protocol and the bytes are kept on the command.
func (c *Ctx) writeCommandDocs(cmd *Command, sub string) {
	if sub != "" {
		writeDocs(c.W, cmd, sub)
		return
	}
	slot := &cmd.docs[0]
	if c.W.Proto >= 3 {
		slot = &cmd.docs[1]
	}
	b := slot.Load()
	if b == nil {
		w := resp.NewWriter(nil, c.W.Proto)
		writeDocs(w, cmd, "")
		enc := bytes.Clone(w.Bytes())
		b = &enc
		// Two first callers may both encode; they store the same bytes.
		slot.Store(b)
	}
	c.W.WriteRaw(*b)
}

// writeDocs writes the COMMAND DOCS value of cmd, or of its subcommand sub
// when sub is not empty.
func writeDocs(w *resp.Writer, cmd *Command, sub string) {
	if cmd.Module != "" && sub == "" {
		writeModuleDocs(w, cmd)
		return
	}
	d := redisDocs(cmd, sub)
	if d == nil {
		w.WriteMapLen(3)
		w.WriteBulkString("summary")
		w.WriteBulkString("See https://redis.io/commands/" + cmd.Name)
		w.WriteBulkString("since")
		w.WriteBulkString("1.0.0")
		w.WriteBulkString("group")
		w.WriteBulkString(cmd.Group)
		return
	}
	var subs []string
	if sub == "" {
		// Only the subcommands the server registers, in its order.
		subs = cmd.Subs
	}
	n := 3 // summary, since, group
	for _, present := range [...]bool{d.Complexity != "", len(d.DocFlags) > 0, d.DeprecatedSince != "",
		d.ReplacedBy != "", len(d.History) > 0, len(d.Args) > 0, len(subs) > 0} {
		if present {
			n++
		}
	}
	w.WriteMapLen(n)
	w.WriteBulkString("summary")
	w.WriteBulkString(d.Summary)
	w.WriteBulkString("since")
	w.WriteBulkString(d.Since)
	w.WriteBulkString("group")
	w.WriteBulkString(d.Group)
	if d.Complexity != "" {
		w.WriteBulkString("complexity")
		w.WriteBulkString(d.Complexity)
	}
	if len(d.DocFlags) > 0 {
		w.WriteBulkString("doc_flags")
		w.WriteSetLen(len(d.DocFlags))
		for _, f := range d.DocFlags {
			w.WriteSimple(f)
		}
	}
	if d.DeprecatedSince != "" {
		w.WriteBulkString("deprecated_since")
		w.WriteBulkString(d.DeprecatedSince)
	}
	if d.ReplacedBy != "" {
		w.WriteBulkString("replaced_by")
		w.WriteBulkString(d.ReplacedBy)
	}
	if len(d.History) > 0 {
		w.WriteBulkString("history")
		w.WriteSetLen(len(d.History))
		for _, h := range d.History {
			w.WriteArrayLen(2)
			w.WriteBulkString(h[0])
			w.WriteBulkString(h[1])
		}
	}
	if len(d.Args) > 0 {
		w.WriteBulkString("arguments")
		writeArgs(w, d.Args)
	}
	if len(subs) > 0 {
		w.WriteBulkString("subcommands")
		w.WriteMapLen(len(subs))
		for _, s := range subs {
			w.WriteBulkString(cmd.Name + "|" + s)
			writeDocs(w, cmd, s)
		}
	}
}
