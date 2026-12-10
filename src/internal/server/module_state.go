// Server-wide state of modules: what a module keeps outside the keyspace,
// such as the search module's index definitions. A module registers a
// factory from an init function; every Server then has its own instance,
// which the server persists in snapshots (SAVE, BGSAVE, the AOF rewrite
// preamble, replica full sync) as auxiliary records and tells about FLUSHDB,
// FLUSHALL, SWAPDB and loads.
//
// A state that also implements moduleKeyObserver (a search index over hash
// and JSON keys) is told about every key that changes.
//
// Loading saved state of a module the server does not have is an error, as in
// Redis: skipping it would let the next save erase it.
//
// A state must guard itself with its own mutex: its read commands (FT.SEARCH)
// take no shard lock. A command that changes persisted state must have the
// flags "write lockall", and call Ctx.Dirty so it reaches the AOF and the
// replicas. Holding every shard lock is what orders the change against the
// instant a snapshot is cut and against the propagation stream.
//
// Lock order: shard locks, then the state's mutex. A method of the state must
// never take a shard lock. KeyChanged calls for keys of different shards run
// concurrently.
//
// A handler must not hold the state's mutex while it calls Ctx.Lookup or
// DB.Lookup on a write view (an FT.CREATE that indexes the existing keys):
// a lookup that finds an expired key deletes it and calls KeyChanged on the
// same goroutine, which then waits for that mutex forever. Collect from the
// keyspace first, or use DB.Peek and DB.IsExpired, then lock.
//
// Because a read command takes no shard lock, it can see the state in the
// middle of a MULTI/EXEC or a script, partly rebuilt during a full sync or
// DEBUG RELOAD, or holding changes that a Lua debugging session will roll
// back. A command that must not see those has to lock shards, for instance
// those of the keys it returns, before it locks the state.

package server

import (
	"bufio"
	"fmt"
	"runtime/debug"
	"strings"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// moduleState is a module's server-wide state. The server calls these
// methods while it holds every shard lock, or before it serves clients.
type moduleState interface {
	// Reset drops everything: the dataset is about to be replaced by a load
	// (startup, DEBUG RELOAD, a replica's full sync), which restores the
	// state from its auxiliary record, if it has one.
	Reset()
	// FlushDB reports FLUSHDB of database db, or FLUSHALL with db -1.
	// RediSearch 8.4 drops every index on either, whatever the database.
	FlushDB(db int)
	// SwapDB reports SWAPDB a b. RediSearch 8.4 ignores it: its indexes
	// stay bound to database 0.
	SwapDB(a, b int)
}

// moduleAuxState is a moduleState that is persisted.
type moduleAuxState interface {
	moduleState
	// SaveAux encodes the state, or returns nil when there is nothing to
	// save. It runs at the instant of a snapshot with every shard locked, so
	// it must be quick. Start the encoding with a format version byte: it is
	// stored in snapshots and AOF files.
	SaveAux() ([]byte, error)
	// LoadAux restores what SaveAux returned. It runs after Reset and before
	// the snapshot's keys are loaded, like RediSearch's
	// REDISMODULE_AUX_BEFORE_RDB. The input comes from a file or the master:
	// validate it. An error fails the load.
	LoadAux(data []byte) error
}

// moduleKeyObserver is a moduleState that follows the keyspace. With it and
// the methods of moduleState a module sees every change of a key: commands
// (also from MULTI, scripts, the AOF and the master), expiry, eviction,
// loads, FLUSHDB, FLUSHALL and SWAPDB.
//
// The expiry of a hash field is the exception. There is no active field
// expiry: a field whose TTL passed is removed, and reported, only when a
// write command next opens the hash, which may be never. A module that
// indexes hash fields must check their TTLs when it answers a query.
type moduleKeyObserver interface {
	moduleState
	// KeyChanged reports that key of database db may have changed. value is
	// what the key holds now, or nil when it does not exist. It runs after
	// the change with the key's shard lock held, so value may be read during
	// the call, but must not be modified or kept: copy what is needed.
	//
	// It says what the key is, not what happened to it: it can be called
	// when nothing changed (a source key of a STORE command) and more than
	// once for one command. A hash may still hold fields whose TTL passed.
	//
	// A panic is recovered and logged: the change stands, but this state has
	// missed it. Release the state's mutex with defer, or it stays locked.
	KeyChanged(db int, key string, value any)
}

// observeKey tells the key observers what key of database db now holds. Hot
// paths check s.keyObservers != nil before calling it.
func (s *Server) observeKey(db int, key string, value any) {
	for _, o := range s.keyObservers {
		s.callObserver(o, db, key, value)
	}
}

// callObserver calls o.KeyChanged and recovers its panic. The callers hold
// shard locks and have a change to propagate, and some run in goroutines with
// no other recover, so a panic must not unwind into them.
func (s *Server) callObserver(o moduleKeyObserver, db int, key string, value any) {
	defer func() {
		if r := recover(); r != nil {
			s.stats.unexpectedErrors.Add(1)
			s.log.Error("key observer panic", "db", db, "err", r, "stack", string(debug.Stack()))
		}
	}()
	o.KeyChanged(db, key, value)
}

// observeKeys reports the current state of keys of db. The caller holds
// their shard locks.
func (s *Server) observeKeys(db *storage.DB, keys []string) {
	for _, k := range keys {
		var v any
		if e := db.Peek(k); e != nil && !db.IsExpired(e) {
			v = e.Value
		}
		s.observeKey(db.Idx, k, v)
	}
}

// observeAll reports every key of the dataset that has not expired. The
// caller holds every shard lock.
func (s *Server) observeAll() {
	if s.keyObservers == nil {
		return
	}
	now := s.keyspace.Now().UnixMilli()
	for i := 0; i < s.keyspace.NumShards(); i++ {
		for db := 0; db < s.keyspace.NumDB; db++ {
			view := storage.DB{KS: s.keyspace, Idx: db, Now: now}
			s.keyspace.ForEachInShard(i, db, func(key string, e *storage.Entry) bool {
				if !view.IsExpired(e) {
					s.observeKey(db, key, e.Value)
				}
				return true
			})
		}
	}
}

// moduleStateReg is one registered module state factory.
type moduleStateReg struct {
	name string
	new  func(*Server) moduleState
}

// moduleStateRegs lists the registered factories. Init functions fill it
// before any Server exists.
var moduleStateRegs []moduleStateReg

// registerModuleState registers the factory of the state called name, which
// also names its auxiliary record, so it can never change. Call it from an
// init function. The factory runs in New, before the command table exists;
// it may return nil to give a server no state. It panics on a name
// registered twice.
func registerModuleState(name string, newState func(*Server) moduleState) {
	for _, r := range moduleStateRegs {
		if r.name == name {
			panic("server: module state registered twice: " + name)
		}
	}
	moduleStateRegs = append(moduleStateRegs, moduleStateReg{name, newState})
}

// namedModuleState is one server's instance of a registered state.
type namedModuleState struct {
	name  string
	state moduleState
}

// initModuleStates creates the server's module states.
func (s *Server) initModuleStates() {
	for _, r := range moduleStateRegs {
		if st := r.new(s); st != nil {
			s.moduleStates = append(s.moduleStates, namedModuleState{r.name, st})
			if o, ok := st.(moduleKeyObserver); ok {
				s.keyObservers = append(s.keyObservers, o)
			}
		}
	}
}

// moduleStateOf returns the server's state registered as name. It panics
// when there is none or it is not a T, which are programming errors.
func moduleStateOf[T moduleState](s *Server, name string) T {
	for _, m := range s.moduleStates {
		if m.name == name {
			return m.state.(T)
		}
	}
	panic("server: no module state " + name)
}

// auxModulePrefix starts the names of module auxiliary records.
const auxModulePrefix = "module:"

// moduleAuxRecord is the saved form of one module state.
type moduleAuxRecord struct {
	name string
	data []byte
}

// saveModuleAux encodes every persisted module state that has something to
// save. The caller holds every shard lock.
func (s *Server) saveModuleAux() ([]moduleAuxRecord, error) {
	var out []moduleAuxRecord
	for _, m := range s.moduleStates {
		a, ok := m.state.(moduleAuxState)
		if !ok {
			continue
		}
		data, err := a.SaveAux()
		if err != nil {
			return nil, fmt.Errorf("saving the state of module %s: %w", m.name, err)
		}
		if data != nil {
			out = append(out, moduleAuxRecord{m.name, data})
		}
	}
	return out, nil
}

// writeModuleAux writes the records to a snapshot. They precede the keys.
func writeModuleAux(enc *storage.Encoder, records []moduleAuxRecord) {
	for _, r := range records {
		enc.WriteAux(auxModulePrefix+r.name, r.data)
	}
}

// loadAux restores auxiliary snapshot records: function libraries and module
// states. A library that fails to load is skipped with a warning; a module
// record that cannot be loaded fails the whole load.
func (s *Server) loadAux(name string, data []byte) error {
	if name == "function" {
		if _, err := s.scripts.functionLoad(string(data), true); err != nil {
			s.log.Warn("failed to restore function library", "err", err)
		}
		return nil
	}
	if mod, ok := strings.CutPrefix(name, auxModulePrefix); ok {
		return s.loadModuleAux(mod, data)
	}
	return nil
}

// loadModuleAux hands data to the persisted state called name.
func (s *Server) loadModuleAux(name string, data []byte) error {
	a, err := s.moduleAuxStateOf(name)
	if err != nil {
		return err
	}
	if err := a.LoadAux(data); err != nil {
		return fmt.Errorf("loading the state of module %s: %w", name, err)
	}
	return nil
}

// moduleAuxStateOf returns the persisted state called name. It is an error
// when the server has none, as Redis's "The RDB file contains AUX module data
// I can't load" (rdb.c).
func (s *Server) moduleAuxStateOf(name string) (moduleAuxState, error) {
	for _, m := range s.moduleStates {
		if a, ok := m.state.(moduleAuxState); ok && m.name == name {
			return a, nil
		}
	}
	return nil, fmt.Errorf("the data holds module state this server cannot load: no matching module '%s'", name)
}

// checkModuleAux reads the records ahead of the keys of the snapshot in r and
// returns an error when one belongs to a module the server does not have, so
// that a load can be refused while the dataset it would replace is intact.
// Any other fault of the snapshot is left for the load to report.
func (s *Server) checkModuleAux(r *bufio.Reader) error {
	var refused error
	_ = storage.ScanAux(r, func(name string, _ []byte) error { // other errors: see above
		if mod, ok := strings.CutPrefix(name, auxModulePrefix); ok {
			_, refused = s.moduleAuxStateOf(mod)
		}
		return refused
	})
	return refused
}

// resetModuleStates empties every module state before a load.
func (s *Server) resetModuleStates() {
	for _, m := range s.moduleStates {
		m.state.Reset()
	}
}

// flushModuleStates reports FLUSHDB db, or FLUSHALL with db -1.
func (s *Server) flushModuleStates(db int) {
	for _, m := range s.moduleStates {
		m.state.FlushDB(db)
	}
}

// swapModuleStates reports SWAPDB a b.
func (s *Server) swapModuleStates(a, b int) {
	for _, m := range s.moduleStates {
		m.state.SwapDB(a, b)
	}
}

// restoreModuleStates puts the module states back to what saveModuleAux
// returned, after the keyspace was rolled back (the Lua debugger's YES mode):
// the observers are rebuilt from the restored keys. A state that is neither
// persisted nor an observer cannot be rebuilt, so it is left as it is. The
// caller holds every shard lock.
func (s *Server) restoreModuleStates(saved []moduleAuxRecord) {
	for _, m := range s.moduleStates {
		_, persisted := m.state.(moduleAuxState)
		_, observer := m.state.(moduleKeyObserver)
		if persisted || observer {
			m.state.Reset()
		}
	}
	for _, r := range saved {
		if err := s.loadModuleAux(r.name, r.data); err != nil {
			s.log.Error("restoring module state after a debugging session", "err", err)
		}
	}
	s.observeAll()
}
