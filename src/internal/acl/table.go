package acl

import (
	"sort"
	"strings"
)

// Key spec flags (Redis's CMD_KEY_*).
const (
	KeyRO uint16 = 1 << iota
	KeyRW
	KeyOW
	KeyRM
	KeyAccess
	KeyUpdate
	KeyInsert
	KeyDelete
	KeyNotKey
	KeyIncomplete
	KeyVariableFlags
)

// How a key spec finds the keys after its begin-search step.
const (
	FindUnknown = iota
	FindRange
	FindKeyNum
)

// KeySpec is a Redis 8.4 key specification: where the keys of a command
// start (an index, or the argument after a keyword) and how many follow (a
// range, or a count read from an argument), with the access flags of those
// keys.
type KeySpec struct {
	Flags uint16
	// BeginIndex is the first key's position for an index search.
	BeginIndex int
	// BeginKeyword, when set, makes the search look for this keyword from
	// KeywordFrom (negative counts from the end) and start after it.
	BeginKeyword string
	KeywordFrom  int
	// BeginUnknown marks a spec whose keys cannot be found from it.
	BeginUnknown bool
	Find         int
	// Range search: last key relative to the first (negative counts from
	// the end), step, and limit (divides the remaining arguments).
	LastKey, KeyStep, Limit int
	// KeyNum search: index of the key count relative to the first key,
	// offset of the first key from there.
	KeyNumIdx, FirstKey int
}

// CatalogEntry describes one Redis 8.4 command or subcommand for ACL
// purposes; the generated redisCatalog holds them all.
type CatalogEntry struct {
	Arity      int
	Categories uint64
	NoAuth     bool
	KeySpecs   []KeySpec
	// GetKeys names Redis's getkeys procedure: "set", "bitfield", "sort",
	// "sort_ro", "delex" and "migrate" give flags; "generic" ones only
	// positions.
	GetKeys     string
	Subcommands map[string]*CatalogEntry
}

// Catalog returns Redis 8.4's description of a command by lowercase name,
// or nil when Redis has no such command.
func Catalog(name string) *CatalogEntry { return redisCatalog[name] }

// Channel argument kinds (Redis's CMD_CHANNEL_*).
const (
	chanPattern = 1 << iota
	chanPublish
	chanSubscribe
	chanUnsubscribe
)

// channelSpec says which arguments of a pub/sub command are channels.
type channelSpec struct {
	flags int
	start int
	count int // -1: every remaining argument
}

// channelSpecs is Redis's commands_with_channels table.
var channelSpecs = map[string]channelSpec{
	"subscribe":    {chanSubscribe, 1, -1},
	"ssubscribe":   {chanSubscribe, 1, -1},
	"unsubscribe":  {chanUnsubscribe, 1, -1},
	"sunsubscribe": {chanUnsubscribe, 1, -1},
	"psubscribe":   {chanPattern | chanSubscribe, 1, -1},
	"punsubscribe": {chanPattern | chanUnsubscribe, 1, -1},
	"publish":      {chanPublish, 1, 1},
	"spublish":     {chanPublish, 1, 1},
}

// Command is the ACL view of one command or subcommand: its ID in the
// permission bitmaps, its categories and how to find the keys and channels
// it touches.
type Command struct {
	ID         int
	Name       string // lowercase name; for a subcommand, the subcommand alone
	FullName   string // "get", or "config|get" for a subcommand
	Categories uint64
	NoAuth     bool
	Arity      int
	Parent     *Command
	// Subs holds the subcommands of a container command by lowercase name;
	// nil when the command has none.
	Subs     map[string]*Command
	specs    []KeySpec
	getKeys  string
	channels channelSpec
	hasKeys  bool
	// fallback returns key positions when the key specs cannot be applied
	// (a syntax error the command will report), as Redis falls back to its
	// getkeys procedures.
	fallback func(args [][]byte) []int
	// fallbackFlags are the key flags of fallback positions: none for a
	// Redis command (Redis's generic getkeys procedures give none), the
	// caller's choice for a command Redis does not have.
	fallbackFlags uint16
	// specErrorFlags are the key flags of fallback positions for a command
	// without a getkeys procedure whose key specs cannot be applied.
	specErrorFlags uint16
}

// Table is the set of commands users are checked against. It is built once,
// before any user exists, and never changes afterwards.
type Table struct {
	cmds  map[string]*Command
	byID  []*Command
	words int
}

// NewTable returns an empty table.
func NewTable() *Table { return &Table{cmds: map[string]*Command{}} }

// Def is the description of a command that Redis 8.4 does not know, built
// by the caller from its own command table.
type Def struct {
	Arity      int
	Categories uint64
	NoAuth     bool
	KeySpecs   []KeySpec
	// MovableKeys says the keys come only from the fallback positions,
	// which are then checked as needing FallbackFlags.
	MovableKeys   bool
	FallbackFlags uint16
	// SpecErrorFlags are the key flags the fallback positions are checked
	// with when the key specs cannot be applied to the arguments and there
	// is no getkeys procedure. It applies to every command, Redis's
	// included; zero only asks that some key pattern matches.
	SpecErrorFlags uint16
}

// Add registers a top-level command under its original lowercase name and
// returns its ACL view. The Redis 8.4 catalog supplies categories, key specs
// and subcommands; def is used only for a command Redis does not have, but
// for its SpecErrorFlags. fallback, which may be nil, gives key positions
// when the specs fail.
func (t *Table) Add(name string, def Def, fallback func(args [][]byte) []int) *Command {
	name = strings.ToLower(name)
	e := redisCatalog[name]
	var fallbackFlags uint16
	if e == nil {
		e = &CatalogEntry{Arity: def.Arity, Categories: def.Categories, NoAuth: def.NoAuth, KeySpecs: def.KeySpecs}
		if def.MovableKeys {
			e.GetKeys = "generic"
		}
		fallbackFlags = def.FallbackFlags
	}
	c := t.newCommand(name, name, e, nil)
	c.fallback = fallback
	c.fallbackFlags = fallbackFlags
	c.specErrorFlags = def.SpecErrorFlags
	if len(e.Subcommands) > 0 {
		c.Subs = make(map[string]*Command, len(e.Subcommands))
		names := make([]string, 0, len(e.Subcommands))
		for n := range e.Subcommands {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			c.Subs[n] = t.newCommand(n, name+"|"+n, e.Subcommands[n], c)
		}
	}
	t.cmds[name] = c
	t.words = (len(t.byID) + 63) / 64
	return c
}

func (t *Table) newCommand(name, full string, e *CatalogEntry, parent *Command) *Command {
	c := &Command{
		ID: len(t.byID), Name: name, FullName: full, Categories: e.Categories, NoAuth: e.NoAuth,
		Arity: e.Arity, Parent: parent, specs: e.KeySpecs, getKeys: e.GetKeys,
	}
	if parent == nil {
		c.channels = channelSpecs[name]
	}
	c.hasKeys = c.getKeys != ""
	for _, s := range c.specs {
		if s.Flags&KeyNotKey == 0 {
			c.hasKeys = true
		}
	}
	t.byID = append(t.byID, c)
	return c
}

// Lookup returns a top-level command by name (case-insensitive), or nil.
func (t *Table) Lookup(name string) *Command { return t.cmds[strings.ToLower(name)] }

// lookupFull resolves "cmd" or "cmd|sub" strictly, as Redis's
// lookupCommandBySdsLogic: a second part must name a subcommand of a
// container command, and more than two parts never match.
func (t *Table) lookupFull(name string) *Command {
	parts := strings.Split(name, "|")
	if len(parts) > 2 {
		return nil
	}
	base := t.Lookup(parts[0])
	if len(parts) == 1 || base == nil {
		return base
	}
	if base.Subs == nil {
		return nil
	}
	return base.Subs[strings.ToLower(parts[1])]
}

// Resolve returns the command args invoke: the subcommand of a container
// command named by args[1], or cmd itself. It returns nil when args name a
// subcommand the container does not have.
func (c *Command) Resolve(args [][]byte) *Command {
	if c.Subs == nil || len(args) < 2 {
		return c
	}
	var buf [32]byte
	a := args[1]
	if len(a) <= len(buf) {
		b := buf[:len(a)]
		for i, ch := range a {
			if ch >= 'A' && ch <= 'Z' {
				ch += 32
			}
			b[i] = ch
		}
		return c.Subs[string(b)]
	}
	return c.Subs[strings.ToLower(string(a))]
}

// All returns every command and subcommand in ID order.
func (t *Table) All() []*Command { return t.byID }

// HasKeys reports whether the command can name keys (Redis's
// doesCommandHaveKeys).
func (c *Command) HasKeys() bool { return c.hasKeys }

// HasChannels reports whether the command names channels that the given
// check applies to (publish or subscribe, not unsubscribe).
func (c *Command) hasCheckedChannels() bool {
	return c.channels.flags&(chanPublish|chanSubscribe) != 0
}
