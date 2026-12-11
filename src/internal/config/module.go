// Configuration parameters of the module data types (bf-error-rate,
// cf-bucket-size, ts-retention-policy ...). Redis 8 registers them through
// the module API as plain, unprefixed CONFIG parameters; DistCache lets each
// module type register its own from an init function in its own file, so
// adding a type never edits registerParams.

package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// ModuleIntParam declares an integer module parameter. CONFIG SET accepts a
// value in [Min, Max]; CONFIG GET returns the value exactly as last set.
type ModuleIntParam struct {
	Name              string
	Default, Min, Max int64
	// Immutable parameters can be set only at load time (configuration
	// file or command line); CONFIG SET fails with Redis's "can't set
	// immutable config", like a module parameter registered with
	// REDISMODULE_CONFIG_IMMUTABLE.
	Immutable bool
	// Check, when set, runs after the range check and may reject the value
	// with an error whose text becomes the CONFIG SET reply. It runs with
	// the configuration write lock held, so it may read other module
	// parameters through their handles' Get but must not call Set.
	Check func(c *Config, v int64) error
}

// ModuleFloatParam declares a floating-point module parameter. CONFIG SET
// accepts a value in the open interval (Min, Max), as RedisBloom does.
type ModuleFloatParam struct {
	Name              string
	Default, Min, Max float64
	// Immutable: set only at load time; see ModuleIntParam.
	Immutable bool
	// Adjust, when set, maps an accepted value to the one stored (RedisBloom
	// caps bf-error-rate at 0.25). CONFIG GET then shows the adjusted value.
	Adjust func(v float64) float64
}

// ModuleStringParam declares a free-form string module parameter.
type ModuleStringParam struct {
	Name, Default string
	// Immutable: set only at load time; see ModuleIntParam.
	Immutable bool
	// Check, when set, validates a new value; its error text becomes the
	// CONFIG SET reply.
	Check func(v string) error
}

// ModuleBoolParam declares a yes/no module parameter, as
// RedisModule_RegisterBoolConfig.
type ModuleBoolParam struct {
	Name    string
	Default bool
	// Immutable: set only at load time; see ModuleIntParam.
	Immutable bool
}

// ModuleEnumParam declares a module parameter that takes one of a fixed set
// of names, as RedisModule_RegisterEnumConfig. Matching ignores case.
type ModuleEnumParam struct {
	// Values are the accepted names, in the order the module lists them
	// (the error reply shows them); Default is one of them.
	Name, Default string
	Values        []string
	// Immutable: set only at load time; see ModuleIntParam.
	Immutable bool
}

// ModuleInt is the handle of a registered integer module parameter.
type ModuleInt struct{ idx int }

// ModuleFloat is the handle of a registered floating-point module parameter.
type ModuleFloat struct{ idx int }

// ModuleString is the handle of a registered string module parameter.
type ModuleString struct{ idx int }

// ModuleBool is the handle of a registered yes/no module parameter.
type ModuleBool struct{ idx int }

// ModuleEnum is the handle of a registered enum module parameter.
type ModuleEnum struct {
	idx    int
	values []string
}

// moduleParamKind tells which value slice a registered parameter uses.
type moduleParamKind int

const (
	modInt moduleParamKind = iota
	modFloat
	modString
	modBool // kept in the integer slice as 0 or 1
	modEnum // kept in the integer slice as an index into Values
)

// moduleParamDef is one registered module parameter.
type moduleParamDef struct {
	kind moduleParamKind
	idx  int // index into the per-Config slice of its kind
	i    ModuleIntParam
	f    ModuleFloatParam
	s    ModuleStringParam
	b    ModuleBoolParam
	e    ModuleEnumParam
}

// moduleDefs lists the registered module parameters. Registration happens
// in package init functions, before any Config exists, and the list is
// read-only afterwards.
var (
	moduleDefs                []moduleParamDef
	nModInt, nModFloat, nModS int
)

// moduleValues holds one Config's module parameter values. The numbers are
// atomics so command handlers read them without the configuration lock; text
// is the CONFIG GET form of every parameter, guarded by Config.mu.
type moduleValues struct {
	ints   []atomic.Int64
	floats []atomic.Uint64 // math.Float64bits
	strs   []atomic.Pointer[string]
	text   map[string]string
}

// RegisterModuleInt registers an integer module parameter. Call it from an
// init function; it panics on a duplicate name.
func RegisterModuleInt(p ModuleIntParam) ModuleInt {
	checkModuleName(p.Name)
	moduleDefs = append(moduleDefs, moduleParamDef{kind: modInt, idx: nModInt, i: p})
	nModInt++
	return ModuleInt{nModInt - 1}
}

// RegisterModuleFloat registers a floating-point module parameter. Call it
// from an init function; it panics on a duplicate name.
func RegisterModuleFloat(p ModuleFloatParam) ModuleFloat {
	checkModuleName(p.Name)
	moduleDefs = append(moduleDefs, moduleParamDef{kind: modFloat, idx: nModFloat, f: p})
	nModFloat++
	return ModuleFloat{nModFloat - 1}
}

// RegisterModuleString registers a string module parameter. Call it from an
// init function; it panics on a duplicate name.
func RegisterModuleString(p ModuleStringParam) ModuleString {
	checkModuleName(p.Name)
	moduleDefs = append(moduleDefs, moduleParamDef{kind: modString, idx: nModS, s: p})
	nModS++
	return ModuleString{nModS - 1}
}

// RegisterModuleBool registers a yes/no module parameter. Call it from an
// init function; it panics on a duplicate name.
func RegisterModuleBool(p ModuleBoolParam) ModuleBool {
	checkModuleName(p.Name)
	moduleDefs = append(moduleDefs, moduleParamDef{kind: modBool, idx: nModInt, b: p})
	nModInt++
	return ModuleBool{nModInt - 1}
}

// RegisterModuleEnum registers an enum module parameter. Call it from an
// init function; it panics on a duplicate name or a Default that is not one
// of Values.
func RegisterModuleEnum(p ModuleEnumParam) ModuleEnum {
	checkModuleName(p.Name)
	if !slices.Contains(p.Values, p.Default) {
		panic("config: default of enum parameter is not one of its values: " + p.Name)
	}
	moduleDefs = append(moduleDefs, moduleParamDef{kind: modEnum, idx: nModInt, e: p})
	nModInt++
	return ModuleEnum{nModInt - 1, p.Values}
}

// coreParamNames returns the names in the core CONFIG table (parameters,
// legacy aliases and ignored redis.conf directives), built once from a
// throwaway Config. Registration only creates closures, so a zero Config is
// enough.
var coreParamNames = sync.OnceValue(func() map[string]bool {
	c := &Config{}
	c.registerParams()
	names := make(map[string]bool, len(c.params))
	for n := range c.params {
		names[n] = true
	}
	return names
})

// checkModuleName panics when name is empty, not lower case, or already a
// core or module parameter: Config.add would otherwise silently replace the
// earlier parameter.
func checkModuleName(name string) {
	if name == "" || name != strings.ToLower(name) {
		panic("config: module parameter names must be non-empty and lower case: " + name)
	}
	if coreParamNames()[name] {
		panic("config: module parameter name is a core parameter: " + name)
	}
	for _, d := range moduleDefs {
		if d.name() == name {
			panic("config: module parameter registered twice: " + name)
		}
	}
}

// name returns the parameter name.
func (d *moduleParamDef) name() string {
	switch d.kind {
	case modInt:
		return d.i.Name
	case modFloat:
		return d.f.Name
	case modBool:
		return d.b.Name
	case modEnum:
		return d.e.Name
	}
	return d.s.Name
}

// immutable reports whether CONFIG SET must refuse the parameter.
func (d *moduleParamDef) immutable() bool {
	switch d.kind {
	case modInt:
		return d.i.Immutable
	case modFloat:
		return d.f.Immutable
	case modBool:
		return d.b.Immutable
	case modEnum:
		return d.e.Immutable
	}
	return d.s.Immutable
}

// Get returns the parameter's current value in c. It reads one atomic and
// takes no lock.
func (h ModuleInt) Get(c *Config) int64 { return c.mod.ints[h.idx].Load() }

// Get returns the parameter's current value in c. It reads one atomic and
// takes no lock.
func (h ModuleFloat) Get(c *Config) float64 {
	return math.Float64frombits(c.mod.floats[h.idx].Load())
}

// Get returns the parameter's current value in c. It takes no lock.
func (h ModuleString) Get(c *Config) string { return *c.mod.strs[h.idx].Load() }

// Get returns the parameter's current value in c. It reads one atomic and
// takes no lock.
func (h ModuleBool) Get(c *Config) bool { return c.mod.ints[h.idx].Load() != 0 }

// Get returns the parameter's current value in c, one of its Values. It
// reads one atomic and takes no lock.
func (h ModuleEnum) Get(c *Config) string { return h.values[c.mod.ints[h.idx].Load()] }

// registerModuleParams sets the module parameters of c to their defaults and
// adds them to the CONFIG table. Default calls it after registerParams.
func (c *Config) registerModuleParams() {
	m := &c.mod
	m.ints = make([]atomic.Int64, nModInt)
	m.floats = make([]atomic.Uint64, nModFloat)
	m.strs = make([]atomic.Pointer[string], nModS)
	m.text = make(map[string]string, len(moduleDefs))
	for i := range moduleDefs {
		d := &moduleDefs[i]
		name := d.name()
		switch d.kind {
		case modInt:
			m.ints[d.idx].Store(d.i.Default)
			m.text[name] = strconv.FormatInt(d.i.Default, 10)
		case modFloat:
			m.floats[d.idx].Store(math.Float64bits(d.f.Default))
			m.text[name] = strconv.FormatFloat(d.f.Default, 'g', -1, 64)
		case modString:
			v := d.s.Default
			m.strs[d.idx].Store(&v)
			m.text[name] = v
		case modBool:
			m.ints[d.idx].Store(boolInt(d.b.Default))
			m.text[name] = yesno(d.b.Default)
		case modEnum:
			m.ints[d.idx].Store(int64(slices.Index(d.e.Values, d.e.Default)))
			m.text[name] = d.e.Default
		}
		c.add(name, !d.immutable(), func(c *Config) string { return c.mod.text[name] },
			func(c *Config, v string) error { return c.setModuleParam(d, v) })
		p := c.params[name]
		switch d.kind {
		case modInt:
			p.kind, p.min, p.max = KindInt, d.i.Min, d.i.Max
		case modFloat:
			p.kind = KindFloat
		case modBool:
			p.kind = KindBool
		case modEnum:
			p.kind, p.options = KindEnum, slices.Clone(d.e.Values)
		}
	}
}

// boolInt is the stored form of a boolean parameter.
func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// setModuleParam validates and stores v for d, with RedisBloom's error texts
// for numbers and Redis's own for booleans and enums. The caller holds c.mu.
func (c *Config) setModuleParam(d *moduleParamDef, v string) error {
	name := d.name()
	switch d.kind {
	case modInt:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || !canonicalInt(v) {
			return fmt.Errorf("Invalid value for `%s`", name)
		}
		if n < d.i.Min || n > d.i.Max {
			return fmt.Errorf("Value for `%s` must be in the range [%d, %d]", name, d.i.Min, d.i.Max)
		}
		if d.i.Check != nil {
			if err := d.i.Check(c, n); err != nil {
				return err
			}
		}
		c.mod.ints[d.idx].Store(n)
	case modFloat:
		f, ok := parseModuleFloat(v)
		if !ok {
			return fmt.Errorf("Invalid value for `%s`", name)
		}
		if !(f > d.f.Min && f < d.f.Max) {
			return fmt.Errorf("Value for `%s` must be in the range (%f, %f)", name, d.f.Min, d.f.Max)
		}
		if d.f.Adjust != nil {
			if a := d.f.Adjust(f); a != f {
				f = a
				v = strconv.FormatFloat(f, 'g', -1, 64)
			}
		}
		c.mod.floats[d.idx].Store(math.Float64bits(f))
	case modString:
		if d.s.Check != nil {
			if err := d.s.Check(v); err != nil {
				return err
			}
		}
		s := v
		c.mod.strs[d.idx].Store(&s)
	case modBool:
		b, err := parseYesNo(v)
		if err != nil {
			return err
		}
		c.mod.ints[d.idx].Store(boolInt(b))
		v = yesno(b)
	case modEnum:
		i := slices.IndexFunc(d.e.Values, func(name string) bool { return strings.EqualFold(name, v) })
		if i < 0 {
			return errors.New("argument(s) must be one of the following: " + strings.Join(d.e.Values, ", "))
		}
		c.mod.ints[d.idx].Store(int64(i))
		v = d.e.Values[i]
	}
	c.mod.text[name] = v
	return nil
}

// canonicalInt reports whether s is an integer the way Redis's string2ll
// accepts it: no sign other than a leading '-', no leading zeros, no spaces.
func canonicalInt(s string) bool {
	t := strings.TrimPrefix(s, "-")
	return t != "" && (t == "0" && s == "0" || t[0] != '0') && !strings.ContainsAny(t, "+ ")
}

// parseModuleFloat parses a double the way Redis's getDoubleFromObject does:
// strtod syntax, no surrounding spaces, no NaN, no overflow.
func parseModuleFloat(s string) (float64, bool) {
	if s == "" || s[0] == ' ' || s[len(s)-1] == ' ' || strings.ContainsAny(s, "_xXpP\t\r\n") {
		return 0, false
	}
	switch strings.ToLower(s) {
	case "inf", "+inf", "infinity", "+infinity":
		return math.Inf(1), true
	case "-inf", "-infinity":
		return math.Inf(-1), true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}
