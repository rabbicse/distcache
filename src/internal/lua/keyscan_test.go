// Tests for KeysOnly, the static check that a script names keys only
// through KEYS: the patterns real scripts use pass, and every way around the
// check that we know of is refused.

package lua

import (
	"strings"
	"testing"
)

// testKeySpec is a small command table for KeysOnly: key ranges as in the
// server's, keys and flushall refused as keyspace-wide.
func testKeySpec(name string) (KeySpec, bool) {
	switch strings.ToLower(name) {
	case "get", "set", "incr", "incrby", "expire", "hset", "hget", "lpush", "zadd", "ttl":
		return KeySpec{First: 1, Last: 1, Step: 1}, true
	case "del", "mget", "exists":
		return KeySpec{First: 1, Last: -1, Step: 1}, true
	case "mset":
		return KeySpec{First: 1, Last: -1, Step: 2}, true
	case "rename", "lmove":
		return KeySpec{First: 1, Last: 2, Step: 1}, true
	case "ping", "time":
		return KeySpec{}, true
	}
	return KeySpec{}, false
}

// TestKeysOnly_Accepts pins scripts that name keys only through KEYS.
func TestKeysOnly_Accepts(t *testing.T) {
	for _, src := range []string{
		`return redis.call('GET', KEYS[1])`,
		`return redis.call('set', KEYS[1], ARGV[1])`,
		`return server.call('incr', KEYS[1])`,
		`return redis.pcall('incrby', KEYS[1], tonumber(ARGV[1]))`,
		// The classic rate limiter.
		`local n = redis.call('incr', KEYS[1])
		 if n == 1 then redis.call('expire', KEYS[1], ARGV[1]) end
		 return n`,
		// A lock release: compare and delete.
		`if redis.call('get', KEYS[1]) == ARGV[1] then return redis.call('del', KEYS[1]) end return 0`,
		// Keys through single-assignment locals.
		`local k = KEYS[1] local v = redis.call('get', k) redis.call('set', k, (v or '') .. 'x') return v`,
		`local a, b = KEYS[1], KEYS[2] return redis.call('rename', a, b)`,
		// Keys through loops over KEYS.
		`for _, k in ipairs(KEYS) do redis.call('del', k) end`,
		`for i, k in pairs(KEYS) do redis.call('set', k, i) end`,
		`for i = 1, #KEYS do redis.call('incr', KEYS[i]) end`,
		// Spreads of KEYS: every value is a declared key.
		`return redis.call('mget', unpack(KEYS))`,
		`return redis.call('del', KEYS[1], unpack(KEYS, 2))`,
		`return redis.call('mset', unpack(KEYS))`,
		// Keyless commands, other redis fields, ordinary Lua.
		`redis.call('ping') return redis.sha1hex(ARGV[1])`,
		`local t = redis.call('time') redis.log(redis.LOG_NOTICE, 'x') return t[1]`,
		`return cjson.encode({redis.call('hget', KEYS[1], 'f'), #KEYS, string.rep('a', 3)})`,
		`local function bump(k) return k end return redis.call('get', KEYS[1])`,
		`local ok, err = pcall(function() return redis.call('get', KEYS[1]) end) return ok`,
		// A local named redis is not the server: calling it runs no command,
		// and the global is out of scope in its own initializer.
		`local redis = {call = function() end} return redis.call('get', 'other')`,
		// A command with too few arguments runs nothing: arity error.
		`return redis.pcall('set')`,
		`return redis.call('rename', KEYS[1])`,
	} {
		if !KeysOnly(src, testKeySpec) {
			t.Errorf("refused, want accepted:\n%s", src)
		}
	}
}

// TestKeysOnly_Refuses pins scripts that may name a key not in KEYS, or that
// the analysis cannot vouch for.
func TestKeysOnly_Refuses(t *testing.T) {
	for _, src := range []string{
		// Literal, computed and ARGV keys.
		`return redis.call('get', 'fixed')`,
		`return redis.call('get', ARGV[1])`,
		`return redis.call('get', KEYS[1] .. ':x')`,
		`redis.call('set', KEYS[1], 'v') return redis.call('rename', KEYS[1], ARGV[1])`,
		`return redis.call('mset', KEYS[1], ARGV[1], ARGV[2], ARGV[3])`,
		// A spread that is not KEYS where keys may fall.
		`return redis.call('del', unpack(ARGV))`,
		`return redis.call('mget', KEYS[1], unpack(ARGV))`,
		`local function f() return 'other' end return redis.call('del', KEYS[1], f())`,
		`return redis.call('mset', KEYS[1], ARGV[1], ...)`,
		`return redis.call('get', (unpack(ARGV)))`,
		// The command name is not a constant, or not one spec accepts.
		`return redis.call(ARGV[1], KEYS[1])`,
		`local c = 'get' return redis.call(c, KEYS[1])`,
		`return redis.call('keys', '*')`,
		`return redis.call('flushall')`,
		`return redis.call('unknowncmd', KEYS[1])`,
		// redis.call escaping as a value.
		`local c = redis.call return c('get', 'other')`,
		`return pcall(redis.call, 'get', 'other')`,
		`local r = redis return r.call('get', 'other')`,
		`local t = {redis} return t[1].call('get', 'other')`,
		`return redis['call']`,
		`return redis[ARGV[1]]('get', 'other')`,
		`return redis:call('get', KEYS[1])`,
		`local f = server.pcall return f('get', 'x')`,
		// KEYS as a value: it is not read-only, so it could be changed.
		`KEYS[1] = 'other' return redis.call('get', KEYS[1])`,
		`table.insert(KEYS, 'other') return redis.call('get', KEYS[2])`,
		`rawset(KEYS, 1, 'other') return redis.call('get', KEYS[1])`,
		`local k = KEYS k[1] = 'other' return redis.call('get', KEYS[1])`,
		`for _, k in ipairs(KEYS), nil do redis.call('del', k) end`,
		`function KEYS.x() end`,
		`function redis.x() end`,
		// A local named KEYS shadows the global.
		`local KEYS = {'other'} return redis.call('get', KEYS[1])`,
		`local function f(KEYS) return redis.call('get', KEYS[1]) end return f({'other'})`,
		// A key local assigned again, before or after use, also in a closure.
		`local k = KEYS[1] k = 'other' return redis.call('get', k)`,
		`local k = KEYS[1] local v = redis.call('get', k) k = 'other' return v`,
		`local k = KEYS[1] local function f() k = 'other' end f() return redis.call('get', k)`,
		`for _, k in ipairs(KEYS) do k = 'other' redis.call('del', k) end`,
		`local k return redis.call('get', k)`,
		`local a, b = KEYS[1] return redis.call('get', b)`,
		`local k = ARGV[1] return redis.call('get', k)`,
		`for i, k in ipairs(ARGV) do redis.call('del', k) end`,
		`for i = 1, 2 do redis.call('del', i) end`,
		// Globals that reach other globals or load code.
		`local g = _G return g.redis.call('get', 'other')`,
		`return getfenv(1).redis.call('get', 'other')`,
		`return loadstring("return redis.call('get','other')")()`,
		`return load("x")`,
		`return require('x')`,
		`return coroutine.wrap(function() end)`,
		// Parse errors.
		`return redis.call('get', KEYS[1]`,
	} {
		if KeysOnly(src, testKeySpec) {
			t.Errorf("accepted, want refused:\n%s", src)
		}
	}
}

// TestKeysOnly_SpecLookup checks that KeysOnly asks spec about the name the
// script uses and never accepts a command spec refuses.
func TestKeysOnly_SpecLookup(t *testing.T) {
	var asked []string
	spec := func(name string) (KeySpec, bool) {
		asked = append(asked, name)
		return KeySpec{First: 1, Last: 1, Step: 1}, name == "GET"
	}
	if !KeysOnly(`return redis.call('GET', KEYS[1])`, spec) {
		t.Fatal("GET refused")
	}
	if KeysOnly(`return redis.call('get', KEYS[1])`, spec) {
		t.Fatal("get accepted though spec refused it")
	}
	if len(asked) != 2 || asked[0] != "GET" || asked[1] != "get" {
		t.Fatalf("asked %q", asked)
	}
}
