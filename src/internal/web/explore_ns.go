// Per-session key namespace for the Explore page and the guard that keeps
// explorer commands from touching keys outside it. The Playground reuses the
// placeholder expansion (namespaceArgs) with its own prefix.

package web

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"github.com/rabbicse/distcache/src/internal/server"
)

// errOutsideNamespace is returned when a step would touch a key that is not
// in the session's explorer namespace.
var errOutsideNamespace = errors.New("The explorer only changes its own keys (ex:<tag>:…). Use the Console for other keys.")

// placeholderRE matches a whole-argument $name placeholder.
var placeholderRE = regexp.MustCompile(`^\$[a-z][a-z0-9_]*$`)

// newExploreTag returns 4 random lowercase hex characters.
func newExploreTag() string {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// exploreKey builds the namespaced key for a placeholder name.
func exploreKey(tag, name string) string { return "ex:" + tag + ":" + name }

// exploreArgs replaces every whole-argument $name placeholder with its
// namespaced key, a whole argument $* with the glob ex:<tag>:* that matches
// only explorer keys, and leaves other arguments unchanged.
func exploreArgs(args []string, tag string) []string {
	return namespaceArgs(args, "ex:"+tag+":", placeholderRE)
}

// namespaceArgs replaces every whole argument that re matches (a $name
// placeholder) with prefix+name, a whole argument $* with prefix+"*", and
// leaves other arguments unchanged. The explorer and the playground share it,
// each with its own prefix.
func namespaceArgs(args []string, prefix string, re *regexp.Regexp) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if a == "$*" {
			out[i] = prefix + "*"
		} else if re.MatchString(a) {
			out[i] = prefix + a[1:]
		} else {
			out[i] = a
		}
	}
	return out
}

// checkKeys asks the server which keys args touch and refuses any outside the
// ex:<tag>: namespace. A command without keys returns (nil, nil).
func checkKeys(db *server.Session, args []string, tag string) ([]string, error) {
	v, err := db.Exec(append([]string{"COMMAND", "GETKEYS"}, args...)...)
	if err != nil {
		return nil, err
	}
	if v.Type == '-' || v.Type == '!' {
		msg := strings.TrimPrefix(string(v.Str), "ERR ")
		if msg == "The command has no key arguments" {
			return nil, nil
		}
		return nil, errors.New(msg)
	}
	prefix := "ex:" + tag + ":"
	keys := make([]string, 0, len(v.Elems))
	for _, e := range v.Elems {
		if !strings.HasPrefix(string(e.Str), prefix) {
			return nil, errOutsideNamespace
		}
		keys = append(keys, string(e.Str))
	}
	return keys, nil
}

// lockedStep reports whether the command is a script call, which the explorer
// cannot check key by key.
func lockedStep(name string) bool {
	switch strings.ToUpper(name) {
	case "EVAL", "EVAL_RO", "EVALSHA", "EVALSHA_RO", "FCALL", "FCALL_RO":
		return true
	}
	return false
}
