// Generic console support for module data types (Bloom filters and the other
// types registered in storage's module registry). A module key is shown by
// running the type's info command and listing its property and value pairs,
// and its count comes from the type's count command, so a new module type is
// readable in the console without code here.

package web

import (
	"strconv"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// moduleType returns the registered module type whose TYPE reply is typ, or
// nil for a built-in or unknown type.
func moduleType(typ string) *storage.ModuleType {
	switch typ {
	case "", "none", "string", "hash", "list", "set", "zset", "stream":
		return nil
	}
	return storage.ModuleTypeByName(typ)
}

// moduleView is the key page viewer of a module type: its info command
// reply as property rows.
type moduleView struct {
	// Display names the type for people, such as "Bloom filter".
	Display string
	// Command is the info command that produced Props, empty when the type
	// has none.
	Command string
	Props   []snapPair
}

// moduleProps runs mt's info command on key through exec and returns its
// reply as property and value pairs in reply order. It returns nil when the
// type has no info command.
func moduleProps(exec func(args ...string) (resp.Value, error), mt *storage.ModuleType, key string) ([]snapPair, error) {
	if mt.InfoCommand == "" {
		return nil, nil
	}
	v, err := exec(mt.InfoCommand, key)
	if err != nil {
		return nil, err
	}
	flat := flattenPairs(v.Elems)
	out := make([]snapPair, 0, len(flat)/2)
	for i := 0; i+1 < len(flat) && len(out) < snapMaxElems; i += 2 {
		out = append(out, snapPair{replyScalar(flat[i]), replyScalar(flat[i+1])})
	}
	return out, nil
}

// replyScalar renders one scalar reply element as text: integers and doubles
// in decimal, nulls as "(nil)", strings as they are. A nested aggregate is
// shown as its element count.
func replyScalar(v resp.Value) string {
	switch {
	case v.Null || v.Type == '_':
		return "(nil)"
	case v.Type == ':':
		return strconv.FormatInt(v.Int, 10)
	case v.Type == ',':
		return strconv.FormatFloat(v.Float, 'g', -1, 64)
	case v.Type == '#':
		if v.Int != 0 {
			return "true"
		}
		return "false"
	case v.Type == '*' || v.Type == '%' || v.Type == '~':
		return "(" + strconv.Itoa(len(v.Elems)) + " elements)"
	}
	return showBytes(v.Str)
}
