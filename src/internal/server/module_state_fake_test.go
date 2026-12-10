// A fake module with server-wide state, for the tests of the module state
// registry (module_state.go). It behaves like a miniature search module:
// FAKE.CREATE defines an "index", definitions are persisted as auxiliary
// records, FLUSHDB and FLUSHALL drop them all and SWAPDB keeps them.

package server

import (
	"errors"
	"slices"
	"strings"
	"sync"
)

// FakeModule is the fake module's state on one server.
type FakeModule struct {
	mu   sync.Mutex
	defs []string
	// saveErr, when set, makes SaveAux fail.
	saveErr error
}

// fakeModules maps a server's data directory to the fake it must use, so
// that only the tests that ask for the fake get it.
var fakeModules sync.Map

// EnableFakeModule makes a server created with data directory dir use a new
// FakeModule, which it returns.
func EnableFakeModule(dir string) *FakeModule {
	f := &FakeModule{}
	fakeModules.Store(dir, f)
	return f
}

func init() {
	registerModuleState("fake", func(s *Server) moduleState {
		if f, ok := fakeModules.Load(s.cfg.Dir); ok {
			return f.(*FakeModule)
		}
		return nil
	})
}

// Reset drops everything before a load.
func (f *FakeModule) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.defs = nil
}

// FlushDB drops every definition, whatever the database, as search does.
func (f *FakeModule) FlushDB(int) { f.Reset() }

// SwapDB leaves the definitions alone, as search does.
func (f *FakeModule) SwapDB(int, int) {}

// SaveAux encodes the definitions, or nil when there are none.
func (f *FakeModule) SaveAux() ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return nil, f.saveErr
	}
	if len(f.defs) == 0 {
		return nil, nil
	}
	return []byte("1" + strings.Join(f.defs, ",")), nil
}

// LoadAux restores what SaveAux wrote.
func (f *FakeModule) LoadAux(p []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(p) < 1 || p[0] != '1' {
		return errors.New("fake: unknown format")
	}
	f.defs = strings.Split(string(p[1:]), ",")
	return nil
}

// Defs returns the definitions, sorted.
func (f *FakeModule) Defs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(slices.Values(f.defs))
}

// SetSaveErr makes later SaveAux calls fail with err.
func (f *FakeModule) SetSaveErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveErr = err
}

// RegisterFakeCommands adds FAKE.CREATE name to s. A command that changes
// module state is a lockall write, so it is ordered against snapshots and
// the propagation stream. Call it before any client connects.
func (s *Server) RegisterFakeCommands() {
	s.addCommand(commandSpec{"fake.create", 2, "write lockall", 0, 0, 0, "test", func(c *Ctx) {
		f := moduleStateOf[*FakeModule](c.server, "fake")
		f.mu.Lock()
		f.defs = append(f.defs, c.Arg(1))
		f.mu.Unlock()
		c.Dirty(1)
		c.W.WriteOK()
	}, nil}, nil, nil)
}

// RollbackModuleStateForTest saves the module state, runs fn with every shard
// locked under an undo log, and rolls both back, as a YES-mode Lua debugging
// session does.
func (s *Server) RollbackModuleStateForTest(fn func()) error {
	s.keyspace.HoldSnapshots()
	defer s.keyspace.ReleaseSnapshots()
	s.keyspace.LockAll(true)
	defer s.keyspace.UnlockAll(true)
	saved, err := s.saveModuleAux()
	if err != nil {
		return err
	}
	if err := s.keyspace.BeginUndo(); err != nil {
		return err
	}
	fn()
	s.keyspace.EndUndo(true)
	s.restoreModuleStates(saved)
	return nil
}
