package acl

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"syscall"
)

// ParseUsers parses an aclfile: one "user <name> <rules...>" per line, blank
// lines allowed, nothing else (comments would be lost by ACL SAVE). It
// returns the users in file order, or Redis's one-line description of every
// problem found (ACLLoadFromFile), in which case none must be applied. name
// is the file name used in the messages. A file may leave out the default
// user; the caller then supplies one (Redis uses the built-in default).
func ParseUsers(env Env, name, data string) ([]*User, error) {
	var errs strings.Builder
	var users []*User
	seen := map[string]bool{}
	for i, line := range strings.Split(data, "\n") {
		ln := i + 1
		line = strings.Trim(line, " \t\r\n")
		if line == "" {
			continue
		}
		argv := strings.Split(line, " ")
		if argv[0] != "user" || len(argv) < 2 {
			fmt.Fprintf(&errs, "%s:%d should start with user keyword followed by the username. ", name, ln)
			continue
		}
		if HasSpaces(argv[1]) {
			fmt.Fprintf(&errs, "'%s:%d: username '%s' contains invalid characters. ", name, ln, argv[1])
			continue
		}
		if seen[argv[1]] {
			fmt.Fprintf(&errs, "WARNING: Duplicate user '%s' found on line %d. ", argv[1], ln)
			continue
		}
		seen[argv[1]] = true
		args, bad := MergeSelectorArgs(argv[2:])
		if bad >= 0 {
			fmt.Fprintf(&errs, "%s:%d: Unmatched parenthesis in selector definition.", name, ln)
			continue
		}
		u := NewUser(env, argv[1]).Clone()
		syntaxErr := false
		for _, a := range args {
			a = strings.Trim(a, "\t\r\n")
			if err := u.apply(env, a); err != nil {
				switch {
				case errors.Is(err, ErrUnknownCommand):
					// SafeRule: the rule may hold a password, and a
					// selector's own quotes would fool a later rewrite.
					fmt.Fprintf(&errs, "%s:%d: Error in applying operation '%s': %v. ", name, ln, SafeRule(a), err)
				case !syntaxErr:
					fmt.Fprintf(&errs, "%s:%d: %v. ", name, ln, err)
					syntaxErr = true
				}
			}
		}
		u.freeze()
		users = append(users, u)
	}
	if errs.Len() > 0 {
		errs.WriteString("WARNING: ACL errors detected, no change to the previously active ACL rules was performed")
		return nil, errors.New(errs.String())
	}
	return users, nil
}

// LoadFile reads and parses the aclfile at path; see ParseUsers. name is
// the file name as configured, used in messages.
func LoadFile(env Env, path, name string) ([]*User, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("Error loading ACLs, opening file '%s': %s", name, strerror(err))
	}
	return ParseUsers(env, name, string(data))
}

// strerror renders a file error like C's strerror: "No such file or
// directory".
func strerror(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	var errno syscall.Errno
	msg := err.Error()
	if errors.As(err, &errno) {
		msg = errno.Error()
	}
	if msg != "" {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	return msg
}

// FileContents renders users in aclfile format, sorted by name as Redis's
// ACL SAVE writes them.
func FileContents(users []*User) string {
	sorted := append([]*User(nil), users...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	var b strings.Builder
	for _, u := range sorted {
		b.WriteString("user " + u.name + " " + u.descr + "\n")
	}
	return b.String()
}

// safeFlagWords are the rule words that never carry a secret.
var safeFlagWords = map[string]bool{
	"on": true, "off": true, "nopass": true, "resetpass": true, "reset": true, "allkeys": true, "resetkeys": true,
	"allchannels": true, "resetchannels": true, "allcommands": true, "nocommands": true, "clearselectors": true,
	"sanitize-payload": true, "skip-sanitize-payload": true,
}

// SafeRule returns rule when it cannot hold a secret, so an error may quote
// it: a flag word, or a command or category (+ -), key (~ %) or channel (&)
// rule. Anything else, a password (> <), a hash (# !), a selector, which may
// hold either, or an unknown word (perhaps a password missing its >), gives
// "(redacted)".
func SafeRule(rule string) string {
	if safeFlagWords[strings.ToLower(rule)] {
		return rule
	}
	if rule != "" && strings.ContainsRune("+-~%&", rune(rule[0])) {
		return rule
	}
	return "(redacted)"
}

// RedactRule replaces rule in msg by SafeRule(rule), for an error that
// quotes the rule it is about.
func RedactRule(msg, rule string) string {
	if s := SafeRule(rule); s != rule && rule != "" {
		return strings.ReplaceAll(msg, rule, s)
	}
	return msg
}

// ValidateRules checks the rules of a "user" config directive the way
// Redis does while reading the config (ACLAppendUserForLoading): unknown
// command names are let through, any other error is returned together with
// the rule that caused it.
func ValidateRules(env Env, rules []string) (string, error) {
	merged, bad := MergeSelectorArgs(rules)
	if bad >= 0 {
		return rules[bad], errors.New("Unmatched parenthesis in acl selector starting at '" + rules[bad] + "'.")
	}
	u := NewUser(env, "__fakeuser__").Clone()
	for _, r := range merged {
		if err := u.apply(env, r); err != nil && !errors.Is(err, ErrUnknownCommand) {
			return r, err
		}
	}
	return "", nil
}

// FromConfig builds a user from a "user" config directive, starting from a
// fresh user (or, for default, a reset one), as ACLLoadConfiguredUsers does.
func FromConfig(env Env, name string, rules []string) (*User, error) {
	merged, bad := MergeSelectorArgs(rules)
	if bad >= 0 {
		return nil, errors.New("Unmatched parenthesis in acl selector starting at '" + SafeRule(rules[bad]) + "'.")
	}
	u := NewUser(env, name).Clone()
	for _, r := range merged {
		if err := u.apply(env, r); err != nil {
			return nil, fmt.Errorf("Error loading ACL rule '%s' for the user named '%s': %s", SafeRule(r), name, RedactRule(err.Error(), r))
		}
	}
	u.freeze()
	return u, nil
}
