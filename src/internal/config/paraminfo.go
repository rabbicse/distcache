// Describing parameters to tools: the kind of value a CONFIG parameter takes
// (yes/no, integer in a range, byte size, one of a fixed set, free text),
// whether CONFIG SET may change it, and whether it is accepted only for
// redis.conf compatibility. The web console's Settings page builds its
// controls from this, so a parameter shows the right control as soon as it
// is registered.

package config

import (
	"slices"
	"strings"
)

// ParamKind is the kind of value a parameter takes.
type ParamKind uint8

// Parameter kinds. KindText is the default for a parameter registered
// without a more specific kind.
const (
	KindText ParamKind = iota
	KindBool
	KindInt
	KindMemory
	KindEnum
	KindFloat
)

// String returns the kind's name: text, bool, int, memory, enum or float.
func (k ParamKind) String() string {
	switch k {
	case KindBool:
		return "bool"
	case KindInt:
		return "int"
	case KindMemory:
		return "memory"
	case KindEnum:
		return "enum"
	case KindFloat:
		return "float"
	}
	return "text"
}

// ParamInfo describes one registered parameter.
type ParamInfo struct {
	Name string
	Kind ParamKind
	// Min and Max bound a KindInt parameter; both are 0 for other kinds.
	Min, Max int64
	// Options are the accepted values of a KindEnum parameter, in the
	// order its error reply lists them.
	Options []string
	// Mutable is true when CONFIG SET may change the parameter at run time.
	Mutable bool
	// Protected is true when CONFIG SET refuses it unless
	// enable-protected-configs allows the connection.
	Protected bool
	// Ignored is true for a parameter accepted only for redis.conf
	// compatibility: it stores the value and has no effect.
	Ignored bool
}

// Info describes the named parameter; ok is false when no such parameter is
// registered. It takes no lock: the table is fixed once Default returns.
func (c *Config) Info(name string) (info ParamInfo, ok bool) {
	p, ok := c.params[strings.ToLower(name)]
	if !ok {
		return ParamInfo{}, false
	}
	return ParamInfo{
		Name: p.name, Kind: p.kind, Min: p.min, Max: p.max,
		Options: slices.Clone(p.options), Mutable: p.mutable, Protected: p.protected, Ignored: p.ignored,
	}, true
}

// Names returns the names of the registered parameters that start with
// prefix (all of them for ""), sorted. rename-command, which CONFIG GET does
// not list, is left out.
func (c *Config) Names(prefix string) []string {
	prefix = strings.ToLower(prefix)
	var out []string
	for n := range c.params {
		if n != "rename-command" && strings.HasPrefix(n, prefix) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// setEnum records the accepted values of the enum parameter name, which must
// already be registered.
func (c *Config) setEnum(name string, options ...string) {
	p := c.params[name]
	p.kind, p.options = KindEnum, options
}

// setKind records the kind of the parameter name, which must already be
// registered.
func (c *Config) setKind(name string, k ParamKind) { c.params[name].kind = k }

// describeParams records the kinds of the parameters registered with add
// rather than through a typed helper. Default calls it last.
func (c *Config) describeParams() {
	for _, n := range []string{"enable-debug-command", "enable-protected-configs"} {
		c.setEnum(n, "no", "yes", "local")
	}
	c.setEnum("loglevel", "debug", "verbose", "notice", "warning", "nothing")
	c.setEnum("appendfsync", "always", "everysec", "no")
	c.setEnum("tls-auth-clients", "no", "yes", "optional")
	c.setEnum("maxmemory-policy", slices.Clone(policyNames)...)
	c.setEnum("acl-pubsub-default", "allchannels", "resetchannels")
	for _, n := range []string{"cluster-enabled", "allow-no-auth"} {
		if c.Has(n) {
			c.setKind(n, KindBool)
		}
	}
	for _, n := range []string{"port", "protobuf-port", "cluster-port"} {
		if p, ok := c.params[n]; ok {
			p.kind, p.min, p.max = KindInt, 0, 65535
		}
	}
	for _, n := range ignoredParams {
		c.params[n].ignored = true
	}
}
