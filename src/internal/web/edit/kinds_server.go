// This file holds the builders for server actions: SLOWLOG RESET, CLIENT
// KILL, CONFIG SET and CONFIG REWRITE. None acts on a key or has a guard.

package edit

import (
	"regexp"
	"strconv"
)

// configNameRe is what a config parameter name looks like.
var configNameRe = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// buildSlowlogReset plans emptying the slow log.
func buildSlowlogReset(Change) (Plan, error) {
	return Plan{Commands: [][]string{{"SLOWLOG", "RESET"}}}, nil
}

// buildClientKill plans closing the client with the given id, which must be
// a canonical positive integer.
func buildClientKill(c Change) (Plan, error) {
	id := c.Args["id"]
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != id {
		return Plan{}, invalid("id must be a client id")
	}
	return Plan{Commands: [][]string{{"CLIENT", "KILL", "ID", id}}}, nil
}

// buildConfigSet plans changing one setting; the value may be empty.
func buildConfigSet(c Change) (Plan, error) {
	n := c.Args["name"]
	if !configNameRe.MatchString(n) {
		return Plan{}, invalid("name must be a setting name")
	}
	v, err := value(c, "value")
	if err != nil {
		return Plan{}, err
	}
	return Plan{Commands: [][]string{{"CONFIG", "SET", n, v}}}, nil
}

// buildConfigRewrite plans writing the running settings to the config file.
func buildConfigRewrite(Change) (Plan, error) {
	return Plan{Commands: [][]string{{"CONFIG", "REWRITE"}}}, nil
}
