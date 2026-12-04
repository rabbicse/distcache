// Package edit turns a web-console edit form into the exact Redis commands
// to run and the guard that detects a concurrent change. It is pure: it
// depends only on the standard library and never talks to the server.
package edit

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
)

// Kind names one edit operation. The comment on each constant lists the
// form fields (Change.Args names) the operation reads.
type Kind string

// The edit operations.
const (
	KindStringSet       Kind = "string-set"        // args: value
	KindHashSet         Kind = "hash-set"          // field, value
	KindHashAdd         Kind = "hash-add"          // field, value
	KindHashRenameField Kind = "hash-rename-field" // field, newfield
	KindHashFieldTTL    Kind = "hash-field-ttl"    // field, seconds ("" or "0" = persist)
	KindHashDel         Kind = "hash-del"          // field
	KindListSet         Kind = "list-set"          // index, value
	KindListPush        Kind = "list-push"         // end ("head"|"tail"), value
	KindListDel         Kind = "list-del"          // index
	KindSetAdd          Kind = "set-add"           // member
	KindSetRename       Kind = "set-rename"        // member, newmember
	KindSetDel          Kind = "set-del"           // member
	KindZsetScore       Kind = "zset-score"        // member, score
	KindZsetRename      Kind = "zset-rename"       // member, newmember
	KindZsetAdd         Kind = "zset-add"          // member, score
	KindZsetDel         Kind = "zset-del"          // member
	KindGeoMove         Kind = "geo-move"          // member, lon, lat
	KindGeoAdd          Kind = "geo-add"           // member, lon, lat
	KindStreamAdd       Kind = "stream-add"        // field1..fieldN, value1..valueN (N <= 32)
	KindStreamDel       Kind = "stream-del"        // id
	KindHLLAdd          Kind = "hll-add"           // element
	KindTTLSet          Kind = "ttl-set"           // oldttl, then seconds or at (Unix seconds)
	KindTTLRemove       Kind = "ttl-remove"        // (none)
	KindRename          Kind = "rename"            // newname, replace ("on" or "")
	KindDelete          Kind = "delete"            // oldtype
	KindCreate          Kind = "create"            // type, the first element's args, optional seconds
	KindFlushDB         Kind = "flushdb"           // db, typed ("db<N>"); no key
	KindFlushAll        Kind = "flushall"          // typed ("all"); no key
	KindSlowlogReset    Kind = "slowlog-reset"     // (none); no key
	KindClientKill      Kind = "client-kill"       // id (a client id); no key
	KindConfigSet       Kind = "config-set"        // name, value; no key
	KindConfigRewrite   Kind = "config-rewrite"    // (none); no key
)

// GuardMode selects how a Guard's Read reply is checked.
type GuardMode int

// The guard modes.
const (
	GuardNone     GuardMode = iota // no check
	GuardSum                       // sha256 hex of the Read reply's bytes must equal Sum
	GuardAbsent                    // Read reply must be nil / 0 / empty
	GuardExists                    // Read reply must be non-nil, non-zero, non-empty
	GuardTTLState                  // Read is PTTL; Sum is "persistent" (-1) or "expiring" (>=0)
	GuardType                      // Read is TYPE; Sum is the expected type name
)

// Guard is a read-only command and the condition its reply must meet for the
// edit to still apply to what the user saw.
type Guard struct {
	Mode GuardMode
	Read []string
	Sum  string
}

// Change is one edit as submitted by a form.
type Change struct {
	Kind  Kind
	Key   string
	Args  map[string]string // form fields named as in the Kind comments
	Old   string            // sha256 hex of the old element, from the form ("oldsum")
	Nonce string            // random, filled by the web layer (list-del marker)
}

// Plan is what Build produces: the commands to run in order inside one
// WATCH/MULTI, and the guard checked first.
//
// KindHashRenameField cannot know the field's value, so its first command
// carries the placeholder "<value>" as the HSET value; KindZsetRename likewise
// carries it as the ZADD score. The caller replaces it with the reply of the
// guard read before running the commands.
type Plan struct {
	Kind           Kind
	Key            string
	Commands       [][]string
	Guard          Guard
	RemovesElement bool // a remove that may empty the key
	// Absent, when set, is a second read checked after the guard: its reply
	// must be empty (nil, 0 or false). A field or member rename uses it so
	// the new name never overwrites an element that already exists.
	Absent []string
	// WholeType is the key type of a KindReplace plan.
	WholeType string
}

// ErrInvalid is wrapped by every error Build returns for bad input.
var ErrInvalid = errors.New("edit: invalid change")

// valuePlaceholder stands in for the unknown value in a hash field rename.
const valuePlaceholder = "<value>"

// listDeletedPrefix starts the marker LSET writes before LREM removes it.
const listDeletedPrefix = "\x00distcache-web-deleted:"

// Sum returns the lower-case sha256 hex digest of b.
func Sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Build validates c and returns the plan for it. Arguments are placed in the
// commands verbatim; integers are parsed and re-formatted.
func Build(c Change) (Plan, error) {
	if c.Key == "" && !keyless[c.Kind] {
		return Plan{}, invalid("empty key name")
	}
	build, ok := builders[c.Kind]
	if !ok {
		return Plan{}, invalid("unknown kind %q", string(c.Kind))
	}
	p, err := build(c)
	if err != nil {
		return Plan{}, err
	}
	p.Kind, p.Key = c.Kind, c.Key
	return p, nil
}

// keyless are the kinds that act on a database or the server, not a key.
var keyless = map[Kind]bool{KindFlushDB: true, KindFlushAll: true,
	KindSlowlogReset: true, KindClientKill: true, KindConfigSet: true, KindConfigRewrite: true}

// builders maps each Kind to the function that plans it.
var builders = map[Kind]func(Change) (Plan, error){
	KindStringSet:       buildStringSet,
	KindHashSet:         buildHashSet,
	KindHashAdd:         buildHashAdd,
	KindHashRenameField: buildHashRenameField,
	KindHashFieldTTL:    buildHashFieldTTL,
	KindHashDel:         buildHashDel,
	KindListSet:         buildListSet,
	KindListPush:        buildListPush,
	KindListDel:         buildListDel,
	KindSetAdd:          buildSetAdd,
	KindSetRename:       buildSetRename,
	KindSetDel:          buildSetDel,
	KindZsetScore:       buildZsetScore,
	KindZsetRename:      buildZsetRename,
	KindZsetAdd:         buildZsetAdd,
	KindZsetDel:         buildZsetDel,
	KindGeoMove:         buildGeoMove,
	KindGeoAdd:          buildGeoAdd,
	KindStreamAdd:       buildStreamAdd,
	KindStreamDel:       buildStreamDel,
	KindHLLAdd:          buildHLLAdd,
	KindTTLSet:          buildTTLSet,
	KindTTLRemove:       buildTTLRemove,
	KindRename:          buildRename,
	KindDelete:          buildDelete,
	KindCreate:          buildCreate,
	KindFlushDB:         buildFlushDB,
	KindFlushAll:        buildFlushAll,
	KindReplace:         buildReplace,
	KindSlowlogReset:    buildSlowlogReset,
	KindClientKill:      buildClientKill,
	KindConfigSet:       buildConfigSet,
	KindConfigRewrite:   buildConfigRewrite,
}

// invalid returns an ErrInvalid wrapped with a formatted reason.
func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// name returns the non-empty argument called field.
func name(c Change, field string) (string, error) {
	v := c.Args[field]
	if v == "" {
		return "", invalid("%s is required", field)
	}
	return v, nil
}

// value returns the argument called field, which may be empty but must be present.
func value(c Change, field string) (string, error) {
	v, ok := c.Args[field]
	if !ok {
		return "", invalid("%s is required", field)
	}
	return v, nil
}

// integer returns the argument called field parsed and re-formatted as a
// decimal integer.
func integer(c Change, field string) (string, error) {
	v, err := name(c, field)
	if err != nil {
		return "", err
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return "", invalid("%s must be an integer", field)
	}
	return strconv.FormatInt(n, 10), nil
}

// oldSum returns c.Old, which a sum guard cannot work without.
func oldSum(c Change) (string, error) {
	if c.Old == "" {
		return "", invalid("old checksum is required")
	}
	return c.Old, nil
}
