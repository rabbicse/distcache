// Server-wide state of modules: what a module keeps outside the keyspace,
// such as the search module's index definitions. A module registers a
// factory from an init function; every Server then has its own instance,
// which the server persists in snapshots (SAVE, BGSAVE, the AOF rewrite
// preamble, replica full sync) as auxiliary records and tells about FLUSHDB,
// FLUSHALL, SWAPDB and loads.
//
// A state must guard itself with its own mutex: its read commands (FT.SEARCH)
// take no shard lock. A command that changes persisted state must have the
// flags "write lockall", and call Ctx.Dirty so it reaches the AOF and the
// replicas. Holding every shard lock is what orders the change against the
// instant a snapshot is cut and against the propagation stream.
//
// Lock order: shard locks, then the state's mutex. A method of the state must
// never take a shard lock.

package server

import (
	"fmt"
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
// states. A record of a module this server does not have is skipped with a
// warning.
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
	for _, m := range s.moduleStates {
		if a, ok := m.state.(moduleAuxState); ok && m.name == name {
			if err := a.LoadAux(data); err != nil {
				return fmt.Errorf("loading the state of module %s: %w", name, err)
			}
			return nil
		}
	}
	s.log.Warn("skipping the saved state of a module this server does not have", "module", name)
	return nil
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
// returned, after the keyspace was rolled back (the Lua debugger's YES mode).
// The caller holds every shard lock.
func (s *Server) restoreModuleStates(saved []moduleAuxRecord) {
	s.resetModuleStates()
	for _, r := range saved {
		if err := s.loadModuleAux(r.name, r.data); err != nil {
			s.log.Error("restoring module state after a debugging session", "err", err)
		}
	}
}
