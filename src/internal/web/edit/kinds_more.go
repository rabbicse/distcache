// This file holds the builders for sorted set, geo, stream and HyperLogLog
// edits and for the key-level operations: TTL, rename, delete and create.

package edit

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

const (
	// maxStreamPairs is the most field/value pairs one XADD form may carry.
	maxStreamPairs = 32
	// maxLat is the latitude limit of the Redis geo index.
	maxLat = 85.05112878
	// maxLon is the longitude limit of the Redis geo index.
	maxLon = 180.0
)

// streamIDRe matches a full stream entry ID.
var streamIDRe = regexp.MustCompile(`^\d+-\d+$`)

// float returns the argument called field after checking that it parses as a
// finite-or-infinite (not NaN) float. The text is passed on verbatim.
func float(c Change, field string) (string, error) {
	v, err := name(c, field)
	if err != nil {
		return "", err
	}
	return checkFloat(field, v)
}

// parseScore parses v by the server's rules for scores and coordinates: Go's
// ParseFloat, but no NaN, no surrounding space and none of the hex-float or
// underscore forms (any of _xXpP) that Go accepts and the server rejects, and
// no string longer than 5000 bytes (the server's parseFloat limit).
// A plan that passed this check cannot fail in the server for a bad number,
// which matters when it runs after a DEL.
func parseScore(v string) (float64, bool) {
	if v == "" || len(v) > 5000 || strings.ContainsAny(v, "_xXpP \t\n\r\x00") {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

// checkFloat validates v as a float named field.
func checkFloat(field, v string) (string, error) {
	if _, ok := parseScore(v); !ok {
		return "", invalid("%s must be a number", field)
	}
	return v, nil
}

// coordinate returns the argument called field as a float within +-limit.
func coordinate(c Change, field string, limit float64) (string, error) {
	v, err := name(c, field)
	if err != nil {
		return "", err
	}
	f, ok := parseScore(v)
	if !ok || math.IsInf(f, 0) {
		return "", invalid("%s must be a number", field)
	}
	if f < -limit || f > limit {
		return "", invalid("%s must be between %g and %g", field, -limit, limit)
	}
	return v, nil
}

// zscoreGuard is the sum guard on a member's score.
func zscoreGuard(c Change, member string) (Guard, error) {
	sum, err := oldSum(c)
	if err != nil {
		return Guard{}, err
	}
	return Guard{GuardSum, []string{"ZSCORE", c.Key, member}, sum}, nil
}

// buildZsetScore plans changing the score of an existing member.
func buildZsetScore(c Change) (Plan, error) {
	m, err := name(c, "member")
	if err != nil {
		return Plan{}, err
	}
	s, err := float(c, "score")
	if err != nil {
		return Plan{}, err
	}
	g, err := zscoreGuard(c, m)
	if err != nil {
		return Plan{}, err
	}
	return Plan{Commands: [][]string{{"ZADD", c.Key, "XX", s, m}}, Guard: g}, nil
}

// buildZsetRename plans moving a member's score to a new name. The score is a
// placeholder the caller fills from the guard read (see Plan).
func buildZsetRename(c Change) (Plan, error) {
	m, err := name(c, "member")
	if err != nil {
		return Plan{}, err
	}
	nm, err := name(c, "newmember")
	if err != nil {
		return Plan{}, err
	}
	if nm == m {
		return Plan{}, invalid("newmember equals member")
	}
	g, err := zscoreGuard(c, m)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"ZREM", c.Key, m}, {"ZADD", c.Key, valuePlaceholder, nm}},
		Guard:    g,
		Absent:   []string{"ZSCORE", c.Key, nm},
	}, nil
}

// buildZsetAdd plans adding a member that must not exist yet.
func buildZsetAdd(c Change) (Plan, error) {
	m, err := name(c, "member")
	if err != nil {
		return Plan{}, err
	}
	s, err := float(c, "score")
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"ZADD", c.Key, "NX", s, m}},
		Guard:    Guard{GuardAbsent, []string{"ZSCORE", c.Key, m}, ""},
	}, nil
}

// buildZsetDel plans removing a member.
func buildZsetDel(c Change) (Plan, error) {
	m, err := name(c, "member")
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands:       [][]string{{"ZREM", c.Key, m}},
		Guard:          Guard{GuardExists, []string{"ZSCORE", c.Key, m}, ""},
		RemovesElement: true,
	}, nil
}

// buildGeoMove plans moving an existing geo member.
func buildGeoMove(c Change) (Plan, error) {
	m, err := name(c, "member")
	if err != nil {
		return Plan{}, err
	}
	lon, err := coordinate(c, "lon", maxLon)
	if err != nil {
		return Plan{}, err
	}
	lat, err := coordinate(c, "lat", maxLat)
	if err != nil {
		return Plan{}, err
	}
	g, err := zscoreGuard(c, m)
	if err != nil {
		return Plan{}, err
	}
	return Plan{Commands: [][]string{{"GEOADD", c.Key, "XX", lon, lat, m}}, Guard: g}, nil
}

// buildGeoAdd plans adding a geo member that must not exist yet.
func buildGeoAdd(c Change) (Plan, error) {
	m, err := name(c, "member")
	if err != nil {
		return Plan{}, err
	}
	lon, err := coordinate(c, "lon", maxLon)
	if err != nil {
		return Plan{}, err
	}
	lat, err := coordinate(c, "lat", maxLat)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"GEOADD", c.Key, "NX", lon, lat, m}},
		Guard:    Guard{GuardAbsent, []string{"ZSCORE", c.Key, m}, ""},
	}, nil
}

// streamPairs collects the field1..N / value1..N form fields into a flat
// field, value list. A pair with an empty field and value is a blank form
// row and is skipped; a value without a field is refused.
func streamPairs(c Change) ([]string, error) {
	var out []string
	for i := 1; i <= maxStreamPairs+1; i++ {
		f, v := c.Args["field"+strconv.Itoa(i)], c.Args["value"+strconv.Itoa(i)]
		switch {
		case f == "" && v == "":
			continue
		case f == "":
			return nil, invalid("field%d is required", i)
		}
		out = append(out, f, v)
	}
	switch n := len(out) / 2; {
	case n == 0:
		return nil, invalid("at least one field is required")
	case n > maxStreamPairs:
		return nil, invalid("at most %d fields", maxStreamPairs)
	}
	return out, nil
}

// buildStreamAdd plans appending an entry with an automatic ID.
func buildStreamAdd(c Change) (Plan, error) {
	pairs, err := streamPairs(c)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{append([]string{"XADD", c.Key, "*"}, pairs...)},
		Guard:    Guard{GuardType, []string{"TYPE", c.Key}, "stream"},
	}, nil
}

// buildStreamDel plans removing one entry by ID.
func buildStreamDel(c Change) (Plan, error) {
	id, err := name(c, "id")
	if err != nil {
		return Plan{}, err
	}
	if !streamIDRe.MatchString(id) {
		return Plan{}, invalid("id must look like 1700000000000-0")
	}
	return Plan{
		Commands: [][]string{{"XDEL", c.Key, id}},
		Guard:    Guard{GuardExists, []string{"XRANGE", c.Key, id, id}, ""},
	}, nil
}

// buildHLLAdd plans adding an element to a HyperLogLog string.
func buildHLLAdd(c Change) (Plan, error) {
	e, err := name(c, "element")
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"PFADD", c.Key, e}},
		Guard:    Guard{GuardType, []string{"TYPE", c.Key}, "string"},
	}, nil
}

// ttlState returns the "oldttl" argument, which must be persistent or expiring.
func ttlState(c Change) (string, error) {
	s := c.Args["oldttl"]
	if s != "persistent" && s != "expiring" {
		return "", invalid("oldttl must be persistent or expiring")
	}
	return s, nil
}

// buildTTLSet plans EXPIRE with a relative number of seconds, or EXPIREAT when
// "at" (Unix seconds) is given; filling in both is refused. An "at" in the
// past is allowed; Redis then deletes the key.
func buildTTLSet(c Change) (Plan, error) {
	state, err := ttlState(c)
	if err != nil {
		return Plan{}, err
	}
	if c.Args["at"] != "" && c.Args["seconds"] != "" {
		return Plan{}, invalid("fill in seconds or a Unix time, not both")
	}
	cmd := []string{"EXPIRE", c.Key}
	if c.Args["at"] != "" {
		at, err := integer(c, "at")
		if err != nil {
			return Plan{}, err
		}
		if at[0] == '-' {
			return Plan{}, invalid("at must not be negative")
		}
		cmd = []string{"EXPIREAT", c.Key, at}
	} else {
		secs, err := integer(c, "seconds")
		if err != nil {
			return Plan{}, err
		}
		if secs[0] == '-' || secs == "0" {
			return Plan{}, invalid("seconds must be positive")
		}
		cmd = append(cmd, secs)
	}
	return Plan{Commands: [][]string{cmd}, Guard: Guard{GuardTTLState, []string{"PTTL", c.Key}, state}}, nil
}

// buildTTLRemove plans PERSIST on a key that has an expiry.
func buildTTLRemove(c Change) (Plan, error) {
	return Plan{
		Commands: [][]string{{"PERSIST", c.Key}},
		Guard:    Guard{GuardTTLState, []string{"PTTL", c.Key}, "expiring"},
	}, nil
}

// buildRename plans RENAMENX, or RENAME when replace is "on".
func buildRename(c Change) (Plan, error) {
	n, err := name(c, "newname")
	if err != nil {
		return Plan{}, err
	}
	if n == c.Key {
		return Plan{}, invalid("newname equals the key name")
	}
	cmd := "RENAMENX"
	if c.Args["replace"] == "on" {
		cmd = "RENAME"
	}
	return Plan{
		Commands: [][]string{{cmd, c.Key, n}},
		Guard:    Guard{GuardExists, []string{"EXISTS", c.Key}, ""},
	}, nil
}

// buildDelete plans UNLINK of a key whose type is still the one the user saw.
func buildDelete(c Change) (Plan, error) {
	t := c.Args["oldtype"]
	if t == "" {
		return Plan{}, invalid("oldtype is required")
	}
	return Plan{
		Commands: [][]string{{"UNLINK", c.Key}},
		Guard:    Guard{GuardType, []string{"TYPE", c.Key}, t},
	}, nil
}

// buildCreate plans a new key holding one first element, with an optional
// expiry, guarded by the key being absent.
func buildCreate(c Change) (Plan, error) {
	var first []string
	var err error
	switch t := c.Args["type"]; t {
	case "string":
		var v string
		if v, err = value(c, "value"); err == nil {
			first = []string{"SET", c.Key, v}
		}
	case "hash":
		first, err = createPair(c, "HSET", "field", "value")
	case "list":
		var v string
		if v, err = value(c, "value"); err == nil {
			first = []string{"RPUSH", c.Key, v}
		}
	case "set":
		var m string
		if m, err = name(c, "member"); err == nil {
			first = []string{"SADD", c.Key, m}
		}
	case "zset":
		var m, s string
		if m, err = name(c, "member"); err == nil {
			if s, err = float(c, "score"); err == nil {
				first = []string{"ZADD", c.Key, s, m}
			}
		}
	case "stream":
		var pairs []string
		if pairs, err = streamPairs(c); err == nil {
			first = append([]string{"XADD", c.Key, "*"}, pairs...)
		}
	case "hll":
		var e string
		if e, err = name(c, "element"); err == nil {
			first = []string{"PFADD", c.Key, e}
		}
	default:
		return Plan{}, invalid("unknown type %q", t)
	}
	if err != nil {
		return Plan{}, err
	}
	cmds := [][]string{first}
	if secs := strings.TrimSpace(c.Args["seconds"]); secs != "" {
		n, err := integer(Change{Args: map[string]string{"seconds": secs}}, "seconds")
		if err != nil {
			return Plan{}, err
		}
		if n[0] == '-' || n == "0" {
			return Plan{}, invalid("seconds must be positive")
		}
		cmds = append(cmds, []string{"EXPIRE", c.Key, n})
	}
	return Plan{Commands: cmds, Guard: Guard{GuardAbsent, []string{"EXISTS", c.Key}, ""}}, nil
}

// createPair returns cmd key name value for a hash-like first element.
func createPair(c Change, cmd, nameField, valueField string) ([]string, error) {
	n, err := name(c, nameField)
	if err != nil {
		return nil, err
	}
	v, err := value(c, valueField)
	if err != nil {
		return nil, err
	}
	return []string{cmd, c.Key, n, v}, nil
}

// maxDBDigits bounds the database number a flush form may carry.
const maxDBDigits = 4

// buildFlushDB plans emptying one database. The database itself is not part
// of the plan: the caller runs it in the database named by the form, which
// must be typed in as db<N> to confirm.
func buildFlushDB(c Change) (Plan, error) {
	db := c.Args["db"]
	n, err := strconv.Atoi(db)
	if err != nil || n < 0 || len(db) > maxDBDigits || strconv.Itoa(n) != db {
		return Plan{}, invalid("db must be a database number")
	}
	if want := "db" + db; c.Args["typed"] != want {
		return Plan{}, invalid("type %s to confirm", want)
	}
	return Plan{Commands: [][]string{{"FLUSHDB"}}}, nil
}

// buildFlushAll plans emptying every database; "all" must be typed in.
func buildFlushAll(c Change) (Plan, error) {
	if c.Args["typed"] != "all" {
		return Plan{}, invalid("type all to confirm")
	}
	return Plan{Commands: [][]string{{"FLUSHALL"}}}, nil
}
