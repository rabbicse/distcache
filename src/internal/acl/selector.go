package acl

import (
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// Selector flags (Redis's SELECTOR_FLAG_*).
const (
	selRoot uint8 = 1 << iota
	selAllKeys
	selAllCommands
	selAllChannels
)

// KeyPattern is a key glob with the access it grants.
type KeyPattern struct {
	Pattern string
	Perm    uint8 // PermRead, PermWrite or both
}

// String renders the pattern as ACL rules show it: ~pat, %R~pat or %W~pat.
func (p KeyPattern) String() string {
	switch p.Perm {
	case PermRead:
		return "%R~" + p.Pattern
	case PermWrite:
		return "%W~" + p.Pattern
	}
	return "~" + p.Pattern
}

// Selector is one set of command, key and channel permissions. Every user
// has a root selector; ACL SETUSER (...) adds more, and a command is allowed
// when any selector allows it.
type Selector struct {
	flags uint8
	// allowed has a bit per command ID; future is Redis's reserved bit,
	// set by +@all, which lets the selector run commands added later.
	allowed []uint64
	future  bool
	// firstArgs holds, per command ID, the first arguments allowed for an
	// otherwise denied command (+select|0).
	firstArgs map[int][]string
	patterns  []KeyPattern
	channels  []string
	// rules are the command rules in the order given, each "+x" or "-x"
	// (Redis's command_rules), used to describe the selector.
	rules []string
}

// newSelector returns a selector with no permissions; allChannels follows
// acl-pubsub-default.
func newSelector(t *Table, flags uint8, allChannels bool) *Selector {
	if allChannels {
		flags |= selAllChannels
	}
	return &Selector{flags: flags, allowed: make([]uint64, t.words)}
}

// clone returns a deep copy.
func (s *Selector) clone() *Selector {
	c := *s
	c.allowed = append([]uint64(nil), s.allowed...)
	c.patterns = append([]KeyPattern(nil), s.patterns...)
	c.channels = append([]string(nil), s.channels...)
	c.rules = append([]string(nil), s.rules...)
	if s.firstArgs != nil {
		c.firstArgs = make(map[int][]string, len(s.firstArgs))
		for k, v := range s.firstArgs {
			c.firstArgs[k] = append([]string(nil), v...)
		}
	}
	return &c
}

func (s *Selector) bit(id int) bool {
	w := id >> 6
	return w < len(s.allowed) && s.allowed[w]&(1<<(id&63)) != 0
}

// setBit sets or clears a command's bit. Clearing one drops the
// allcommands flag, since the bitmap no longer holds every command.
func (s *Selector) setBit(id int, v bool) {
	w := id >> 6
	if w >= len(s.allowed) {
		return
	}
	if v {
		s.allowed[w] |= 1 << (id & 63)
	} else {
		s.allowed[w] &^= 1 << (id & 63)
		s.flags &^= selAllCommands
	}
}

// changePerm allows or denies a command and, for a container, all its
// subcommands (ACLChangeSelectorPerm).
func (s *Selector) changePerm(c *Command, allow bool) {
	s.setBit(c.ID, allow)
	delete(s.firstArgs, c.ID)
	for _, sub := range c.Subs {
		s.setBit(sub.ID, allow)
	}
}

// setCategory allows or denies every command and subcommand in a category.
func (s *Selector) setCategory(t *Table, bit uint64, allow bool) {
	for _, c := range t.byID {
		if c.Categories&bit != 0 {
			if c.Parent == nil {
				s.changePerm(c, allow)
			} else {
				s.setBit(c.ID, allow)
				delete(s.firstArgs, c.ID)
			}
		}
	}
}

// updateRules records a command rule: it removes earlier rules for the same
// command (and, for a whole command, its subcommands) and appends the new
// one, as ACLUpdateCommandRules does.
func (s *Selector) updateRules(rule string, allow bool) {
	rule = strings.ToLower(rule)
	out := s.rules[:0]
	for _, r := range s.rules {
		name := r[1:]
		if name == rule || (strings.HasPrefix(name, rule) && name[len(rule)] == '|') {
			continue
		}
		out = append(out, r)
	}
	s.rules = out
	if allow {
		s.rules = append(s.rules, "+"+rule)
	} else {
		s.rules = append(s.rules, "-"+rule)
	}
}

// addFirstArg allows a first argument of an otherwise denied command.
func (s *Selector) addFirstArg(id int, arg string) {
	for _, a := range s.firstArgs[id] {
		if strings.EqualFold(a, arg) {
			return
		}
	}
	if s.firstArgs == nil {
		s.firstArgs = map[int][]string{}
	}
	s.firstArgs[id] = append(s.firstArgs[id], arg)
}

// apply runs one selector rule (ACLSetSelector).
func (s *Selector) apply(t *Table, op string) error {
	if op == "" {
		return ErrSyntax
	}
	switch {
	case strings.EqualFold(op, "allkeys") || op == "~*":
		s.flags |= selAllKeys
		s.patterns = nil
	case strings.EqualFold(op, "resetkeys"):
		s.flags &^= selAllKeys
		s.patterns = nil
	case strings.EqualFold(op, "allchannels") || op == "&*":
		s.flags |= selAllChannels
		s.channels = nil
	case strings.EqualFold(op, "resetchannels"):
		s.flags &^= selAllChannels
		s.channels = nil
	case strings.EqualFold(op, "allcommands") || strings.EqualFold(op, "+@all"):
		for i := range s.allowed {
			s.allowed[i] = ^uint64(0)
		}
		s.future = true
		s.flags |= selAllCommands
		s.rules = nil
		s.firstArgs = nil
	case strings.EqualFold(op, "nocommands") || strings.EqualFold(op, "-@all"):
		clear(s.allowed)
		s.future = false
		s.flags &^= selAllCommands
		s.rules = nil
		s.firstArgs = nil
	case op[0] == '~' || op[0] == '%':
		return s.addKeyPattern(op)
	case op[0] == '&':
		if s.flags&selAllChannels != 0 {
			return ErrPatternAfterAllChannels
		}
		if HasSpaces(op[1:]) {
			return ErrSyntax
		}
		pat := op[1:]
		for _, c := range s.channels {
			if c == pat {
				s.flags &^= selAllChannels
				return nil
			}
		}
		s.channels = append(s.channels, pat)
		s.flags &^= selAllChannels
	case op[0] == '+' && (len(op) < 2 || op[1] != '@'):
		return s.allowCommand(t, op[1:])
	case op[0] == '-' && (len(op) < 2 || op[1] != '@'):
		c := t.lookupFull(op[1:])
		if c == nil {
			return ErrUnknownCommand
		}
		s.changePerm(c, false)
		s.updateRules(c.FullName, false)
	case op[0] == '+' || op[0] == '-':
		bit := CategoryByName(op[2:])
		if bit == 0 {
			return ErrUnknownCommand
		}
		s.updateRules(op[1:], op[0] == '+')
		s.setCategory(t, bit, op[0] == '+')
	default:
		return ErrSyntax
	}
	return nil
}

// addKeyPattern handles ~pattern, %R~pattern, %W~pattern and %RW~pattern.
func (s *Selector) addKeyPattern(op string) error {
	if s.flags&selAllKeys != 0 {
		return ErrPatternAfterAllKeys
	}
	var perm uint8
	off := 1
	if op[0] == '%' {
		ok := true
		for ; off < len(op); off++ {
			switch {
			case (op[off] == 'R' || op[off] == 'r') && perm&PermRead == 0:
				perm |= PermRead
				continue
			case (op[off] == 'W' || op[off] == 'w') && perm&PermWrite == 0:
				perm |= PermWrite
				continue
			case op[off] == '~':
				off++
			default:
				ok = false
			}
			break
		}
		if perm == 0 || !ok {
			return ErrSyntax
		}
	} else {
		perm = PermAll
	}
	pat := op[off:]
	if HasSpaces(pat) {
		return ErrSyntax
	}
	for i := range s.patterns {
		if s.patterns[i].Pattern == pat {
			s.patterns[i].Perm |= perm
			s.flags &^= selAllKeys
			return nil
		}
	}
	s.patterns = append(s.patterns, KeyPattern{Pattern: pat, Perm: perm})
	s.flags &^= selAllKeys
	return nil
}

// allowCommand handles +cmd, +cmd|sub and +cmd|first-arg.
func (s *Selector) allowCommand(t *Table, name string) error {
	i := strings.LastIndexByte(name, '|')
	if i < 0 {
		c := t.lookupFull(name)
		if c == nil {
			return ErrUnknownCommand
		}
		s.changePerm(c, true)
		s.updateRules(c.FullName, true)
		return nil
	}
	base, sub := name[:i], name[i+1:]
	c := t.lookupFull(base)
	if c == nil {
		return ErrUnknownCommand
	}
	if c.Parent != nil {
		return ErrFirstArgOfSub
	}
	if sub == "" {
		return ErrSyntax
	}
	if c.Subs != nil {
		sc := t.lookupFull(name)
		if sc == nil {
			return ErrUnknownCommand
		}
		s.changePerm(sc, true)
	} else {
		s.addFirstArg(c.ID, sub)
	}
	s.updateRules(name, true)
	return nil
}

// newSelectorFromOps builds a selector from "(op op ...)". The ops inside are
// split like a config line, as Redis's sdssplitargs does; unbalanced quotes
// leave no ops, so the selector is empty.
func newSelectorFromOps(t *Table, set string, allChannels bool) (*Selector, error) {
	s := newSelector(t, 0, allChannels)
	ops, ok := resp.SplitArgs(set[1 : len(set)-1])
	if !ok {
		ops = nil
	}
	for _, op := range ops {
		if err := s.apply(t, op); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// describeCommands renders the command rules: +@all or -@all, then the
// rules recorded since (ACLDescribeSelectorCommandRules).
func (s *Selector) describeCommands() string {
	base := "-@all"
	if s.future {
		base = "+@all"
	}
	if len(s.rules) == 0 {
		return base
	}
	return base + " " + strings.Join(s.rules, " ")
}

// describeKeys renders the key patterns as ACL GETUSER shows them.
func (s *Selector) describeKeys() string {
	if s.flags&selAllKeys != 0 {
		return "~*"
	}
	parts := make([]string, len(s.patterns))
	for i, p := range s.patterns {
		parts[i] = p.String()
	}
	return strings.Join(parts, " ")
}

// describeChannels renders the channel patterns as ACL GETUSER shows them.
func (s *Selector) describeChannels() string {
	if s.flags&selAllChannels != 0 {
		return "&*"
	}
	parts := make([]string, len(s.channels))
	for i, c := range s.channels {
		parts[i] = "&" + c
	}
	return strings.Join(parts, " ")
}

// describe renders the selector as ACL LIST shows it (ACLDescribeSelector).
func (s *Selector) describe() string {
	var b strings.Builder
	if s.flags&selAllKeys != 0 {
		b.WriteString("~* ")
	} else {
		for _, p := range s.patterns {
			b.WriteString(p.String())
			b.WriteByte(' ')
		}
	}
	if s.flags&selAllChannels != 0 {
		b.WriteString("&* ")
	} else {
		b.WriteString("resetchannels ")
		for _, c := range s.channels {
			b.WriteString("&" + c + " ")
		}
	}
	b.WriteString(s.describeCommands())
	return b.String()
}
