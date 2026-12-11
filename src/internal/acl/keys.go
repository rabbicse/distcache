package acl

import (
	"bytes"
)

// parseCount parses a non-negative decimal count strictly, as Redis's
// string2ll followed by a sign check: no sign, spaces or leading zeros.
func parseCount(b []byte) (int, bool) {
	if len(b) == 0 || len(b) > 18 || (len(b) > 1 && b[0] == '0') {
		return 0, false
	}
	n := 0
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		n = n*10 + int(ch-'0')
	}
	return n, true
}

// KeyRef is one key argument of a command: its position in the arguments
// and the key spec flags saying how the command accesses it.
type KeyRef struct {
	Pos   int
	Flags uint16
}

// Keys appends the key arguments of args to buf, as Redis's
// getKeysFromCommandWithSpecs does for an ACL check: from the key specs when
// they are complete and their flags fixed, else from the command's getkeys
// procedure (SET, BITFIELD, SORT ...), else from the fallback positions,
// the keys the dispatcher locks, which only happens when the command is
// about to fail on a syntax error.
//
// DistCache is stricter than Redis in two ways, so that no key the handler
// touches escapes the check. Fallback positions always carry the flags the
// table's caller gave (Def.SpecErrorFlags), where Redis checks no key at all
// without a getkeys procedure (PFMERGE key alone) and flags none with a
// generic one. And for a command whose keys move (Def.MovableKeys), every
// fallback position the specs did not name is added
// too, needing write access for a write command and read access otherwise:
// GEORADIUS stores into its last STORE, while its key spec names the first.
// Keys runs only for users with restricted keys, never for the default user.
func (c *Command) Keys(args [][]byte, buf []KeyRef) []KeyRef {
	start := len(buf)
	buf = c.specKeys(args, buf)
	if c.checkLocked && c.fallback != nil {
		cover := uint16(KeyAccess)
		if c.specErrorFlags&KeyUpdate != 0 {
			cover = KeyUpdate
		}
	next:
		for _, p := range c.fallback(args) {
			if p >= len(args) {
				continue
			}
			for _, k := range buf[start:] {
				if k.Pos == p {
					continue next
				}
			}
			buf = append(buf, KeyRef{Pos: p, Flags: cover})
		}
	}
	return buf
}

// KeyFlags returns the key spec flags of each key argument of args, by
// position, as COMMAND GETKEYSANDFLAGS reports them. Unlike Keys it adds
// nothing for the stricter ACL check.
func (c *Command) KeyFlags(args [][]byte) map[int]uint16 {
	refs := c.specKeys(args, nil)
	flags := make(map[int]uint16, len(refs))
	for _, r := range refs {
		flags[r.Pos] |= r.Flags
	}
	return flags
}

// specKeys is Keys without the check of the locked keys: the key specs, the
// getkeys procedure or the fallback positions.
func (c *Command) specKeys(args [][]byte, buf []KeyRef) []KeyRef {
	varFlags := false
	for _, s := range c.specs {
		if s.Flags&KeyVariableFlags != 0 {
			varFlags = true
		}
	}
	if c.hasSpecKeys() && !varFlags {
		if out, ok := keysFromSpecs(c.specs, args, c.Arity, buf); ok {
			return out
		}
	}
	switch c.getKeys {
	case "set":
		return append(buf, KeyRef{1, setKeyFlags(args)})
	case "delex":
		f := KeyRM | KeyDelete
		for _, a := range args[min(2, len(args)):] {
			if isAny(a, "ifeq", "ifne", "ifdeq", "ifdne") {
				f = KeyRW | KeyDelete
			}
		}
		return append(buf, KeyRef{1, f})
	case "bitfield":
		return append(buf, KeyRef{1, bitfieldKeyFlags(args)})
	case "sort_ro":
		return append(buf, KeyRef{1, KeyRO | KeyAccess})
	case "sort":
		return sortKeys(args, buf)
	case "migrate":
		return migrateKeys(args, buf)
	}
	if c.fallback != nil {
		for _, p := range c.fallback(args) {
			if p < len(args) {
				buf = append(buf, KeyRef{Pos: p, Flags: c.specErrorFlags})
			}
		}
	}
	return buf
}

// hasSpecKeys reports whether some key spec describes real keys.
func (c *Command) hasSpecKeys() bool {
	for _, s := range c.specs {
		if s.Flags&KeyNotKey == 0 {
			return true
		}
	}
	return false
}

// keysFromSpecs is Redis's getKeysUsingKeySpecs without partial results: it
// reports false when a spec cannot be applied (a missing key count, keys out
// of range, an unknown or incomplete spec).
func keysFromSpecs(specs []KeySpec, args [][]byte, arity int, buf []KeyRef) ([]KeyRef, bool) {
	start := len(buf)
	argc := len(args)
	for _, s := range specs {
		if s.Flags&KeyNotKey != 0 {
			continue
		}
		first := 0
		switch {
		case s.BeginUnknown:
			return buf[:start], false
		case s.BeginKeyword != "":
			from, end := s.KeywordFrom, 1
			if from > 0 {
				end = argc - 1
			} else {
				from = argc + from
			}
			for i := from; i != end; {
				if i >= argc || i < 1 {
					break
				}
				if bytes.EqualFold(args[i], []byte(s.BeginKeyword)) {
					first = i + 1
					break
				}
				if from <= end {
					i++
				} else {
					i--
				}
			}
			if first == 0 {
				continue
			}
		default:
			first = s.BeginIndex
		}
		var last, step int
		switch s.Find {
		case FindRange:
			step = s.KeyStep
			switch {
			case s.LastKey >= 0:
				last = first + s.LastKey
			case s.Limit == 0:
				last = argc + s.LastKey
			default:
				last = first + ((argc-first)/s.Limit + s.LastKey)
			}
		case FindKeyNum:
			step = s.KeyStep
			if s.KeyNumIdx >= argc || first+s.KeyNumIdx >= argc {
				return buf[:start], false
			}
			n, ok := parseCount(args[first+s.KeyNumIdx])
			if !ok {
				return buf[:start], false
			}
			first += s.FirstKey
			last = first + (n-1)*max(s.KeyStep, 1)
		default:
			return buf[:start], false
		}
		if last >= argc || last < first || first >= argc {
			return buf[:start], false
		}
		if step <= 0 {
			step = 1
		}
		for i := first; i <= last; i += step {
			if i >= argc || i < first {
				if arity < 0 {
					continue
				}
				break
			}
			buf = append(buf, KeyRef{Pos: i, Flags: s.Flags})
		}
		if s.Flags&KeyIncomplete != 0 {
			return buf[:start], false
		}
	}
	return buf, true
}

// isAny reports whether a equals one of names, ignoring case.
func isAny(a []byte, names ...string) bool {
	for _, n := range names {
		if bytes.EqualFold(a, []byte(n)) {
			return true
		}
	}
	return false
}

// setKeyFlags is Redis's setGetKeys: GET makes the key read, the IF*
// conditions make it read-write, otherwise SET only overwrites it.
func setKeyFlags(args [][]byte) uint16 {
	actual, logical := KeyOW, KeyUpdate
	for _, a := range args[min(3, len(args)):] {
		switch {
		case isAny(a, "get"):
			actual = KeyRW
			logical |= KeyAccess
		case isAny(a, "ifeq", "ifne", "ifdeq", "ifdne"):
			actual = KeyRW
		}
	}
	return actual | logical
}

// bitfieldKeyFlags is Redis's bitfieldGetKeys: read-only when every
// operation is GET (or OVERFLOW).
func bitfieldKeyFlags(args [][]byte) uint16 {
	readonly := true
	for i := 2; i < len(args); i++ {
		rem := len(args) - i - 1
		switch {
		case isAny(args[i], "get") && rem >= 2:
			i += 2
		case isAny(args[i], "set", "incrby") && rem >= 3:
			readonly = false
			i = len(args)
		case isAny(args[i], "overflow") && rem >= 1:
			i++
		default:
			readonly = false
			i = len(args)
		}
	}
	if readonly {
		return KeyRO | KeyAccess
	}
	return KeyRW | KeyAccess | KeyUpdate
}

// sortKeys is Redis's sortGetKeys: the sorted key, and the last STORE
// destination.
func sortKeys(args [][]byte, buf []KeyRef) []KeyRef {
	buf = append(buf, KeyRef{1, KeyRO | KeyAccess})
	store := -1
	for i := 2; i < len(args); i++ {
		switch {
		case isAny(args[i], "limit"):
			i += 2
		case isAny(args[i], "get", "by"):
			i++
		case isAny(args[i], "store") && i+1 < len(args):
			store = i + 1
		}
	}
	if store > 0 {
		buf = append(buf, KeyRef{store, KeyOW | KeyUpdate})
	}
	return buf
}

// migrateKeys is Redis's migrateGetKeys.
func migrateKeys(args [][]byte, buf []KeyRef) []KeyRef {
	first, num := 3, 1
	if len(args) > 6 {
	scan:
		for i := 6; i < len(args); i++ {
			switch {
			case isAny(args[i], "keys"):
				if len(args[3]) > 0 {
					num = 0
				} else {
					first = i + 1
					num = len(args) - first
				}
				break scan
			case isAny(args[i], "auth"):
				i++
			case isAny(args[i], "auth2"):
				i += 2
			}
		}
	}
	for i := 0; i < num && first+i < len(args); i++ {
		buf = append(buf, KeyRef{first + i, KeyRW | KeyAccess | KeyDelete})
	}
	return buf
}

// keyPerms converts key spec flags to the permissions a key pattern must
// grant: ACCESS needs read, INSERT, DELETE and UPDATE need write.
func keyPerms(flags uint16) uint8 {
	var p uint8
	if flags&KeyAccess != 0 {
		p |= PermRead
	}
	if flags&(KeyInsert|KeyDelete|KeyUpdate) != 0 {
		p |= PermWrite
	}
	return p
}
