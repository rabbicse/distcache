// Static key analysis: whether every key a chunk can pass to redis.call or
// redis.pcall is an element of the global KEYS table, so a server may lock
// only the declared keys while it runs.

package lua

// KeySpec says where a command takes its keys, for KeysOnly: arguments
// First, First+Step, ... up to Last, counted with the command name as
// argument 0 and, when Last is negative, from the end (-1 is the last
// argument). First 0 marks a command without keys.
type KeySpec struct {
	First, Last, Step int
}

// KeysOnly reports whether the chunk src (a script body without its shebang
// line) can only name keys to the server that are elements of the global
// KEYS table. spec gives a command's key positions by the name a script
// calls it with; it reports false for a command a script calling it must not
// be trusted with (unknown, without a fixed key range, or touching keys or
// server state it does not name), which makes KeysOnly false.
//
// The analysis is conservative and purely syntactic. A chunk qualifies when:
//
//   - the globals redis and server appear only as redis.call(...) or
//     redis.pcall(...) calls, or as redis.<name> for any other constant name;
//     redis.call or redis.pcall as a value (aliased, passed to pcall, called
//     as a method) disqualifies, since the call could then not be checked;
//   - the global KEYS appears only as KEYS[expr] read, #KEYS, unpack(KEYS,
//     ...), or ipairs(KEYS) / pairs(KEYS) as the whole iterator list of a
//     generic for, so the script never holds the table itself and cannot
//     change it (KEYS is not read-only);
//   - no global that reaches other globals or loads code is named (_G,
//     getfenv, setfenv, loadstring, load, dofile, loadfile, require, module,
//     debug, newproxy, coroutine), whether or not the interpreter defines it;
//   - every redis.call and redis.pcall names its command with a string
//     constant that spec accepts, and puts at each of the command's key
//     positions KEYS[expr], a local that is declared with KEYS[expr] (or as
//     the value of a for over ipairs/pairs(KEYS)) and never assigned again,
//     or values spread by a final unpack(KEYS, ...). A final argument that
//     expands to an unknown number of values disqualifies when a key
//     position may fall in it.
//
// This is sound because the interpreter's globals table and library tables
// are read-only, a run's KEYS table is fresh and holds only the declared key
// names, and nothing else reachable from a script calls the server.
func KeysOnly(src string, spec func(name string) (KeySpec, bool)) (ok bool) {
	fb, err := parseChunk(src, "user_script")
	if err != nil {
		return false
	}
	defer func() {
		// A malformed tree the walk does not expect is a script it cannot
		// vouch for.
		if recover() != nil {
			ok = false
		}
	}()
	k := &keyScan{spec: spec, ok: true}
	k.function(fb)
	if !k.ok {
		return false
	}
	for _, b := range k.keyed {
		if !b.fromKeys || b.assigned {
			return false
		}
	}
	return true
}

// unsafeGlobals are the global names that reach other globals or load code.
var unsafeGlobals = map[string]bool{
	"_G": true, "getfenv": true, "setfenv": true, "loadstring": true, "load": true, "dofile": true,
	"loadfile": true, "require": true, "module": true, "debug": true, "newproxy": true, "coroutine": true,
}

// binding is one local variable (or parameter) of the chunk.
type binding struct {
	// fromKeys: the local is declared with an element of KEYS as its value.
	fromKeys bool
	// assigned: the local is the target of an assignment after its
	// declaration, from anywhere in its scope (closures included).
	assigned bool
}

// named is a local's name in a scope.
type named struct {
	name string
	b    *binding
}

// keyScan walks a chunk for KeysOnly, resolving names like the compiler.
type keyScan struct {
	spec   func(string) (KeySpec, bool)
	scopes [][]named
	// keyed are the locals passed at a key position, checked once the whole
	// chunk is walked, since an assignment may come later in the source.
	keyed []*binding
	ok    bool
}

func (k *keyScan) open()  { k.scopes = append(k.scopes, nil) }
func (k *keyScan) close() { k.scopes = k.scopes[:len(k.scopes)-1] }

// declare adds a local to the innermost scope.
func (k *keyScan) declare(name string, b *binding) {
	top := len(k.scopes) - 1
	k.scopes[top] = append(k.scopes[top], named{name, b})
}

// lookup returns the local name resolves to, or nil for a global.
func (k *keyScan) lookup(name string) *binding {
	for i := len(k.scopes) - 1; i >= 0; i-- {
		sc := k.scopes[i]
		for j := len(sc) - 1; j >= 0; j-- {
			if sc[j].name == name {
				return sc[j].b
			}
		}
	}
	return nil
}

// isGlobal reports whether e is the global variable name.
func (k *keyScan) isGlobal(e expr, name string) bool {
	n, ok := unparen(e).(*eName)
	return ok && n.name == name && k.lookup(name) == nil
}

// isServer reports whether e is the global redis or server table.
func (k *keyScan) isServer(e expr) bool { return k.isGlobal(e, "redis") || k.isGlobal(e, "server") }

// unparen strips parentheses, which do not change a single value.
func unparen(e expr) expr {
	for {
		p, ok := e.(*eParen)
		if !ok {
			return e
		}
		e = p.e
	}
}

// function walks a function body in a scope of its own.
func (k *keyScan) function(fb *funcBody) {
	k.open()
	for _, p := range fb.params {
		k.declare(p, &binding{})
	}
	for _, s := range fb.body {
		k.stmt(s)
	}
	k.close()
}

// block walks statements in a new scope.
func (k *keyScan) block(stmts []stmt) {
	k.open()
	for _, s := range stmts {
		k.stmt(s)
	}
	k.close()
}

func (k *keyScan) stmt(s stmt) {
	switch st := s.(type) {
	case *sLocal:
		for _, e := range st.exprs {
			k.expr(e)
		}
		for i, n := range st.names {
			b := &binding{}
			if i < len(st.exprs) {
				b.fromKeys = k.keysElem(st.exprs[i])
			}
			k.declare(n, b)
		}
	case *sLocalFunction:
		k.declare(st.name, &binding{})
		k.function(st.f)
	case *sAssign:
		for _, e := range st.exprs {
			k.expr(e)
		}
		for _, t := range st.targets {
			k.target(t)
		}
	case *sCall:
		k.expr(st.call)
	case *sDo:
		k.block(st.body)
	case *sWhile:
		k.expr(st.cond)
		k.block(st.body)
	case *sRepeat:
		// The condition sees the body's locals.
		k.open()
		for _, s := range st.body {
			k.stmt(s)
		}
		k.expr(st.cond)
		k.close()
	case *sIf:
		for i := range st.conds {
			k.expr(st.conds[i])
			k.block(st.blocks[i])
		}
		if st.els != nil {
			k.block(st.els)
		}
	case *sNumFor:
		k.expr(st.start)
		k.expr(st.limit)
		if st.step != nil {
			k.expr(st.step)
		}
		k.open()
		k.declare(st.v, &binding{})
		k.block(st.body)
		k.close()
	case *sGenFor:
		overKeys := len(st.exprs) == 1 && k.iteratesKeys(st.exprs[0])
		if !overKeys {
			for _, e := range st.exprs {
				k.expr(e)
			}
		}
		k.open()
		for i, n := range st.names {
			// ipairs/pairs(KEYS) give the index, then the element.
			k.declare(n, &binding{fromKeys: overKeys && i == 1})
		}
		k.block(st.body)
		k.close()
	case *sFunction:
		if len(st.path) == 1 && st.method == "" {
			k.target(&eName{name: st.path[0]})
		} else if k.isGlobal(&eName{name: st.path[0]}, "KEYS") || k.isServer(&eName{name: st.path[0]}) {
			k.ok = false
		}
		k.function(st.f)
	case *sReturn:
		for _, e := range st.exprs {
			k.expr(e)
		}
	case *sBreak:
	default:
		k.ok = false
	}
}

// target walks the target of an assignment.
func (k *keyScan) target(t expr) {
	switch x := t.(type) {
	case *eName:
		if b := k.lookup(x.name); b != nil {
			b.assigned = true
		}
		// A global cannot be assigned: the globals table is read-only.
	case *eIndex:
		if k.isGlobal(x.obj, "KEYS") || k.isServer(x.obj) {
			k.ok = false
			return
		}
		k.expr(x.obj)
		k.expr(x.key)
	default:
		k.ok = false
	}
}

// keysElem reports whether e is a read of an element of KEYS.
func (k *keyScan) keysElem(e expr) bool {
	x, ok := unparen(e).(*eIndex)
	return ok && k.isGlobal(x.obj, "KEYS")
}

// iteratesKeys reports whether e is ipairs(KEYS) or pairs(KEYS).
func (k *keyScan) iteratesKeys(e expr) bool {
	c, ok := e.(*eCall)
	return ok && len(c.args) == 1 && k.isGlobal(c.args[0], "KEYS") &&
		(k.isGlobal(c.fn, "ipairs") || k.isGlobal(c.fn, "pairs"))
}

// unpacksKeys reports whether e is unpack(KEYS, ...), which yields only
// elements of KEYS.
func (k *keyScan) unpacksKeys(e expr) bool {
	c, ok := e.(*eCall)
	return ok && len(c.args) >= 1 && k.isGlobal(c.fn, "unpack") && k.isGlobal(c.args[0], "KEYS")
}

// isServerCall reports whether fn is redis.call or redis.pcall (or server.).
func (k *keyScan) isServerCall(fn expr) bool {
	x, ok := unparen(fn).(*eIndex)
	if !ok || !k.isServer(x.obj) {
		return false
	}
	s, ok := x.key.(*eString)
	return ok && (s.v == "call" || s.v == "pcall")
}

// expr walks an expression whose value is read.
func (k *keyScan) expr(e expr) {
	switch x := e.(type) {
	case nil, *eNil, *eTrue, *eFalse, *eNumber, *eString, *eVararg:
	case *eFunction:
		k.function(x.f)
	case *eParen:
		k.expr(x.e)
	case *eName:
		if k.lookup(x.name) == nil {
			switch {
			case unsafeGlobals[x.name], x.name == "KEYS", x.name == "redis", x.name == "server":
				// A bare use: the table itself as a value.
				k.ok = false
			}
		}
	case *eIndex:
		switch {
		case k.isGlobal(x.obj, "KEYS"):
			k.expr(x.key)
		case k.isServer(x.obj):
			s, ok := x.key.(*eString)
			if !ok || s.v == "call" || s.v == "pcall" {
				k.ok = false
			}
		default:
			k.expr(x.obj)
			k.expr(x.key)
		}
	case *eCall:
		switch {
		case k.isServerCall(x.fn):
			for _, a := range x.args {
				k.expr(a)
			}
			k.serverCall(x.args)
		case k.unpacksKeys(x):
			for _, a := range x.args[1:] {
				k.expr(a)
			}
		default:
			k.expr(x.fn)
			for _, a := range x.args {
				k.expr(a)
			}
		}
	case *eMethod:
		k.expr(x.obj)
		for _, a := range x.args {
			k.expr(a)
		}
	case *eTable:
		for _, it := range x.items {
			k.expr(it)
		}
		for i := range x.keys {
			k.expr(x.keys[i])
			k.expr(x.vals[i])
		}
	case *eBinop:
		k.expr(x.l)
		k.expr(x.r)
	case *eUnop:
		if x.op == "#" && k.isGlobal(x.e, "KEYS") {
			return
		}
		k.expr(x.e)
	default:
		k.ok = false
	}
}

// serverCall checks the arguments of a redis.call or redis.pcall: a constant
// command name spec accepts, and a key at each of its key positions.
func (k *keyScan) serverCall(args []expr) {
	if len(args) == 0 {
		return // an error reply, no command runs
	}
	name, ok := unparen(args[0]).(*eString)
	if !ok {
		k.ok = false
		return
	}
	ks, ok := k.spec(name.v)
	if !ok {
		k.ok = false
		return
	}
	if ks.First == 0 {
		return
	}
	if ks.Step <= 0 {
		k.ok = false
		return
	}
	n := len(args)
	// spread is where a final multi-valued argument starts, -1 if none.
	spread := -1
	if isMulti(args[n-1]) {
		spread = n - 1
	}
	keysOnly := spread >= 0 && k.unpacksKeys(args[n-1])
	last := ks.Last
	if last < 0 {
		if spread >= 0 {
			if !keysOnly {
				k.ok = false // keys run to an end that is not known
				return
			}
			last = spread // everything from the spread on is a key
		} else {
			last = n + last
		}
	}
	for p := ks.First; p <= last; p += ks.Step {
		if spread >= 0 && p >= spread {
			if !keysOnly {
				k.ok = false
			}
			return
		}
		if p >= n {
			return // too few arguments: an arity error, no command runs
		}
		if !k.keyArg(args[p]) {
			k.ok = false
			return
		}
	}
}

// keyArg reports whether e, at a key position, is an element of KEYS: read
// directly, or through a local checked at the end of the walk.
func (k *keyScan) keyArg(e expr) bool {
	e = unparen(e)
	if k.keysElem(e) {
		return true
	}
	if n, ok := e.(*eName); ok {
		if b := k.lookup(n.name); b != nil {
			k.keyed = append(k.keyed, b)
			return true
		}
	}
	return false
}
