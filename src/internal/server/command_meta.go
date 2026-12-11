// What COMMAND INFO and COMMAND DOCS report from Redis 8.4's command table:
// key specs, tips, the entries of container commands' subcommands, and the
// documentation fields. The data not derived from the server's own command
// table is generated into command_meta_gen.go by src/cmd/gencommandmeta.
package server

import (
	"math"
	"slices"
	"strings"

	"github.com/rabbicse/distcache/src/internal/acl"
)

// commandMeta is Redis 8.4's description of one command or subcommand beyond
// arity, ACL categories and key specs (those come from the ACL catalog).
type commandMeta struct {
	// Flags are the COMMAND INFO flags of a subcommand or container, in
	// Redis's order, without movablekeys (see legacyKeyRange).
	Flags []string
	// Tips are the command tips, such as request_policy:all_shards.
	Tips []string
	// KeySpecNotes holds each key spec's note, "" for none.
	KeySpecNotes []string

	Summary, Since, Group, Complexity string
	DocFlags                          []string
	DeprecatedSince, ReplacedBy       string
	// History lists (since, changes) pairs.
	History [][2]string
	// Subs describes the subcommands of a container command by name.
	Subs map[string]*commandMeta
}

// keySpecFlagNames are the key spec flags in the order COMMAND INFO lists
// them (addReplyFlagsForKeyArgs).
var keySpecFlagNames = []struct {
	flag uint16
	name string
}{
	{acl.KeyRO, "RO"}, {acl.KeyRW, "RW"}, {acl.KeyOW, "OW"}, {acl.KeyRM, "RM"},
	{acl.KeyAccess, "access"}, {acl.KeyUpdate, "update"}, {acl.KeyInsert, "insert"},
	{acl.KeyDelete, "delete"}, {acl.KeyNotKey, "not_key"}, {acl.KeyIncomplete, "incomplete"},
	{acl.KeyVariableFlags, "variable_flags"},
}

// keyFlagNames returns the names of the flags set in flags.
func keyFlagNames(flags uint16) []string {
	var names []string
	for _, f := range keySpecFlagNames {
		if flags&f.flag != 0 {
			names = append(names, f.name)
		}
	}
	return names
}

// writeKeySpecs replies with a command's key specs as Redis's
// addReplyCommandKeySpecs does; notes[i] is spec i's note, if any.
func (c *Ctx) writeKeySpecs(specs []acl.KeySpec, notes []string) {
	w := c.W
	w.WriteSetLen(len(specs))
	for i, ks := range specs {
		note := ""
		if i < len(notes) {
			note = notes[i]
		}
		if note != "" {
			w.WriteMapLen(4)
			w.WriteBulkString("notes")
			w.WriteBulkString(note)
		} else {
			w.WriteMapLen(3)
		}
		w.WriteBulkString("flags")
		names := keyFlagNames(ks.Flags)
		w.WriteSetLen(len(names))
		for _, n := range names {
			w.WriteSimple(n)
		}

		w.WriteBulkString("begin_search")
		w.WriteMapLen(2)
		w.WriteBulkString("type")
		switch {
		case ks.BeginUnknown:
			w.WriteBulkString("unknown")
			w.WriteBulkString("spec")
			w.WriteMapLen(0)
		case ks.BeginKeyword != "":
			w.WriteBulkString("keyword")
			w.WriteBulkString("spec")
			w.WriteMapLen(2)
			w.WriteBulkString("keyword")
			w.WriteBulkString(ks.BeginKeyword)
			w.WriteBulkString("startfrom")
			w.WriteInt(int64(ks.KeywordFrom))
		default:
			w.WriteBulkString("index")
			w.WriteBulkString("spec")
			w.WriteMapLen(1)
			w.WriteBulkString("index")
			w.WriteInt(int64(ks.BeginIndex))
		}

		w.WriteBulkString("find_keys")
		w.WriteMapLen(2)
		w.WriteBulkString("type")
		switch ks.Find {
		case acl.FindRange:
			w.WriteBulkString("range")
			w.WriteBulkString("spec")
			w.WriteMapLen(3)
			w.WriteBulkString("lastkey")
			w.WriteInt(int64(ks.LastKey))
			w.WriteBulkString("keystep")
			w.WriteInt(int64(ks.KeyStep))
			w.WriteBulkString("limit")
			w.WriteInt(int64(ks.Limit))
		case acl.FindKeyNum:
			w.WriteBulkString("keynum")
			w.WriteBulkString("spec")
			w.WriteMapLen(3)
			w.WriteBulkString("keynumidx")
			w.WriteInt(int64(ks.KeyNumIdx))
			w.WriteBulkString("firstkey")
			w.WriteInt(int64(ks.FirstKey))
			w.WriteBulkString("keystep")
			w.WriteInt(int64(ks.KeyStep))
		default:
			w.WriteBulkString("unknown")
			w.WriteBulkString("spec")
			w.WriteMapLen(0)
		}
	}
}

// legacyKeyRange derives the first key, last key and step COMMAND INFO shows
// from key specs, and whether the keys are movable, as Redis's
// populateCommandLegacyRangeSpec does.
func legacyKeyRange(specs []acl.KeySpec) (first, last, step int, movable bool) {
	if len(specs) == 0 {
		return 0, 0, 0, false
	}
	isRange := func(ks *acl.KeySpec) bool {
		return !ks.BeginUnknown && ks.BeginKeyword == "" && ks.Find == acl.FindRange
	}
	absLast := func(ks *acl.KeySpec) int {
		if ks.LastKey >= 0 {
			return ks.LastKey + ks.BeginIndex
		}
		return ks.LastKey
	}
	if len(specs) == 1 && isRange(&specs[0]) {
		ks := &specs[0]
		return ks.BeginIndex, absLast(ks), ks.KeyStep, ks.Flags&acl.KeyIncomplete != 0
	}
	firstKey, lastKey, prevLast := math.MaxInt, 0, 0
	for i := range specs {
		ks := &specs[i]
		if !isRange(ks) || ks.KeyStep != 1 || (prevLast != 0 && prevLast != ks.BeginIndex-1) {
			movable = true
			continue
		}
		if ks.Flags&acl.KeyIncomplete != 0 {
			movable = true
		}
		firstKey = min(firstKey, ks.BeginIndex)
		// Redis compares the last keys as unsigned, so a negative one
		// (counted from the end) wins over any index.
		if l := absLast(ks); uint32(l) > uint32(lastKey) {
			lastKey = l
		}
		prevLast = lastKey
	}
	if firstKey == math.MaxInt {
		return 0, 0, 0, true
	}
	return firstKey, lastKey, 1, movable
}

// withMovableKeys returns flags with "movablekeys" in the place Redis lists
// it, after no_multi and before allow_busy.
func withMovableKeys(flags []string) []string {
	out := slices.Clone(flags)
	if i := slices.Index(out, "allow_busy"); i >= 0 {
		return slices.Insert(out, i, "movablekeys")
	}
	return append(out, "movablekeys")
}

// writeInfoEntry replies with one COMMAND INFO entry.
func (c *Ctx) writeInfoEntry(name string, arity int, flags []string, first, last, step int, cats uint64,
	tips []string, specs []acl.KeySpec, notes []string, subs func()) {
	w := c.W
	w.WriteArrayLen(10)
	w.WriteBulkString(name)
	w.WriteInt(int64(arity))
	w.WriteSetLen(len(flags))
	for _, f := range flags {
		w.WriteSimple(f)
	}
	w.WriteInt(int64(first))
	w.WriteInt(int64(last))
	w.WriteInt(int64(step))
	names := acl.CategoryNames(cats)
	w.WriteSetLen(len(names))
	for _, n := range names {
		w.WriteSimple(n)
	}
	w.WriteSetLen(len(tips))
	for _, t := range tips {
		w.WriteBulkString(t)
	}
	c.writeKeySpecs(specs, notes)
	subs()
}

// writeCommandInfo replies with cmd's COMMAND INFO entry, subcommands
// included.
func (c *Ctx) writeCommandInfo(cmd *Command) {
	var meta *commandMeta
	if cmd.Module == "" {
		meta = redisCommandMeta[cmd.Name]
	}
	var specs []acl.KeySpec
	if cmd.Module == "" {
		// Module commands keep the empty key specs they have always shown.
		specs = cmd.acl.KeySpecs()
	}
	first, last, step := cmd.First, cmd.Last, cmd.Step
	var flags, tips, notes []string
	if meta != nil {
		// A Redis command is described as Redis 8.4 does: its flags (those
		// shown, not the server's internal ones), and the first, last and
		// step columns and movablekeys flag derived from its key specs.
		var movable bool
		first, last, step, movable = legacyKeyRange(specs)
		flags, tips, notes = meta.Flags, meta.Tips, meta.KeySpecNotes
		if movable {
			flags = withMovableKeys(flags)
		}
	} else {
		for _, f := range flagWire {
			if cmd.Has(f.f) {
				flags = append(flags, f.name)
			}
		}
		if (cmd.Has(FlagLockAll) && cmd.Group == "scripting") || cmd.Keys != nil {
			flags = append(flags, "movablekeys")
		}
	}
	c.writeInfoEntry(cmd.Name, cmd.Arity, flags, first, last, step, cmd.acl.Categories,
		tips, specs, notes, func() {
			if len(cmd.Subs) == 0 {
				c.W.WriteSetLen(0) // Redis: a set when there are no subcommands
			} else {
				c.W.WriteArrayLen(len(cmd.Subs))
			}
			for _, sub := range cmd.Subs {
				c.writeSubcommandInfo(cmd, sub, meta)
			}
		})
}

// writeSubcommandInfo replies with the COMMAND INFO entry of cmd's
// subcommand sub, from the ACL catalog (arity, categories, key specs) and the
// Redis metadata (flags, tips, notes).
func (c *Ctx) writeSubcommandInfo(cmd *Command, sub string, parent *commandMeta) {
	arity, cats := -2, uint64(0)
	var specs []acl.KeySpec
	if ac := cmd.acl.Subs[sub]; ac != nil {
		arity, cats, specs = ac.Arity, ac.Categories, ac.KeySpecs()
	}
	var sm *commandMeta
	if parent != nil {
		sm = parent.Subs[sub]
	}
	var flags, tips, notes []string
	if sm != nil {
		flags, tips, notes = sm.Flags, sm.Tips, sm.KeySpecNotes
	}
	first, last, step, movable := legacyKeyRange(specs)
	if movable {
		flags = withMovableKeys(flags)
	}
	c.writeInfoEntry(cmd.Name+"|"+sub, arity, flags, first, last, step, cats, tips, specs, notes, func() {
		c.W.WriteSetLen(0)
	})
}

// lookupSubcommand resolves "parent|sub" to the container command and the
// subcommand name, as Redis's lookupCommandBySds does; ok is false for a
// name that is not such a pair or names no subcommand.
func (s *Server) lookupSubcommand(name string) (cmd *Command, sub string, ok bool) {
	parent, sub, found := strings.Cut(strings.ToLower(name), "|")
	if !found || strings.Contains(sub, "|") {
		return nil, "", false
	}
	cmd = s.commands[parent]
	if cmd == nil || !slices.Contains(cmd.Subs, sub) {
		return nil, "", false
	}
	return cmd, sub, true
}

// writeCommandDocs replies with the COMMAND DOCS value for cmd, or for its
// subcommand sub when sub is not empty.
func (c *Ctx) writeCommandDocs(cmd *Command, sub string) {
	var meta *commandMeta
	if cmd.Module == "" {
		meta = redisCommandMeta[cmd.Name]
	}
	if sub != "" {
		if meta != nil {
			meta = meta.Subs[sub]
		}
	}
	w := c.W
	if meta == nil {
		w.WriteMapLen(3)
		w.WriteBulkString("summary")
		w.WriteBulkString("See https://redis.io/commands/" + cmd.Name)
		w.WriteBulkString("since")
		w.WriteBulkString("1.0.0")
		w.WriteBulkString("group")
		w.WriteBulkString(cmd.Group)
		return
	}
	n := 3 // summary, since, group
	if meta.Complexity != "" {
		n++
	}
	if len(meta.DocFlags) > 0 {
		n++
	}
	if meta.DeprecatedSince != "" {
		n++
	}
	if meta.ReplacedBy != "" {
		n++
	}
	if len(meta.History) > 0 {
		n++
	}
	subs := []string(nil)
	if sub == "" && len(cmd.Subs) > 0 {
		subs = cmd.Subs
		n++
	}
	w.WriteMapLen(n)
	w.WriteBulkString("summary")
	w.WriteBulkString(meta.Summary)
	w.WriteBulkString("since")
	w.WriteBulkString(meta.Since)
	w.WriteBulkString("group")
	group := meta.Group
	if sub == "" {
		// The server's own group names ("keyspace", "sortedset") stay for
		// commands: the console and docs generator group by them, and they
		// differ from Redis's ("generic", "sorted-set") for some commands.
		group = cmd.Group
	}
	w.WriteBulkString(group)
	if meta.Complexity != "" {
		w.WriteBulkString("complexity")
		w.WriteBulkString(meta.Complexity)
	}
	if len(meta.DocFlags) > 0 {
		w.WriteBulkString("doc_flags")
		w.WriteSetLen(len(meta.DocFlags))
		for _, f := range meta.DocFlags {
			w.WriteSimple(f)
		}
	}
	if meta.DeprecatedSince != "" {
		w.WriteBulkString("deprecated_since")
		w.WriteBulkString(meta.DeprecatedSince)
	}
	if meta.ReplacedBy != "" {
		w.WriteBulkString("replaced_by")
		w.WriteBulkString(meta.ReplacedBy)
	}
	if len(meta.History) > 0 {
		w.WriteBulkString("history")
		w.WriteSetLen(len(meta.History))
		for _, h := range meta.History {
			w.WriteArrayLen(2)
			w.WriteBulkString(h[0])
			w.WriteBulkString(h[1])
		}
	}
	if subs != nil {
		w.WriteBulkString("subcommands")
		w.WriteMapLen(len(subs))
		for _, s := range subs {
			w.WriteBulkString(cmd.Name + "|" + s)
			c.writeCommandDocs(cmd, s)
		}
	}
}
